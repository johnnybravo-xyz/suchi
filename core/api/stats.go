// SPDX-License-Identifier: AGPL-3.0-or-later

// /api/stats/ — one-shot dashboard counters.
//
// List counters follow the newest visible version; operational counters
// include work on older versions too.

package api

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/postingest"
	"github.com/johnnybravo-xyz/suchi/core/searchquery"
)

// StatsResponse is the dashboard's one-round-trip payload. Every count is
// visibility-, owner-, or admin-scoped. Missing access silently zeroes
// operational counters rather than breaking a member's dashboard.
type StatsResponse struct {
	DocumentsTotal      int64 `json:"documents_total"`
	TrashCount          int64 `json:"trash_count"`
	InboxCount          int64 `json:"inbox_count"`
	InboxCategoryID     int64 `json:"inbox_category_id,omitempty"`
	PendingApprovals    int64 `json:"pending_approvals"`
	PendingIntelligence int64 `json:"pending_intelligence"`
	DeadJobs            int64 `json:"dead_jobs"`
	MailboxErrors       int64 `json:"mailbox_errors"`
	Ingested7d          int64 `json:"ingested_7d"`
	// Visible live documents with unfinished pipeline work: reading covers
	// extraction/OCR, classifying covers the optional model step.
	ProcessingReading     int64 `json:"processing_reading"`
	ProcessingClassifying int64 `json:"processing_classifying"`
	ProcessingPaused      bool  `json:"processing_paused"`
	ProcessingAttention   bool  `json:"processing_attention"`
}

// GetStats serves GET /api/stats/. Requires documents:read.
func (s *Server) GetStats(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	p := auth.FromContext(r.Context())
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	ctx := r.Context()
	// Admin-only operational counters exclude demo visitors.
	isAdmin := p.Role == "admin"

	var (
		groups       []int64
		capabilities authz.Set
		err          error
	)
	if !isAdmin {
		groups, err = s.principalGroups(ctx, p.UserID)
		if err != nil {
			s.serverErr(w, "stats.load_groups", err)
			return
		}
		if p.Kind != PrincipalKindDemoAnon {
			capabilities, err = s.userCapabilities(ctx, p.UserID)
			if err != nil {
				s.serverErr(w, "stats.capabilities", err)
				return
			}
		}
	}

	var out StatsResponse

	vf, docArgs := documentVisibilityWhere(ctx, p, groups)
	docWhere := "d.trashed_at IS NULL AND " + vf

	// Start with the sparse encrypted and dead-job indexes, not the whole
	// archive. As in intake, active pipeline work outranks a stopped job.
	args := []any{postingest.Kind, postingest.PostClassifyKind, postingest.Kind, postingest.PostClassifyKind}
	args = append(args, docArgs...)
	if err := s.DB.Read.QueryRowContext(ctx, `
		SELECT COALESCE(inbox_category_id, 0), processing_paused, EXISTS (
			SELECT 1 FROM (
				SELECT id FROM documents WHERE encryption_state = 'encrypted'
				UNION ALL
				SELECT j.doc_id FROM jobs j
				WHERE j.state = 'dead' AND j.kind IN (?, ?)
				  AND NOT EXISTS (
				      SELECT 1 FROM jobs active WHERE active.doc_id = j.doc_id
				        AND active.state IN ('pending', 'running') AND active.kind IN (?, ?)
				  )
			) attention CROSS JOIN documents d ON d.id = attention.id
			WHERE `+docWhere+`
		) FROM jd_systems WHERE id = ?`, append(args, systemID)...,
	).Scan(&out.InboxCategoryID, &out.ProcessingPaused, &out.ProcessingAttention); err != nil {
		s.serverErr(w, "stats.system", err)
		return
	}

	// Apply the same latest-visible rule as Documents once for all three cards.
	latest, latestArgs := documentVersionWhere(ctx, p, groups, searchquery.VersionLatest)
	args = append([]any{out.InboxCategoryID}, docArgs...)
	args = append(args, latestArgs...)
	if err := s.DB.Read.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE d.jd_category_id = ?),
		       COUNT(*) FILTER (WHERE d.created_at BETWEEN unixepoch('now', '-7 days') AND unixepoch())
		FROM documents d WHERE `+docWhere+` AND `+latest, args...,
	).Scan(&out.DocumentsTotal, &out.InboxCount, &out.Ingested7d); err != nil {
		s.serverErr(w, "stats.documents", err)
		return
	}
	// Sharing a document doesn't grant access to its owner's Trash.
	recoverable, trashArgs := trashWhere(systemID, p)
	if err := scanCount(ctx, s.DB.Read,
		"SELECT COUNT(*) FROM documents d WHERE "+recoverable, trashArgs, &out.TrashCount); err != nil {
		s.serverErr(w, "stats.trash", err)
		return
	}
	// The classifier can be queued before the reading job settles. Count
	// that handoff once, as reading, just like the intake breakdown.
	var processing int64
	if err := s.DB.Read.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT CASE WHEN j.kind = ? THEN d.id END), COUNT(DISTINCT d.id)
		FROM jobs j JOIN documents d ON d.id = j.doc_id
		WHERE j.state IN ('pending', 'running') AND j.kind IN (?, ?) AND `+docWhere,
		append([]any{postingest.Kind, postingest.Kind, postingest.PostClassifyKind}, docArgs...)...,
	).Scan(&out.ProcessingReading, &processing); err != nil {
		s.serverErr(w, "stats.processing", err)
		return
	}
	out.ProcessingClassifying = processing - out.ProcessingReading

	pendingApprovals, err := s.countVisibleApprovalTasks(ctx, "open", "claimed")
	if err != nil {
		s.serverErr(w, "stats.approvals", err)
		return
	}
	out.PendingApprovals = int64(pendingApprovals)

	canReviewIntelligence := isAdmin || capabilities.Has(authz.CapArchiveIntelligence)
	if canReviewIntelligence {
		out.PendingIntelligence, err = intelligenceCountForPrincipal(ctx, s, p, groups, "pending")
		if err != nil {
			s.serverErr(w, "stats.intelligence", err)
			return
		}
	}

	if isAdmin {
		err = scanCount(ctx, s.DB.Read, `
			SELECT COUNT(*) FROM email_accounts
			WHERE system_id = ? AND enabled = 1 AND COALESCE(last_error, '') <> ''`,
			[]any{systemID}, &out.MailboxErrors)
	} else if capabilities.Has(authz.CapMailboxes) {
		err = scanCount(ctx, s.DB.Read, `
			SELECT COUNT(*) FROM email_accounts
			WHERE system_id = ? AND owner_id = ? AND enabled = 1
			  AND COALESCE(last_error, '') <> ''`,
			[]any{systemID, p.UserID}, &out.MailboxErrors)
	}
	if err != nil {
		s.serverErr(w, "stats.mailbox_errors", err)
		return
	}

	// Dead jobs — admin only. Members see 0 so the dashboard doesn't
	// leak "the archive is broken" to non-admins.
	if isAdmin {
		if err := scanCount(ctx, s.DB.Read,
			`SELECT COUNT(*) FROM jobs WHERE state='dead' AND system_id = ?`, []any{systemID}, &out.DeadJobs); err != nil {
			s.serverErr(w, "stats.dead_jobs", err)
			return
		}
	}

	s.writeJSON(w, http.StatusOK, out)
}

func scanCount(ctx context.Context, db *sql.DB, q string, args []any, out *int64) error {
	return db.QueryRowContext(ctx, q, args...).Scan(out)
}
