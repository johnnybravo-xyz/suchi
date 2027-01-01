// SPDX-License-Identifier: AGPL-3.0-or-later

// GET /api/documents/ — paginated ACL-scoped list.
//
// Query params (all optional):
//
//   page, page_size           — DRF-style; ParsePageParams caps.
//   ordering                  — allow-listed column with optional
//                               `-` prefix. Default `-created_at`.
//   jd_category_id            — exact match on the JD filing chip.
//   sensitivity               — one of the SensitivityLevels keys.
//   split_origin_id          — live QR-split children for an accepted upload.
//   tags__id__in              — CSV of tag ids; document must carry
//                               EVERY id (AND semantics).
//   correspondents__id__in    — CSV of correspondent ids; document
//                               matches ANY (OR semantics — one doc
//                               with 2 correspondents shouldn't need
//                               both ids to appear).
//   correspondents__isnull   — "true" to match documents without any correspondent.
//   q                         — shared rich text + metadata query.
//   created_at__gte, __lte    — unix seconds inclusive.
//   trashed                   — "1" / "true" to show only trashed
//                               docs; anything else = live only.
//   share_link               — "active" for documents in a current
//                               share link created by the caller.
//
// Every caller is constrained to its selected system and document permissions.
// The unnamed default demo archive retains its corpus exception.

package api

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/postingest"
)

// DocumentListRow is the projection each result carries. Slimmer
// than DocumentDetail (no `content`, no per-doc versions/versions
// history) — a 100-row page shouldn't drag OCR text into every
// response. Detail hydration happens on the /{id} route.
type DocumentListRow struct {
	ID                  int64  `json:"id"`
	SystemCode          string `json:"system_code,omitempty"`
	JDAddress           string `json:"jd_address,omitempty"`
	Title               string `json:"title"`
	MIME                string `json:"mime_type,omitempty"`
	OriginalSize        int64  `json:"original_size,omitempty"`
	JDCategoryID        int64  `json:"jd_category_id,omitempty"`
	JDCategoryCode      int64  `json:"jd_category_code,omitempty"`
	JDCategoryName      string `json:"jd_category_name,omitempty"`
	JDAreaName          string `json:"jd_area_name,omitempty"`
	Sensitivity         string `json:"sensitivity,omitempty"`
	ThumbSHA            string `json:"thumb_sha,omitempty"` // client renders /api/documents/{id}/thumb when set
	SplitOriginID       int64  `json:"split_origin_id,omitempty"`
	SplitIndex          *int64 `json:"split_index,omitempty"`
	ArchiveSerialNumber *int64 `json:"archive_serial_number,omitempty"`
	// EncryptionState is "" (never encrypted, or decrypted-at-boot),
	// "encrypted" (needs a password), or "decrypted". The SPA reads
	// this to render an inline unlock affordance on the Inbox row —
	// no separate /pending-decryption round-trip needed.
	EncryptionState string `json:"encryption_state,omitempty"`
	Processing      bool   `json:"processing,omitempty"`
	OCRReviewID     int64  `json:"ocr_review_id,omitempty"`
	// AddedAt is when Suchi ingested the document; CreatedAt carries the
	// upstream date (an email's Date header or an import sidecar).
	AddedAt   int64  `json:"added_at"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	TrashedAt *int64 `json:"trashed_at,omitempty"`
	// Tags + correspondents surfaced as the flat forms the SPA row
	// renders. Empty slices, not null.
	Tags           []string          `json:"tags"`
	TagNames       map[string]string `json:"tag_names,omitempty"`
	Correspondents []string          `json:"correspondents,omitempty"`
}

// listOrderingAllow is the closed set of columns callers can order
// by. Anything outside this map falls back to the default. Keeps
// user input out of the SQL string concatenation.
var listOrderingAllow = map[string]string{
	"created_at":  "d.created_at, d.id",
	"-created_at": "d.created_at DESC, d.id DESC",
	// Rows from before added_at existed fall back to created_at.
	"added_at":    "COALESCE(d.added_at, d.created_at), d.id",
	"-added_at":   "COALESCE(d.added_at, d.created_at) DESC, d.id DESC",
	"updated_at":  "d.updated_at, d.id",
	"-updated_at": "d.updated_at DESC, d.id DESC",
	"title":       "d.title, d.id",
	"-title":      "d.title DESC, d.id DESC",
}

// documentListWhere keeps the document list and saved View projections on
// identical query, Trash, permission and version semantics before pagination.
func (s *Server) documentListWhere(w http.ResponseWriter, r *http.Request, scope documentScope, trashed bool) (string, []any, bool) {
	p := auth.FromContext(r.Context())
	var where []string
	var args []any
	queryPlan, err := s.compileQuery(r.Context(), scope.Query)
	if err != nil {
		if !s.writeQueryError(w, "docs.list", scope.Query, err) {
			s.serverErr(w, "docs.list.compile_query", err)
		}
		return "", nil, false
	}

	// The route defaults to live documents unless either the legacy
	// trashed toggle or the shared query language chooses trash state.
	if trashed {
		where = append(where, "d.trashed_at IS NOT NULL")
	} else if !queryPlan.HasTrashFilter {
		where = append(where, "d.trashed_at IS NULL")
	}

	versionMode, err := resolveDocumentVersionMode(
		scope, queryPlan,
		len(scope.DocumentIDs) > 0 || trashed || queryPlan.SelectsTrash,
	)
	if err != nil {
		scopeErr := err.(*documentScopeError)
		s.writeError(w, http.StatusBadRequest, scopeErr.Code, scopeErr.Message)
		return "", nil, false
	}

	where, args = appendDocumentScopePredicates(r.Context(), where, args, scope, p)

	where, args = appendQueryPredicates(where, args, queryPlan)

	frag, vargs, groups, err := s.collectionVisibilityWithGroups(r.Context(), p)
	if err != nil {
		s.serverErr(w, "docs.list.visibility", err)
		return "", nil, false
	}
	where = append(where, frag)
	args = append(args, vargs...)
	where, args = appendDocumentFieldPresence(where, args, p, groups, queryPlan)
	versionWhere, versionArgs := documentVersionWhere(r.Context(), p, groups, versionMode)
	if versionWhere != "" {
		where = append(where, versionWhere)
		args = append(args, versionArgs...)
	}

	return strings.Join(where, " AND "), args, true
}

// ListDocuments serves GET /api/documents/. Wired in api.go.
func (s *Server) ListDocuments(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	p := auth.FromContext(r.Context())
	if _, ok := s.requireSystem(w, r, p); !ok {
		return
	}
	q := r.URL.Query()
	scope, err := documentScopeFromQuery(q)
	if err != nil {
		if scopeErr, ok := err.(*documentScopeError); ok {
			s.writeError(w, http.StatusBadRequest, scopeErr.Code, scopeErr.Message)
			return
		}
		s.serverErr(w, "docs.list.parse_scope", err)
		return
	}
	trashed := q.Get("trashed")
	whereSQL, args, ok := s.documentListWhere(w, r, scope, trashed == "1" || trashed == "true")
	if !ok {
		return
	}
	if v := q.Get("split_origin_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			s.writeError(w, http.StatusBadRequest, "bad_split_origin_id", "split_origin_id must be a positive integer")
			return
		}
		whereSQL += " AND d.split_origin_id = ?"
		args = append(args, id)
	}

	// Ordering.
	ordering := q.Get("ordering")
	orderBy, ok := listOrderingAllow[ordering]
	if !ok {
		orderBy = listOrderingAllow["-created_at"]
	}

	// COUNT — envelope carries the total pre-limit. Keep it separate: the page
	// query can stop after one ordered page, while COUNT(*) OVER () in it would
	// build every matching row first. On the 10,000-document benchmark archive
	// that made text-filtered lists 3-7x slower (hack/bench/read).
	var total int
	fromSQL := "documents d"
	countSQL := "SELECT COUNT(*) FROM " + fromSQL + " WHERE " + whereSQL
	if err := s.DB.Read.QueryRowContext(r.Context(), countSQL, args...).Scan(&total); err != nil {
		s.serverErr(w, "docs.list.count", err)
		return
	}

	pp := ParsePageParams(r, 50, 200)
	rowArgs := make([]any, 0, len(args)+5)
	rowArgs = append(rowArgs, ocrReviewSession(p), postingest.Kind, postingest.PostClassifyKind)
	rowArgs = append(rowArgs, args...)
	rowArgs = append(rowArgs, pp.PageSize, pp.Offset())

	rows, err := s.DB.Read.QueryContext(r.Context(), `
		SELECT d.id, d.title, js.code,
		       COALESCE(d.mime_type, ''), d.original_size,
		       COALESCE(d.jd_category_id, 0),
		       COALESCE(jc.code, 0), COALESCE(jc.name, ''), COALESCE(ja.name, ''),
		       COALESCE(d.sensitivity, ''),
		       COALESCE(d.thumb_sha, ''),
		       d.split_origin_id, d.split_index,
		       d.archive_serial_number,
		       COALESCE(d.encryption_state, ''),
		       CASE WHEN ? AND d.trashed_at IS NULL THEN
		           COALESCE((SELECT id FROM ocr_reviews WHERE document_id = d.id), 0)
		       ELSE 0 END,
		       EXISTS (SELECT 1 FROM jobs j WHERE j.doc_id = d.id AND j.state IN ('pending', 'running') AND j.kind IN (?, ?)),
		       COALESCE(d.added_at, d.created_at), d.created_at, d.updated_at, d.trashed_at
		  FROM `+fromSQL+`
		  JOIN jd_systems js ON js.id = d.system_id
		  LEFT JOIN jd_categories jc ON jc.id = d.jd_category_id
		  LEFT JOIN jd_areas      ja ON ja.code_start = jc.area_start AND ja.system_id = d.system_id
		 WHERE `+whereSQL+`
		 ORDER BY `+orderBy+`
		 LIMIT ? OFFSET ?`, rowArgs...)
	if err != nil {
		s.serverErr(w, "docs.list.query", err)
		return
	}
	defer rows.Close()

	out := []DocumentListRow{}
	var ids, reviewIDs []int64
	for rows.Next() {
		var (
			row           DocumentListRow
			trashed       sql.NullInt64
			splitIndex    sql.NullInt64
			archiveNumber sql.NullInt64
		)
		if err := rows.Scan(&row.ID, &row.Title, &row.SystemCode, &row.MIME, &row.OriginalSize,
			&row.JDCategoryID, &row.JDCategoryCode, &row.JDCategoryName, &row.JDAreaName,
			&row.Sensitivity, &row.ThumbSHA, &row.SplitOriginID, &splitIndex, &archiveNumber,
			&row.EncryptionState, &row.OCRReviewID, &row.Processing,
			&row.AddedAt, &row.CreatedAt, &row.UpdatedAt, &trashed); err != nil {
			s.serverErr(w, "docs.list.scan", err)
			return
		}
		if trashed.Valid {
			v := trashed.Int64
			row.TrashedAt = &v
		}
		if splitIndex.Valid {
			v := splitIndex.Int64
			row.SplitIndex = &v
		}
		if archiveNumber.Valid {
			v := archiveNumber.Int64
			row.ArchiveSerialNumber = &v
		}
		row.JDAddress = systems.Address(row.SystemCode, int(row.JDCategoryCode))
		row.Tags = []string{}
		out = append(out, row)
		ids = append(ids, row.ID)
		if row.OCRReviewID != 0 {
			reviewIDs = append(reviewIDs, row.ID)
		}
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "docs.list.rows", err)
		return
	}

	if len(reviewIDs) > 0 {
		editable, err := s.documentPermissionDecisions(r.Context(), nil, p, reviewIDs, authz.PermChange)
		if err != nil {
			s.serverErr(w, "docs.list.review_permissions", err)
			return
		}
		for i := range out {
			if out[i].OCRReviewID != 0 && !editable[out[i].ID] {
				out[i].OCRReviewID = 0
			}
		}
	}

	// Hydrate tags + correspondents in one batch per relation.
	if len(ids) > 0 {
		if err := hydrateTagsForList(r.Context(), s.DB.Read, out, ids); err != nil {
			s.serverErr(w, "docs.list.tags", err)
			return
		}
		if err := hydrateCorrespondentsForList(r.Context(), s.DB.Read, out, ids); err != nil {
			s.serverErr(w, "docs.list.correspondents", err)
			return
		}
	}

	s.writeJSON(w, http.StatusOK, BuildEnvelope(r, total, pp, out))
}

// Slugs double as display names unless the original label differs.
func addTagName(names map[string]string, slug, name string) map[string]string {
	if name == slug {
		return names
	}
	if names == nil {
		names = make(map[string]string)
	}
	names[slug] = name
	return names
}

// hydrateTagsForList populates tags and display names in one query.
func hydrateTagsForList(ctx context.Context, rdb *sql.DB, out []DocumentListRow, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := strings.Repeat("?,", len(ids)-1) + "?"
	args := make([]any, len(ids))
	byID := make(map[int64]*DocumentListRow, len(ids))
	for i, id := range ids {
		args[i] = id
		byID[id] = &out[i]
	}
	rows, err := rdb.QueryContext(ctx, `
		SELECT dt.document_id, t.slug, t.name
		  FROM document_tags dt
		  JOIN tags t ON t.id = dt.tag_id
		 WHERE dt.document_id IN (`+placeholders+`)
		 ORDER BY dt.document_id, t.slug`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var slug, name string
		if err := rows.Scan(&id, &slug, &name); err != nil {
			return err
		}
		row := byID[id]
		row.Tags = append(row.Tags, slug)
		row.TagNames = addTagName(row.TagNames, slug, name)
	}
	return rows.Err()
}

// hydrateCorrespondentsForList reads every canonical correspondent relation.
func hydrateCorrespondentsForList(ctx context.Context, rdb *sql.DB, out []DocumentListRow, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := strings.Repeat("?,", len(ids)-1) + "?"
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := rdb.QueryContext(ctx, `
		SELECT dc.document_id, c.name
		FROM document_correspondents dc
		JOIN correspondents c ON c.id = dc.correspondent_id
		WHERE dc.document_id IN (`+placeholders+`)
		ORDER BY dc.document_id, c.name`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	byDoc := map[int64][]string{}
	for rows.Next() {
		var (
			id   int64
			name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		byDoc[id] = append(byDoc[id], name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range out {
		if v, ok := byDoc[out[i].ID]; ok {
			out[i].Correspondents = v
		}
	}
	return nil
}
