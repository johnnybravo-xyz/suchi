// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
)

// The browser already has the filing tree. Count only categories the caller can
// open, using the same live-version and visibility rules as their contents.
func (s *Server) listDocumentFolders(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	p, _ := s.requireCapability(w, r, authz.CapBrowseFolders)
	if p == nil {
		return
	}
	if _, ok := s.requireSystem(w, r, p); !ok {
		return
	}
	where, args, ok := s.documentListWhere(w, r, documentScope{}, false)
	if !ok {
		return
	}
	rows, err := s.DB.Read.QueryContext(r.Context(), `
		SELECT d.jd_category_id, COUNT(*) FROM documents d
		WHERE `+where+` GROUP BY d.jd_category_id`, args...)
	if err != nil {
		s.serverErr(w, "folders.query", err)
		return
	}
	defer rows.Close()
	counts := make(map[int64]int)
	for rows.Next() {
		var id int64
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			s.serverErr(w, "folders.scan", err)
			return
		}
		counts[id] = count
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "folders.rows", err)
		return
	}
	s.writeJSON(w, http.StatusOK, counts)
}
