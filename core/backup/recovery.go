// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/johnnybravo-xyz/suchi/core/archivelock"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/internal/fsync"
	"github.com/johnnybravo-xyz/suchi/core/render/view"
)

const receipt = "restore.json"

// RestoreFull publishes only to a new path. A fresh private stage is used even
// on resume: never activate a partial database, stale WAL or unverified file.
func RestoreFull(ctx context.Context, source, dest string, clone, resume bool) (FullManifest, error) {
	m, err := readFull(filepath.Join(source, manifestName))
	if err != nil {
		return m, err
	}
	dest, err = filepath.Abs(dest)
	if err != nil {
		return m, err
	}
	if err := requireAbsent(dest); err != nil {
		return m, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dest), ".suchi-restore-")
	if err != nil {
		return m, err
	}
	defer os.RemoveAll(stage)
	m.Clone = clone
	if err := m.stage(ctx, source, stage, dest, resume); err != nil {
		return m, err
	}
	return m, m.publish(ctx, stage, dest, receipt)
}

func (m FullManifest) stage(ctx context.Context, source, stage, dest string, resume bool) (err error) {
	path := filepath.Join(stage, "suchi.db")
	key := filepath.Join(stage, ".decrypt-key")
	if _, _, err := transfer(ctx, filepath.Join(source, "archive.db"), path, m.Database, 0o600); err != nil {
		return err
	}
	if _, _, err := transfer(ctx, filepath.Join(source, "credential.key"), key, m.Key, 0o600); err != nil {
		return err
	}
	d, err := db.Open(ctx, path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	if err := m.checkDB(ctx, d, key); err != nil {
		return err
	}
	if m.Clone {
		if err := IsolateClone(ctx, d); err != nil {
			return err
		}
		if err := CheckClone(ctx, d); err != nil {
			return err
		}
	}
	if err := m.restoreBlobs(ctx, source, stage, dest, resume); err != nil {
		return err
	}
	// Render the final absolute targets, not the temporary staging path.
	final, err := blob.At(dest)
	if err != nil {
		return err
	}
	r, err := view.New(d, final, filepath.Join(stage, "rendered"), slog.Default())
	if err != nil {
		return err
	}
	rows, err := d.Read.QueryContext(ctx, `SELECT id FROM documents WHERE trashed_at IS NULL ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if _, err := r.Render(ctx, id); err != nil {
			rows.Close()
			return fmt.Errorf("render document %d: %w", id, err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := checkProjections(ctx, d, stage, final); err != nil {
		return err
	}
	return fsync.Dir(filepath.Join(stage, "rendered"))
}

// Always copy into the private CAS. Even a valid cache entry may have other
// writable names or open handles, so never adopt its inode.
func (m FullManifest) restoreBlobs(ctx context.Context, source, stage, dest string, resume bool) error {
	cas, err := blob.New(stage)
	if err != nil {
		return err
	}
	cache := dest + ".partial-" + m.Database[:12]
	err = os.Mkdir(cache, 0o700)
	existing := errors.Is(err, os.ErrExist)
	if err != nil && !(resume && existing) {
		return fmt.Errorf("create transfer cache (use --resume after interruption): %w", err)
	}
	lock, err := archivelock.Acquire(cache)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := m.copyBlobs(ctx, cas, source, cache, resume); err != nil {
		if resume {
			return err // Each completed transfer is already in the cache.
		}
		// A normal restore only needs a cache if the transfer fails.
		saveErr := filepath.WalkDir(filepath.Join(stage, "blobs"), func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			return os.Rename(path, filepath.Join(cache, entry.Name()))
		})
		return errors.Join(err, saveErr)
	}
	if resume {
		for hash := range m.Blobs {
			if err := os.Remove(filepath.Join(cache, hash)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if err := lock.Close(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(cache, archivelock.FileName)); err != nil {
		return err
	}
	return os.Remove(cache)
}

func (m FullManifest) copyBlobs(ctx context.Context, cas *blob.CAS, source, cache string, resume bool) error {
	for hash, size := range m.Blobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		path, err := cas.Path(hash)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		src := filepath.Join(source, "blobs", hash)
		var n int64
		if resume {
			cached := filepath.Join(cache, hash)
			_, n, err = transfer(ctx, cached, path, hash, 0o640)
			if err != nil {
				// Checkpoint each verified download without writing through
				// an existing cache file. The CAS always gets its own copy.
				if _, _, err := transfer(ctx, src, path, hash, 0o600); err != nil {
					return err
				}
				if err := os.Rename(path, cached); err != nil {
					return err
				}
				_, n, err = transfer(ctx, cached, path, hash, 0o640)
			}
		} else {
			_, n, err = transfer(ctx, src, path, hash, 0o640)
		}
		if err != nil {
			return err
		}
		if n != size {
			return fmt.Errorf("wrong size for blob %s", hash)
		}
	}
	return ctx.Err()
}

func checkProjections(ctx context.Context, d *db.DB, dir string, cas *blob.CAS) error {
	rows, err := d.Read.QueryContext(ctx, `SELECT d.id,coalesce(nullif(d.archive_blob,''),d.original_blob),
		coalesce((SELECT new_path FROM render_moves WHERE document_id=d.id AND state='applied'
		ORDER BY applied_at DESC,id DESC LIMIT 1),'') FROM documents d WHERE trashed_at IS NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var hash, rel string
		if err := rows.Scan(&id, &hash, &rel); err != nil {
			return err
		}
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("missing or invalid filing path for document %d", id)
		}
		want, err := cas.Path(hash)
		if err != nil {
			return err
		}
		got, err := os.Readlink(filepath.Join(dir, "rendered", rel))
		if err != nil || got != want {
			return fmt.Errorf("missing or incorrect filing link for document %d", id)
		}
	}
	return rows.Err()
}

// VerifyRestore compares the restored archive with its pre-start inventory.
func VerifyRestore(ctx context.Context, d *db.DB, key string) (FullManifest, error) {
	dir := filepath.Dir(d.Path)
	m, err := readFull(filepath.Join(dir, receipt))
	if err != nil {
		return m, err
	}
	if _, _, err := transfer(ctx, key, "", m.Key, 0); err != nil {
		return m, err
	}
	if err := m.checkDB(ctx, d, key); err != nil {
		return m, err
	}
	if m.Clone {
		if err := CheckClone(ctx, d); err != nil {
			return m, err
		}
	}
	cas, err := blob.At(dir)
	if err != nil {
		return m, err
	}
	if err := m.checkBlobs(ctx, dir, cas); err != nil {
		return m, err
	}
	if err := checkProjections(ctx, d, dir, cas); err != nil {
		return m, err
	}
	links, err := view.DanglingLinks(filepath.Join(dir, "rendered"))
	if err == nil && len(links) != 0 {
		err = fmt.Errorf("%d dangling links", len(links))
	}
	return m, err
}

// TestRestore never starts the server or runs a job from the restored archive.
func TestRestore(ctx context.Context, source, parent string) (FullManifest, error) {
	tmp, err := os.MkdirTemp(parent, "suchi-drill-")
	if err != nil {
		return FullManifest{}, err
	}
	defer os.RemoveAll(tmp)
	dest := filepath.Join(tmp, "archive")
	m, err := RestoreFull(ctx, source, dest, true, false)
	if err != nil {
		return m, err
	}
	d, err := db.OpenReadOnly(ctx, filepath.Join(dest, "suchi.db"))
	if err != nil {
		return m, err
	}
	defer d.Close()
	return VerifyRestore(ctx, d, filepath.Join(dest, ".decrypt-key"))
}
