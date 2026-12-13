// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/jd"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/postingest"
)

// Each live document contributes to exactly one source. Filing, assigned
// suggestions and processing are independent: even a filed document can be
// awaiting a tag decision or a rescan.
type intakeSource struct {
	Source          string `json:"source"`
	Documents       int    `json:"documents"`
	Inbox           int    `json:"inbox"`
	WithSuggestions int    `json:"with_suggestions"`
	Reading         int    `json:"reading"`
	Classifying     int    `json:"classifying"`
	Stopped         int    `json:"stopped"`
	Encrypted       int    `json:"encrypted"`
}

// Keep the archive-wide breakdown off the shell's periodic stats request.
func (s *Server) intakeStats(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	p := auth.FromContext(r.Context())
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	ctx := r.Context()
	inbox, err := jd.InboxCategoryID(ctx, s.DB, systemID)
	if err != nil {
		s.serverErr(w, "intake.inbox", err)
		return
	}
	visible, docArgs, err := s.collectionVisibility(ctx, p)
	if err != nil {
		s.serverErr(w, "intake.visibility", err)
		return
	}
	access, accessArgs, err := s.approvalAccessSQL(ctx)
	if err != nil {
		s.serverErr(w, "intake.approvals", err)
		return
	}
	assignee, assigneeArgs := approvalAssigneeSQL(p.UserID, p.Role)
	args := []any{postingest.Kind, systemID, postingest.Kind, postingest.PostClassifyKind, approvals.DocumentChangeSlug}
	args = append(args, assigneeArgs...)
	args = append(args, accessArgs...)
	args = append(args, inbox)
	args = append(args, docArgs...)

	// Collapse jobs and decisions before joining. Active work outranks a
	// stopped job; reading outranks classification during handoff. Use the
	// same acquisition order as Document Detail, not the latest duplicate.
	rows, err := s.DB.Read.QueryContext(ctx, `
		WITH work AS (
			SELECT doc_id, MAX(CASE WHEN state = 'dead' THEN 1 WHEN kind = ? THEN 3 ELSE 2 END) AS stage
			FROM jobs
			WHERE system_id = ? AND kind IN (?, ?) AND state IN ('pending', 'running', 'dead')
			GROUP BY doc_id
		), suggestions AS (
			SELECT DISTINCT r.doc_id
			FROM approval_tasks t
			JOIN approval_runs r ON r.id = t.run_id
			JOIN approval_defs def ON def.id = r.def_id
			JOIN documents doc ON doc.id = r.doc_id
			WHERE def.slug = ? AND t.status IN ('open', 'claimed')
			  AND (`+assignee+`) AND (`+access+`) AND `+approvalTaskVisibilitySQL+`
		)
		SELECT COALESCE(NULLIF(src.client, ''), src.kind, 'unknown') AS source,
		       COUNT(*), COUNT(*) FILTER (WHERE d.jd_category_id = ?), COUNT(suggestions.doc_id),
		       COUNT(*) FILTER (WHERE work.stage = 3), COUNT(*) FILTER (WHERE work.stage = 2),
		       COUNT(*) FILTER (WHERE work.stage = 1), COUNT(*) FILTER (WHERE d.encryption_state = 'encrypted')
		FROM documents d
		LEFT JOIN document_sources src ON src.id = (
			SELECT id FROM document_sources WHERE document_id = d.id ORDER BY observed_at, id LIMIT 1
		)
		LEFT JOIN work ON work.doc_id = d.id
		LEFT JOIN suggestions ON suggestions.doc_id = d.id
		WHERE d.trashed_at IS NULL AND (`+visible+`)
		GROUP BY source ORDER BY COUNT(*) DESC, source`, args...)
	if err != nil {
		s.serverErr(w, "intake.query", err)
		return
	}
	defer rows.Close()
	sources := []intakeSource{}
	for rows.Next() {
		var row intakeSource
		if err := rows.Scan(&row.Source, &row.Documents, &row.Inbox, &row.WithSuggestions,
			&row.Reading, &row.Classifying, &row.Stopped, &row.Encrypted); err != nil {
			s.serverErr(w, "intake.scan", err)
			return
		}
		sources = append(sources, row)
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "intake.rows", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"sources": sources})
}
