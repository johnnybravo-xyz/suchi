// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/gc"
	"github.com/johnnybravo-xyz/suchi/core/internal/fsync"
	"github.com/johnnybravo-xyz/suchi/core/settings"
)

const fullFormat = "suchi-full-v1"

// FullManifest inventories the recovery point. Blob names are their SHA-256.
type FullManifest struct {
	Format   string           `json:"format"`
	Version  string           `json:"version"`
	Created  time.Time        `json:"created_at"`
	Schema   int              `json:"schema"`
	Active   int              `json:"active"`
	Trashed  int              `json:"trashed"`
	Database string           `json:"database_sha256"`
	Key      string           `json:"key_sha256"`
	Blobs    map[string]int64 `json:"blobs"`
	Clone    bool             `json:"clone,omitempty"`
}

func regular(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("not a regular file: %s", path)
	}
	return nil
}

// transfer hashes the bytes actually written. An empty destination verifies only.
func transfer(ctx context.Context, src, dst, want string, mode os.FileMode) (string, int64, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if err := regular(src); err != nil {
		return "", 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	h := sha256.New()
	var w io.Writer = h
	var out *os.File
	if dst != "" {
		out, err = os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return "", 0, err
		}
		w = io.MultiWriter(out, h)
	}
	n, err := io.Copy(w, contextReader{ctx, in})
	sum := hex.EncodeToString(h.Sum(nil))
	if err == nil && want != "" && sum != want {
		err = fmt.Errorf("SHA-256 mismatch: %s", src)
	}
	if out != nil {
		if err == nil && mode != 0o600 {
			err = out.Chmod(mode)
		}
		if err == nil {
			err = out.Sync()
		}
		err = errors.Join(err, out.Close())
		if err != nil {
			_ = os.Remove(dst)
		}
	}
	return sum, n, err
}

// Flush the inventory and top-level directory entries before publishing the
// whole tree. Blob files are synced on write, not once per containing shard.
func (m FullManifest) publish(ctx context.Context, stage, dest, inventory string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(stage, inventory), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		_ = f.Close()
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := fsync.Dir(filepath.Join(stage, "blobs")); err != nil {
		return err
	}
	if err := fsync.Dir(stage); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(stage, dest); err != nil {
		return err
	}
	return fsync.Dir(filepath.Dir(dest))
}

func readFull(path string) (FullManifest, error) {
	var m FullManifest
	if err := regular(path); err != nil {
		return m, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	_, digestErr := hex.DecodeString(m.Database)
	if m.Format != fullFormat || m.Schema != db.StableSchemaVersion || m.Created.IsZero() || digestErr != nil || len(m.Database) != 64 || len(m.Key) != 64 || m.Blobs == nil {
		return m, errors.New("invalid or incompatible full archive manifest")
	}
	return m, nil
}

func counts(ctx context.Context, d *db.DB) (int, int, error) {
	var active, trash int
	err := d.Read.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE trashed_at IS NULL), count(trashed_at) FROM documents`).Scan(&active, &trash)
	return active, trash, err
}

// Authenticate sealed values locally. A valid-looking key file alone does not
// establish that an external key belongs to this database.
func checkCredentials(ctx context.Context, d *db.DB, keyPath string) error {
	key, err := crypto.LoadKey(keyPath)
	if err != nil {
		return err
	}
	if _, err := settings.LoadVisionOCR(ctx, d, key); err != nil {
		return fmt.Errorf("verify vision OCR credential: %w", err)
	}
	rows, err := d.Read.QueryContext(ctx, `SELECT ciphertext,'' FROM decryption_passwords
		UNION ALL SELECT sealed_secret,'' FROM email_accounts WHERE length(sealed_secret)>0
		UNION ALL SELECT secret_ciphertext,'' FROM local_auth_totp
		UNION ALL SELECT value_json,key FROM settings WHERE key GLOB 'llm.*_sealed'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var value []byte
		var setting string
		if err := rows.Scan(&value, &setting); err != nil {
			return err
		}
		if setting == "llm.chatgpt_sealed" {
			// The subscription login saves the sealed bytes directly as JSON.
			var sealed []byte
			if err := json.Unmarshal(value, &sealed); err != nil {
				return err
			}
			value = sealed
		} else if setting != "" {
			var secret struct{ Ciphertext []byte }
			if err := json.Unmarshal(value, &secret); err != nil {
				return err
			}
			value = secret.Ciphertext
		}
		plain, err := key.Open(value)
		if err != nil {
			return errors.New("credential key cannot decrypt a stored secret")
		}
		clear(plain)
	}
	return rows.Err()
}

func (m FullManifest) checkDB(ctx context.Context, d *db.DB, key string) error {
	if err := db.VerifyArchive(ctx, d); err != nil {
		return err
	}
	active, trash, err := counts(ctx, d)
	if err != nil {
		return err
	}
	if active != m.Active || trash != m.Trashed {
		return fmt.Errorf("document counts differ: active %d/%d, trashed %d/%d (actual/expected)", active, m.Active, trash, m.Trashed)
	}
	refs, err := gc.CollectReferences(ctx, d)
	if err != nil {
		return err
	}
	if len(refs) != len(m.Blobs) {
		return errors.New("blob inventory count differs from database")
	}
	for hash := range refs {
		if _, ok := m.Blobs[hash]; !ok {
			return fmt.Errorf("missing blob inventory entry %q", hash)
		}
	}
	return checkCredentials(ctx, d, key)
}

func requireAbsent(path string) error {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("destination already exists: %s", path)
	}
	return nil
}

// CreateFull holds the source archive lock through publication so GC cannot
// remove bytes between the SQLite snapshot and the last blob read.
func CreateFull(ctx context.Context, dir, key, out, version string) (FullManifest, error) {
	m := FullManifest{Format: fullFormat, Schema: db.StableSchemaVersion, Version: version, Blobs: make(map[string]int64)}
	if err := requireAbsent(out); err != nil {
		return m, err
	}
	path := filepath.Join(dir, "suchi.db")
	if err := regular(path); err != nil {
		return m, err
	}
	d, err := db.Open(ctx, path)
	if err != nil {
		return m, err
	}
	defer d.Close()
	stage, err := os.MkdirTemp(filepath.Dir(out), ".suchi-dump-")
	if err != nil {
		return m, err
	}
	defer os.RemoveAll(stage)
	m.Created = time.Now().UTC()
	m.Database, _, err = snapshotDatabase(ctx, d, filepath.Join(stage, "archive.db"))
	if err != nil {
		return m, err
	}
	key, err = filepath.EvalSymlinks(key)
	if err != nil {
		return m, err
	}
	if _, err := crypto.CheckKeyFile(key); err != nil {
		return m, err
	}
	m.Key, _, err = transfer(ctx, key, filepath.Join(stage, "credential.key"), "", 0o600)
	if err != nil {
		return m, err
	}
	m.Active, m.Trashed, err = counts(ctx, d)
	if err != nil {
		return m, err
	}
	refs, err := gc.CollectReferences(ctx, d)
	if err != nil {
		return m, err
	}
	cas, err := blob.At(dir)
	if err != nil {
		return m, err
	}
	if err := os.Mkdir(filepath.Join(stage, "blobs"), 0o700); err != nil {
		return m, err
	}
	for hash := range refs {
		path, err := cas.Path(hash)
		if err != nil {
			return m, err
		}
		_, size, err := transfer(ctx, path, filepath.Join(stage, "blobs", hash), hash, 0o600)
		if err != nil {
			return m, err
		}
		m.Blobs[hash] = size
	}
	if err := m.checkSnapshot(ctx, stage); err != nil {
		return m, err
	}
	return m, m.publish(ctx, stage, out, manifestName)
}

func (m FullManifest) checkSnapshot(ctx context.Context, dir string) error {
	path := filepath.Join(dir, "archive.db")
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := requireAbsent(path + suffix); err != nil {
			return err
		}
	}
	d, err := db.OpenReadOnly(ctx, path)
	if err != nil {
		return err
	}
	defer d.Close()
	return m.checkDB(ctx, d, filepath.Join(dir, "credential.key"))
}

// VerifyFull is read-only and does not require an installed archive.
func VerifyFull(ctx context.Context, dir string) (FullManifest, error) {
	m, err := readFull(filepath.Join(dir, manifestName))
	if err != nil {
		return m, err
	}
	for name, hash := range map[string]string{"archive.db": m.Database, "credential.key": m.Key} {
		if _, _, err := transfer(ctx, filepath.Join(dir, name), "", hash, 0); err != nil {
			return m, err
		}
	}
	if err := m.checkSnapshot(ctx, dir); err != nil {
		return m, err
	}
	return m, m.checkBlobs(ctx, dir, nil)
}

func (m FullManifest) checkBlobs(ctx context.Context, dir string, cas *blob.CAS) error {
	for hash, size := range m.Blobs {
		path := filepath.Join(dir, "blobs", hash)
		if cas != nil {
			var err error
			path, err = cas.Path(hash)
			if err != nil {
				return err
			}
		} else if len(hash) != 64 || filepath.Base(hash) != hash {
			return errors.New("invalid blob name")
		}
		_, n, err := transfer(ctx, path, "", hash, 0)
		if err != nil {
			return err
		}
		if n != size {
			return fmt.Errorf("wrong size for blob %s", hash)
		}
	}
	return nil
}
