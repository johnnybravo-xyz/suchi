// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/auth"
)

// hashLookupMaxHashes matches the bulk_edit batch cap.
const hashLookupMaxHashes = 500

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// HashLookupRequest is the body of POST /api/documents/hash-lookup.
type HashLookupRequest struct {
	SHA256 []string `json:"sha256"`
}

// HashLookupResponse lists the requested hashes the caller already owns.
type HashLookupResponse struct {
	Known []string `json:"known"`
}

// HashLookup serves POST /api/documents/hash-lookup. Companion folder import
// calls it before uploading so unchanged files are never sent again.
//
// Invariant: matches use the same (system, owner, original_blob) key as upload
// dedup, so the answer reveals nothing an upload of the same bytes would not.
// Trashed documents count as known so a folder rescan never undoes a delete.
func (s *Server) HashLookup(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	p := auth.FromContext(r.Context())
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}

	var body HashLookupRequest
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if len(body.SHA256) == 0 || len(body.SHA256) > hashLookupMaxHashes {
		s.writeError(w, http.StatusBadRequest, "bad_sha256",
			fmt.Sprintf("sha256[] must contain 1 to %d hashes", hashLookupMaxHashes))
		return
	}
	args := make([]any, 0, len(body.SHA256)+2)
	args = append(args, systemID, p.UserID)
	for _, hash := range body.SHA256 {
		if !sha256Hex.MatchString(hash) {
			s.writeError(w, http.StatusBadRequest, "bad_sha256",
				"each sha256 must be 64 lowercase hex characters")
			return
		}
		args = append(args, hash)
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(body.SHA256)), ",")
	rows, err := s.DB.Read.QueryContext(r.Context(), `
		SELECT DISTINCT original_blob FROM documents
		WHERE system_id = ? AND owner_id = ? AND original_blob IN (`+placeholders+`)
		ORDER BY original_blob`, args...)
	if err != nil {
		s.serverErr(w, "hash_lookup.query", err)
		return
	}
	defer rows.Close()
	response := HashLookupResponse{Known: []string{}}
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			s.serverErr(w, "hash_lookup.scan", err)
			return
		}
		response.Known = append(response.Known, hash)
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "hash_lookup.rows", err)
		return
	}
	s.writeJSON(w, http.StatusOK, response)
}
