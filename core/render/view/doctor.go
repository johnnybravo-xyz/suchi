// SPDX-License-Identifier: AGPL-3.0-or-later

package view

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/johnnybravo-xyz/suchi/core/render/paths"
	"github.com/johnnybravo-xyz/suchi/core/render/view/pathclaim"
)

// DanglingLinks returns relative symlink paths, never traversing linked directories.
// Finish the walk before repairing: rendering can move entries between directories.
func DanglingLinks(root string) ([]string, error) {
	var links []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root && !entry.IsDir() {
			return fmt.Errorf("rendered root is not a directory")
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		links = append(links, rel)
		return nil
	})
	return links, err
}

// RepairDanglingLink requires exclusive archive ownership and a successful CAS
// scrub. Never infer ownership from an ID in a filename or a CAS-shaped target.
func (r *Renderer) RepairDanglingLink(ctx context.Context, relative string) error {
	dir, name, err := r.documentParent(relative, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	link, err := dir.Readlink(name)
	if err != nil {
		return err
	}
	hash := filepath.Base(link)
	if !paths.MatchesCASLink(link, hash) {
		return errors.New("not a Suchi CAS target")
	}
	if _, err := os.Stat(link); !errors.Is(err, fs.ErrNotExist) {
		return err // already repaired by a previous render, or inaccessible
	}
	var id int64
	var owners int
	err = r.db.Read.QueryRowContext(ctx, `
		SELECT count(DISTINCT d.id), coalesce(min(d.id),0)
		FROM render_moves m JOIN documents d ON d.id=m.document_id
		WHERE d.trashed_at IS NULL AND m.state='applied' AND (
			(m.new_path=?1 AND ?2 IN (m.new_blob,d.original_blob,d.archive_blob)) OR
			(m.prev_path=?1 AND ?2 IN (m.prev_blob,d.original_blob,d.archive_blob))
		)`, relative, hash).Scan(&owners, &id)
	if err != nil {
		return err
	}
	if owners != 1 {
		return errors.New("no unique live owner with matching journal path and blob")
	}
	current, err := r.Render(ctx, id)
	if err != nil {
		return err
	}
	if pathclaim.Key(current) == pathclaim.Key(relative) {
		return nil
	}
	// Render handles the previous projection, but older abandoned paths can
	// predate it. Recheck the target and reuse normal claim and ownership checks.
	now, err := dir.Readlink(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if now != link {
		return errors.New("link changed during repair")
	}
	return r.removeDocumentLink(ctx, id, relative)
}
