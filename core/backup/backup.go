// SPDX-License-Identifier: AGPL-3.0-or-later

// Package backup owns the periodic VACUUM INTO snapshot loop. Runs on
// a boot-spawned goroutine, ticks on cfg.BackupInterval, writes
// `$DATA_DIR/backups/suchi-<ts>.db`, and prunes anything beyond
// cfg.BackupKeep so the backups dir can't grow unboundedly and fill
// the volume `suchi.db` itself lives on (which is how "we've had
// backups all along" turns into "the disk is full and nothing writes").
package backup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/internal/fsync"
	"github.com/johnnybravo-xyz/suchi/core/logx"
)

// Config carries the knobs a backup loop needs. Zero-value Interval
// disables the loop (matches BACKUP_INTERVAL=0 in docs/config.mdx).
type Config struct {
	// DataDir is the parent of the `backups/` directory. Missing dir
	// is created 0700 on first snapshot.
	DataDir string

	// Interval between snapshots. `0` disables the loop.
	Interval time.Duration

	// Keep is the retention window — after each successful snapshot,
	// prune all-but-the-latest N. Zero means "keep everything"
	// (dangerous; documented, not the default).
	Keep int

	// AuditRetentionDays is the sliding window for audit_events.
	// After each snapshot, rows older than N days get deleted.
	// 0 disables audit pruning. Same ticker as Snapshot, single-
	// writer conn, so no separate goroutine.
	AuditRetentionDays int
}

// Scheduler owns the periodic timer and accepts live configuration updates.
// A single Run goroutine performs snapshots, so changing the interval cannot
// overlap two VACUUM operations.
type Scheduler struct {
	mu      sync.RWMutex
	cfg     Config
	version uint64
	changed chan struct{}
}

func NewScheduler(cfg Config) *Scheduler {
	return &Scheduler{cfg: cfg, changed: make(chan struct{}, 1)}
}

// Update replaces the complete schedule and wakes Run. Repeated updates are
// coalesced; Run always reads the newest snapshot after waking.
func (s *Scheduler) Update(cfg Config) {
	s.mu.Lock()
	s.cfg = cfg
	s.version++
	s.mu.Unlock()
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *Scheduler) config() (Config, uint64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg, s.version
}

// Run blocks until ctx is cancelled and applies Update calls without a process
// restart. The first snapshot under each configuration still occurs one full
// interval after activation.
func (s *Scheduler) Run(ctx context.Context, database *db.DB, log *slog.Logger) {
	log = log.With("component", "backup")
	for {
		cfg, version := s.config()
		var timer *time.Timer
		var tick <-chan time.Time
		if cfg.Interval > 0 {
			log.Info("backup.loop.active", "interval", cfg.Interval, "keep", cfg.Keep)
			timer = time.NewTimer(cfg.Interval)
			tick = timer.C
		} else {
			log.Info("backup.disabled", "reason", "backup interval <= 0")
		}
		select {
		case <-ctx.Done():
			stopTimer(timer)
			log.Info("backup.loop.stop")
			return
		case <-s.changed:
			stopTimer(timer)
			continue
		case <-tick:
			_, latestVersion := s.config()
			if latestVersion != version {
				continue
			}
			if err := Snapshot(ctx, cfg, database, log); err != nil {
				log.Warn("backup.snapshot.err", "err", err.Error())
			}
			// Audit retention piggy-backs on the backup tick — same
			// interval is fine (retention drift of BackupInterval is
			// well within a 20-day window), and reusing the ticker
			// keeps the boot topology one goroutine simpler.
			if cfg.AuditRetentionDays > 0 {
				if _, err := audit.Prune(ctx, database, log, cfg.AuditRetentionDays); err != nil {
					log.Warn("audit.prune.err", "err", err.Error())
				}
			}
		}
	}
}

func stopTimer(timer *time.Timer) {
	if timer == nil || timer.Stop() {
		return
	}
	select {
	case <-timer.C:
	default:
	}
}

// Snapshot writes one immutable SQLite snapshot, records its SHA-256 digest in
// the backup manifest, and prunes older snapshots per Keep.
func Snapshot(ctx context.Context, cfg Config, database *db.DB, log *slog.Logger) error {
	dir := backupDir(cfg.DataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir backups: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("secure backups: %w", err)
	}

	start := time.Now()
	entry, target, err := createBackupFile(ctx, dir, database)
	if err != nil {
		return err
	}
	elapsed := time.Since(start)
	manifest, err := readManifest(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(target)
		return fmt.Errorf("read backup manifest: %w", err)
	}
	manifest.Version = 1
	manifest.Backups = append(manifest.Backups, entry)
	if err := writeManifest(dir, manifest); err != nil {
		_ = os.Remove(target)
		return fmt.Errorf("write backup manifest: %w", err)
	}

	log.Info("backup.written",
		"path", target, "bytes", entry.Bytes, "sha256", entry.SHA256, "elapsed", elapsed)
	audit.Log(ctx, database, log, audit.Event{
		Action: "backup.written", ObjectKind: "server",
		After: map[string]any{
			"path": target, "bytes": entry.Bytes, "sha256": entry.SHA256,
			"elapsed_ms": elapsed.Milliseconds(),
		},
		RequestID: logx.RequestID(ctx),
	})

	if cfg.Keep > 0 {
		if pruned, err := pruneOld(cfg.DataDir, cfg.Keep); err != nil {
			log.Warn("backup.prune.err", "err", err.Error())
		} else if len(pruned) > 0 {
			log.Info("backup.pruned", "count", len(pruned))
		}
	}
	return nil
}

const manifestName = "manifest.json"

type backupManifest struct {
	Version int           `json:"version"`
	Backups []backupEntry `json:"backups"`
}

type backupEntry struct {
	ID        string `json:"id"`
	SHA256    string `json:"sha256"`
	Bytes     int64  `json:"bytes"`
	CreatedAt string `json:"created_at"`
}

func createBackupFile(ctx context.Context, dir string, database *db.DB) (backupEntry, string, error) {
	privateDir, err := os.MkdirTemp(dir, ".snapshot-")
	if err != nil {
		return backupEntry{}, "", err
	}
	defer os.RemoveAll(privateDir)
	if err := os.Chmod(privateDir, 0o700); err != nil {
		return backupEntry{}, "", err
	}
	temporary := filepath.Join(privateDir, "snapshot.db")
	digest, size, err := snapshotDatabase(ctx, database, temporary)
	if err != nil {
		return backupEntry{}, "", err
	}

	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	for range 8 {
		suffix := make([]byte, 8)
		if _, err := rand.Read(suffix); err != nil {
			return backupEntry{}, "", err
		}
		id := fmt.Sprintf("suchi-%s-%s.db", stamp, hex.EncodeToString(suffix))
		target := filepath.Join(dir, id)
		if err := os.Link(temporary, target); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return backupEntry{}, "", err
		}
		if err := fsync.Dir(dir); err != nil {
			_ = os.Remove(target)
			return backupEntry{}, "", err
		}
		return backupEntry{
			ID: id, SHA256: digest, Bytes: size,
			CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		}, target, nil
	}
	return backupEntry{}, "", errors.New("could not allocate a unique backup name")
}

// snapshotDatabase writes to a new path inside a private staging directory.
func snapshotDatabase(ctx context.Context, database *db.DB, path string) (string, int64, error) {
	if _, err := database.Read.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return "", 0, fmt.Errorf("vacuum: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", 0, err
	}
	return digestFile(ctx, path)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func digestFile(ctx context.Context, path string) (string, int64, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	size, err := io.Copy(hash, contextReader{ctx, file})
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func readManifest(dir string) (backupManifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return backupManifest{}, err
	}
	var manifest backupManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return backupManifest{}, err
	}
	if manifest.Version != 1 {
		return backupManifest{}, fmt.Errorf("unsupported backup manifest version %d", manifest.Version)
	}
	seen := make(map[string]bool, len(manifest.Backups))
	for _, entry := range manifest.Backups {
		if !validBackupID(entry.ID) || seen[entry.ID] {
			return backupManifest{}, fmt.Errorf("invalid or duplicate backup id %q", entry.ID)
		}
		seen[entry.ID] = true
		digest, err := hex.DecodeString(entry.SHA256)
		if err != nil || len(digest) != sha256.Size || entry.Bytes < 0 {
			return backupManifest{}, fmt.Errorf("invalid backup metadata for %q", entry.ID)
		}
	}
	sort.Slice(manifest.Backups, func(i, j int) bool { return manifest.Backups[i].ID < manifest.Backups[j].ID })
	return manifest, nil
}

func writeManifest(dir string, manifest backupManifest) error {
	sort.Slice(manifest.Backups, func(i, j int) bool { return manifest.Backups[i].ID < manifest.Backups[j].ID })
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temporary, err := os.CreateTemp(dir, ".manifest-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := errors.Join(temporary.Sync(), temporary.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, filepath.Join(dir, manifestName)); err != nil {
		return err
	}
	return fsync.Dir(dir)
}

// Restore replaces suchi.db with a manifest-listed snapshot. The caller must
// stop every archive writer first.
func Restore(ctx context.Context, dataDir, id string) error {
	if !validBackupID(id) {
		return fmt.Errorf("invalid backup id %q", id)
	}
	dir := backupDir(dataDir)
	manifest, err := readManifest(dir)
	if err != nil {
		return fmt.Errorf("read backup manifest: %w", err)
	}
	var entry *backupEntry
	for i := range manifest.Backups {
		if manifest.Backups[i].ID == id {
			entry = &manifest.Backups[i]
			break
		}
	}
	if entry == nil {
		return fmt.Errorf("backup %q is not listed in the manifest", id)
	}
	sourcePath, err := containedBackupPath(dir, id)
	if err != nil {
		return err
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("backup %q is not a regular file", id)
	}
	if info.Size() != entry.Bytes {
		return fmt.Errorf("backup %q failed size verification", id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	temporary, err := os.CreateTemp(dataDir, ".suchi-restore-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	// Verify the bytes actually staged for publication, not a separate read.
	hash := sha256.New()
	copied, err := io.Copy(io.MultiWriter(temporary, hash), contextReader{ctx, source})
	if err != nil {
		_ = temporary.Close()
		return err
	}
	if copied != entry.Bytes || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		_ = temporary.Close()
		return fmt.Errorf("backup %q failed SHA-256 verification", id)
	}
	if err := errors.Join(temporary.Sync(), temporary.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	target := filepath.Join(dataDir, "suchi.db")
	for _, stale := range []string{target + "-wal", target + "-shm"} {
		if err := os.Remove(stale); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(temporaryPath, target); err != nil {
		return err
	}
	return fsync.Dir(dataDir)
}

func validBackupID(id string) bool {
	if id == "" || id != filepath.Base(id) || strings.Contains(id, "..") ||
		!strings.HasPrefix(id, "suchi-") || !strings.HasSuffix(id, ".db") {
		return false
	}
	for _, char := range id {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' && char != '.' {
			return false
		}
	}
	return true
}

func containedBackupPath(dir, id string) (string, error) {
	if !validBackupID(id) {
		return "", fmt.Errorf("invalid backup id %q", id)
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	target, err := filepath.Abs(filepath.Join(root, id))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, target)
	if err != nil || relative != id {
		return "", fmt.Errorf("backup path escapes backup directory")
	}
	info, err := os.Lstat(target)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("backup %q is not a regular file", id)
	}
	return target, nil
}

// LastSnapshotAge reports how long ago the newest snapshot in
// DataDir/backups was written. Returns (0, os.ErrNotExist) when the
// dir is empty. `suchi doctor` uses this to WARN when the age is
// substantially past the configured interval.
func LastSnapshotAge(dataDir string) (time.Duration, error) {
	entries, err := listSnapshots(dataDir)
	if err != nil {
		return 0, err
	}
	if len(entries) == 0 {
		return 0, os.ErrNotExist
	}
	newest := entries[len(entries)-1]
	fi, err := os.Stat(filepath.Join(backupDir(dataDir), newest))
	if err != nil {
		return 0, err
	}
	return time.Since(fi.ModTime()), nil
}

// --- helpers ---

func backupDir(dataDir string) string { return filepath.Join(dataDir, "backups") }

// listSnapshots returns filenames of suchi-*.db under $DataDir/backups
// sorted oldest → newest (lex sort works because the stamp format is
// zero-padded).
func listSnapshots(dataDir string) ([]string, error) {
	entries, err := os.ReadDir(backupDir(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	// ReadDir already sorts by name. Only count files Restore can open;
	// a symlink must not displace a real snapshot from the retention window.
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type().IsRegular() && validBackupID(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// pruneOld deletes suchi-*.db files older than the newest `keep`.
// Returns the pruned filenames for logging.
func pruneOld(dataDir string, keep int) ([]string, error) {
	all, err := listSnapshots(dataDir)
	if err != nil {
		return nil, err
	}
	if len(all) <= keep {
		return nil, nil
	}
	drop := all[:len(all)-keep]
	dropSet := make(map[string]bool, len(drop))
	for _, name := range drop {
		dropSet[name] = true
	}
	dir := backupDir(dataDir)
	manifest, err := readManifest(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		kept := manifest.Backups[:0]
		for _, entry := range manifest.Backups {
			if !dropSet[entry.ID] {
				kept = append(kept, entry)
			}
		}
		manifest.Backups = kept
		if err := writeManifest(dir, manifest); err != nil {
			return nil, err
		}
	}
	pruned := make([]string, 0, len(drop))
	for _, name := range drop {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return pruned, err
		}
		pruned = append(pruned, name)
	}
	if err := fsync.Dir(dir); err != nil {
		return pruned, err
	}
	return pruned, nil
}
