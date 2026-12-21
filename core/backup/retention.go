// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/internal/fsync"
)

// PruneFull considers only immediate child directories in the full dump format.
// Never recursively remove a directory supplied by an operator.
func PruneFull(ctx context.Context, parent string, cutoff time.Time, apply bool) ([]string, error) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, err
	}
	var newest time.Time
	var dumps []string
	var times []time.Time
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".suchi-dump-") {
			continue
		}
		dir := filepath.Join(parent, entry.Name())
		if _, err := os.Lstat(filepath.Join(dir, "archive.db")); errors.Is(err, os.ErrNotExist) {
			continue
		}
		m, err := readFull(filepath.Join(dir, manifestName))
		if err != nil {
			return nil, err
		}
		if m.Created.After(newest) {
			newest = m.Created
		}
		dumps = append(dumps, dir)
		times = append(times, m.Created)
	}
	var removed []string
	if apply {
		for i, dir := range dumps {
			if times[i].Equal(newest) {
				if _, err := VerifyFull(ctx, dir); err != nil {
					return nil, fmt.Errorf("cannot verify newest backup: %w", err)
				}
			}
		}
	}
	for i, dir := range dumps {
		if !times[i].Before(cutoff) || !times[i].Before(newest) {
			continue
		}
		if apply {
			m, err := VerifyFull(ctx, dir)
			if err != nil {
				return removed, err
			}
			blobs := filepath.Join(dir, "blobs")
			files, err := os.ReadDir(dir)
			if err != nil {
				return removed, err
			}
			info, err := os.Lstat(blobs)
			if err != nil || !info.IsDir() || len(files) != 4 {
				return removed, fmt.Errorf("unexpected backup contents in %q", dir)
			}
			items, err := os.ReadDir(blobs)
			if err != nil || len(items) != len(m.Blobs) {
				return removed, fmt.Errorf("unexpected blob inventory in %q", dir)
			}
			// Once deletion starts, finish this backup just as for snapshots.
			if err := ctx.Err(); err != nil {
				return removed, err
			}
			for hash := range m.Blobs {
				if err := os.Remove(filepath.Join(blobs, hash)); err != nil {
					return removed, err
				}
			}
			for _, path := range []string{blobs, filepath.Join(dir, "archive.db"), filepath.Join(dir, "credential.key"), filepath.Join(dir, manifestName), dir} {
				if err := os.Remove(path); err != nil {
					return removed, err
				}
			}
		}
		removed = append(removed, dir)
	}
	return removed, nil
}

// PruneBefore lists manifest snapshot IDs created strictly before cutoff,
// preserving the newest snapshot (including ties). It deletes only when apply
// is true. The caller must hold the archive lock even for a dry run.
func PruneBefore(ctx context.Context, dataDir string, cutoff time.Time, apply bool) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dataDir == "" {
		return nil, errors.New("missing backup data directory")
	}
	dir := backupDir(dataDir)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected a non-symlink backup directory at %q", dir)
	}
	info, err = os.Lstat(filepath.Join(dir, manifestName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("backup manifest is not a regular file")
	}
	manifest, err := readManifest(dir)
	if err != nil {
		return nil, fmt.Errorf("read backup manifest: %w", err)
	}

	// Validate retained files too: a missing or linked newest snapshot must
	// never displace the last real one. IDs can alias on case-insensitive disks.
	seen := make(map[string]bool, len(manifest.Backups))
	created := make([]time.Time, len(manifest.Backups))
	var newest time.Time
	for i, entry := range manifest.Backups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key := strings.ToLower(entry.ID)
		if seen[key] {
			return nil, fmt.Errorf("ambiguous backup id %q", entry.ID)
		}
		seen[key] = true
		if _, err := containedBackupPath(dir, entry.ID); err != nil {
			return nil, err
		}
		stamp, err := time.Parse(time.RFC3339Nano, entry.CreatedAt)
		if err != nil || stamp.IsZero() {
			return nil, fmt.Errorf("invalid creation time for backup %q: %q", entry.ID, entry.CreatedAt)
		}
		created[i] = stamp
		if i == 0 || stamp.After(newest) {
			newest = stamp
		}
	}

	var drop []string
	kept := manifest.Backups[:0]
	for i, entry := range manifest.Backups {
		if created[i].Before(cutoff) && created[i].Before(newest) {
			drop = append(drop, entry.ID)
		} else {
			kept = append(kept, entry)
		}
	}
	if !apply || len(drop) == 0 {
		return drop, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Publish the manifest first, then finish unlinking even if cancelled.
	manifest.Backups = kept
	if err := writeManifest(dir, manifest); err != nil {
		return nil, fmt.Errorf("write backup manifest: %w", err)
	}
	for i, id := range drop {
		if err := os.Remove(filepath.Join(dir, id)); err != nil {
			return drop[:i], err
		}
	}
	return drop, fsync.Dir(dir)
}
