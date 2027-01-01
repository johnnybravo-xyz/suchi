// SPDX-License-Identifier: AGPL-3.0-or-later

// POST /api/documents/bulk_edit — one-shot metadata mutation across
// N documents in a single write transaction.
//
// Wire shape:
//
//	{ "documents": [1, 2, 3],
//	  "method": "set_correspondent" | "set_rendered_layout" | "add_tag"
//	          | "remove_tag" | "modify_tags"
//	          | "delete" | "restore"
//	          | "set_sensitivity" | "set_jd_category"
//	          | "rescan_enqueue",
//	  "parameters": { ... method-specific ... } }
//
// Every id is ACL-checked; the response array carries a per-id
// {id, ok, code?} so a partial-permission call surfaces which ids
// succeeded and which were refused. One audit_events row is written
// for the whole batch (documents.bulk_edit) with the count + method,
// not per doc — the response array carries the granular result.
//
// Method names use a bounded verb_object vocabulary so browser and external
// clients share one contract.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/automations"
	"github.com/johnnybravo-xyz/suchi/core/netutil"
	renderpaths "github.com/johnnybravo-xyz/suchi/core/render/paths"
	"github.com/johnnybravo-xyz/suchi/core/render/view"
	"github.com/johnnybravo-xyz/suchi/core/rescan"
	"github.com/johnnybravo-xyz/suchi/core/taxonomy"
	"github.com/johnnybravo-xyz/suchi/core/trash"
)

// BulkEditRequest is the wire input.
type BulkEditRequest struct {
	Documents  []int64        `json:"documents"`
	Method     string         `json:"method"`
	Parameters map[string]any `json:"parameters,omitempty"`
}

// BulkEditItemResult is one row in the response array.
type BulkEditItemResult struct {
	ID   int64  `json:"id"`
	OK   bool   `json:"ok"`
	Code string `json:"code,omitempty"` // populated on failure
}

// BulkEditResponse is what /bulk_edit returns.
type BulkEditResponse struct {
	Method  string               `json:"method"`
	Total   int                  `json:"total"`
	Applied int                  `json:"applied"`
	Results []BulkEditItemResult `json:"results"`
}

// bulkEditMaxDocuments bounds the batch to keep one WriteTx from
// dominating the writer thread. 500 docs = ~500 UPDATE rows in one
// transaction — SQLite handles that in tens of ms.
const bulkEditMaxDocuments = 500

// BulkEdit serves POST /api/documents/bulk_edit. Requires
// documents:write. Owner + admin can see every doc's outcome; a
// non-admin caller sees only-visible ids succeed and the rest
// refused with code="forbidden".
func (s *Server) BulkEdit(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsWrite) {
		return
	}
	p := auth.FromContext(r.Context())
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}

	var body BulkEditRequest
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if len(body.Documents) == 0 {
		s.writeError(w, http.StatusBadRequest, "no_documents",
			"documents[] must contain at least one id")
		return
	}
	if len(body.Documents) > bulkEditMaxDocuments {
		s.writeError(w, http.StatusRequestEntityTooLarge, "too_many_documents",
			fmt.Sprintf("bulk_edit accepts at most %d documents per call", bulkEditMaxDocuments))
		return
	}
	body.Method = strings.TrimSpace(body.Method)
	if body.Method == "" {
		s.writeError(w, http.StatusBadRequest, "missing_method", "method is required")
		return
	}

	// Build per-doc outcome shell up front so authorization refusals
	// keep the request→response id ordering.
	requiredPerm := authz.PermChange
	if body.Method == "trash" || body.Method == "delete" {
		requiredPerm = authz.PermDelete
	}
	decisions, err := s.documentPermissionDecisions(r.Context(), nil, p, body.Documents, requiredPerm)
	if err != nil {
		s.serverErr(w, "bulk_edit.authorize", err)
		return
	}
	results := make([]BulkEditItemResult, len(body.Documents))
	authorized := make([]int64, 0, len(body.Documents))
	for i, id := range body.Documents {
		results[i].ID = id
		if !decisions[id] {
			results[i].Code = "forbidden"
			continue
		}
		authorized = append(authorized, id)
	}

	// Language discovery may run Tesseract. Never probe inside the writer or
	// for an ordinary rescan, which resolves live settings at execution time.
	var ocrEngine, visionTarget string
	var ocrLanguages []string
	if body.Method == "rescan_enqueue" && len(authorized) > 0 && len(body.Parameters) > 0 {
		engine, hasEngine := body.Parameters["ocr_engine"]
		languages, hasLanguages := body.Parameters["ocr_languages"]
		switch {
		case hasEngine && len(body.Parameters) == 2 && !hasLanguages:
			opts, err := s.ResolveVisionOCR(r.Context())
			if err != nil {
				s.serverErr(w, "vision.resolve", err)
				return
			}
			visionTarget = opts.Target()
			if engine != rescan.OCREngineVision || opts.Model == "" || body.Parameters["vision_target"] != visionTarget {
				s.writeError(w, http.StatusBadRequest, "bad_parameters", "Choose the current Vision OCR model again")
				return
			}
			ocrEngine = rescan.OCREngineVision
		case !hasLanguages || len(body.Parameters) != 1:
			s.writeError(w, http.StatusBadRequest, "bad_parameters", "provide only ocr_engine or ocr_languages")
			return
		case hasLanguages:
			status, err := s.effectivePreferences(r.Context())
			if err != nil {
				s.serverErr(w, "bulk_edit.rescan_languages", err)
				return
			}
			ocrLanguages = selectedRescanLanguages(languages, status.availableRescanLanguages(r.Context()))
			if len(ocrLanguages) == 0 {
				s.writeError(w, http.StatusBadRequest, "bad_parameters", "ocr_languages must be a nonempty list of distinct available OCR language codes")
				return
			}
		}
	}

	// Execute the method in one WriteTx across the authorized set.
	// Mark each id ok=true after the tx commits — a per-id error
	// inside the tx aborts the whole batch by design; partial writes
	// would leave the archive in an unrecoverable half-state.
	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		decisions, err := s.documentPermissionDecisions(r.Context(), tx, current, authorized, requiredPerm)
		if err != nil {
			return err
		}
		if body.Method == "rescan_enqueue" {
			authorized = slices.DeleteFunc(authorized, func(id int64) bool { return !decisions[id] })
			issues, err := rescan.EnqueueBulkInTx(r.Context(), tx, rescan.Options{
				SystemID: systemID, IDs: authorized, OCREngine: ocrEngine, OCRLanguages: ocrLanguages, VisionTarget: visionTarget,
			}, len(authorized) != len(results))
			if err != nil {
				return err
			}
			for i, result := range results {
				if !decisions[result.ID] {
					results[i].Code = "forbidden"
				} else {
					results[i].Code = issues[result.ID]
				}
			}
			return nil
		}
		for _, id := range authorized {
			if !decisions[id] {
				return errSystemUnavailable
			}
		}
		if err := s.applyBulkEdit(r, tx, systemID, body.Method, body.Parameters, authorized); err != nil {
			return err
		}
		switch body.Method {
		case "restore":
			return nil
		case "trash", "delete":
			_, err := approvals.ReconcileDocumentChangesInTx(r.Context(), tx, systemID, authorized)
			return err
		default:
			return reconcileClassifierReview(r.Context(), tx, systemID, authorized)
		}
	})
	if err != nil {
		if errors.Is(err, errBadMethod) {
			s.writeError(w, http.StatusBadRequest, "bad_method",
				"unknown method "+body.Method)
			return
		}
		if errors.Is(err, errRenderedLayoutNeedsASN) {
			s.writeError(w, http.StatusConflict, "rendered_layout_requires_archive_number", "this folder layout requires an archive serial number")
			return
		}
		if errors.Is(err, errBadParams) {
			s.writeError(w, http.StatusBadRequest, "bad_parameters", err.Error())
			return
		}
		s.serverErr(w, "bulk_edit.apply", err)
		return
	}
	authorizedSet := map[int64]bool{}
	for _, id := range authorized {
		authorizedSet[id] = true
	}
	applied := 0
	for i := range results {
		if results[i].Code == "" {
			results[i].OK = true
			applied++
		}
	}

	audit.Log(r.Context(), s.DB, s.Log, audit.Event{
		Actor: p, SystemID: systemID, Action: "documents.bulk_edit", ObjectKind: "documents",
		After: map[string]any{
			"method":  body.Method,
			"total":   len(body.Documents),
			"applied": applied,
		},
	})
	switch body.Method {
	case "set_correspondent", "set_rendered_layout", "set_jd_category",
		"set_sensitivity", "add_tag", "remove_tag":
		// The edit has committed; a client disconnect must not skip the rules
		// of the remaining documents.
		ruleCtx := context.WithoutCancel(r.Context())
		for _, result := range results {
			if !result.OK || !authorizedSet[result.ID] {
				continue
			}
			authorizedSet[result.ID] = false
			if err := automations.ApplyOnDocumentUpdated(ruleCtx, s.DB, s.Actions, s.Log, result.ID); err != nil {
				s.Log.Warn("api.bulk_edit.automations", "err", err.Error(), "doc_id", result.ID)
			}
		}
	}

	s.writeJSON(w, http.StatusOK, BulkEditResponse{
		Method: body.Method, Total: len(body.Documents),
		Applied: applied, Results: results,
	})
}

var (
	errBadMethod = errors.New("bulk_edit: unknown method")
	errBadParams = errors.New("bulk_edit: bad parameters")
)

// applyBulkEdit mutates only the IDs authorized by the caller's writer transaction.
func (s *Server) applyBulkEdit(r *http.Request, tx *sql.Tx, systemID int64, method string, params map[string]any, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	now := time.Now().Unix()
	placeholders := strings.Repeat("?,", len(ids)-1) + "?"
	args := make([]any, 0, len(ids)+2)
	switch method {
	case "set_correspondent":
		value, err := paramInt64(params, "correspondent_id")
		if err != nil {
			return err
		}
		if value != 0 {
			var exists bool
			if err := tx.QueryRowContext(r.Context(),
				`SELECT EXISTS (SELECT 1 FROM correspondents WHERE id=? AND system_id=?)`,
				value, systemID,
			).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("%w: correspondent_id is unavailable in this filing system", errBadParams)
			}
		}
		for _, id := range ids {
			before, err := taxonomy.PrimaryCorrespondentID(r.Context(), tx, id)
			if err != nil {
				return err
			}
			if err := taxonomy.SetPrimaryCorrespondent(r.Context(), tx, id, value); err != nil {
				return err
			}
			if before.Valid != (value != 0) || before.Int64 != value {
				if err := view.EnqueueMove(r.Context(), tx, id); err != nil {
					return err
				}
			}
		}
		for _, id := range ids {
			args = append(args, id)
		}
		_, err = tx.ExecContext(r.Context(),
			"UPDATE documents SET updated_at=? WHERE id IN ("+placeholders+")",
			append([]any{now}, args...)...,
		)
		return err
	case "set_rendered_layout", "set_jd_category":
		column, table, parameter := "storage_path_id", "storage_paths", "rendered_layout_id"
		if method == "set_jd_category" {
			column, table, parameter = "jd_category_id", "jd_categories", "jd_category_id"
		}
		value, err := paramInt64(params, parameter)
		if err != nil {
			return err
		}
		var target any
		if value != 0 {
			var exists bool
			if err := tx.QueryRowContext(r.Context(), "SELECT EXISTS (SELECT 1 FROM "+table+" WHERE id=? AND system_id=?)", value, systemID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("%w: %s is unavailable in this filing system", errBadParams, parameter)
			}
			if method == "set_rendered_layout" {
				var template string
				if err := tx.QueryRowContext(r.Context(), `SELECT path FROM storage_paths WHERE id=?`, value).Scan(&template); err != nil {
					return err
				}
				if renderpaths.UsesVariable(template, "asn") {
					checkArgs := make([]any, 0, len(ids))
					for _, id := range ids {
						checkArgs = append(checkArgs, id)
					}
					var missing bool
					if err := tx.QueryRowContext(r.Context(), `
						SELECT EXISTS(
							SELECT 1 FROM documents
							WHERE id IN (`+placeholders+`) AND archive_serial_number IS NULL
						)
					`, checkArgs...).Scan(&missing); err != nil {
						return err
					}
					if missing {
						return errRenderedLayoutNeedsASN
					}
				}
			}
			target = value
		} else if method == "set_jd_category" {
			return fmt.Errorf("%w: a filing category is required", errBadParams)
		}
		changedArgs := make([]any, 0, len(ids)+1)
		for _, id := range ids {
			changedArgs = append(changedArgs, id)
		}
		changedArgs = append(changedArgs, target)
		rows, err := tx.QueryContext(r.Context(),
			"SELECT id FROM documents WHERE id IN ("+placeholders+") AND "+column+" IS NOT ?",
			changedArgs...)
		if err != nil {
			return err
		}
		var changedIDs []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			changedIDs = append(changedIDs, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range changedIDs {
			if err := view.EnqueueMove(r.Context(), tx, id); err != nil {
				return err
			}
		}
		args = append(args, target, now)
		for _, id := range ids {
			args = append(args, id)
		}
		_, err = tx.ExecContext(r.Context(), "UPDATE documents SET "+column+"=?, updated_at=? WHERE id IN ("+placeholders+")", args...)
		return err
	case "set_sensitivity":
		value, ok := params["sensitivity"].(string)
		if !ok || !SensitivityLevels[value] {
			return fmt.Errorf("%w: sensitivity must be one of the allowed levels", errBadParams)
		}
		var target any
		if value != "" {
			target = value
		}
		args = append(args, target, now)
		for _, id := range ids {
			args = append(args, id)
		}
		_, err := tx.ExecContext(r.Context(), "UPDATE documents SET sensitivity=?, updated_at=? WHERE id IN ("+placeholders+")", args...)
		return err
	case "add_tag", "remove_tag":
		value, err := paramInt64(params, "tag_id")
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(r.Context(), "SELECT EXISTS (SELECT 1 FROM tags WHERE id=? AND system_id=?)", value, systemID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("%w: tag is unavailable in this filing system", errBadParams)
		}
		if method == "add_tag" {
			for _, id := range ids {
				var present bool
				if err := tx.QueryRowContext(r.Context(),
					`SELECT EXISTS (SELECT 1 FROM document_tags WHERE document_id=? AND tag_id=?)`,
					id, value,
				).Scan(&present); err != nil {
					return err
				}
				if _, err := tx.ExecContext(r.Context(), `INSERT INTO document_tags(document_id,tag_id) VALUES (?,?)
					ON CONFLICT(document_id,tag_id) DO UPDATE SET classifier_owned=0`, id, value); err != nil {
					return err
				}
				if !present {
					if err := view.EnqueueMove(r.Context(), tx, id); err != nil {
						return err
					}
				}
			}
			return nil
		}
		args = append(args, value)
		for _, id := range ids {
			args = append(args, id)
		}
		// A removal is human intent even when the tag was already absent.
		// Junction row triggers cannot observe that successful no-op.
		if _, err = tx.ExecContext(r.Context(), "UPDATE documents SET tags_revision=tags_revision+1 WHERE id IN ("+placeholders+")", args[1:]...); err != nil {
			return err
		}
		rows, err := tx.QueryContext(r.Context(),
			"DELETE FROM document_tags WHERE tag_id=? AND document_id IN ("+placeholders+") RETURNING document_id",
			args...)
		if err != nil {
			return err
		}
		var changedIDs []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			changedIDs = append(changedIDs, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range changedIDs {
			if err := view.EnqueueMove(r.Context(), tx, id); err != nil {
				return err
			}
		}
		return nil
	case "trash", "delete":
		args = append(args, now, now)
		for _, id := range ids {
			args = append(args, id)
		}
		_, err := tx.ExecContext(r.Context(), "UPDATE documents SET trashed_at=?, updated_at=? WHERE id IN ("+placeholders+") AND trashed_at IS NULL", args...)
		return err
	case "restore":
		cutoff := time.Now().Add(-trash.Retention).Unix()
		checkArgs := []any{cutoff}
		for _, id := range ids {
			checkArgs = append(checkArgs, id)
		}
		var expired bool
		if err := tx.QueryRowContext(r.Context(), "SELECT EXISTS (SELECT 1 FROM documents WHERE trashed_at <= ? AND id IN ("+placeholders+"))", checkArgs...).Scan(&expired); err != nil {
			return err
		}
		if expired {
			return fmt.Errorf("%w: a selected document's 30-day recovery window has expired", errBadParams)
		}
		args = append(args, now)
		for _, id := range ids {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(r.Context(), "UPDATE documents SET trashed_at=NULL, updated_at=? WHERE id IN ("+placeholders+") AND trashed_at IS NOT NULL", args...); err != nil {
			return err
		}
		// Edits made in Trash queue no render work, so restore re-renders.
		for _, id := range ids {
			if err := view.EnqueueMove(r.Context(), tx, id); err != nil {
				return err
			}
		}
		return nil
	}
	return errBadMethod
}

// rescanLanguages exposes choices, not the administrator's runtime settings.
func (s *Server) rescanLanguages(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	p := auth.FromContext(r.Context())
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	status, err := s.effectivePreferences(r.Context())
	if err != nil {
		s.serverErr(w, "documents.rescan_languages", err)
		return
	}
	// An archive with one configured language needs no picker or Tesseract probe.
	available := []string{}
	for _, code := range status.OCRLanguages {
		if code != status.OCRLanguages[0] {
			available = status.availableRescanLanguages(r.Context())
			break
		}
	}
	choices := map[string]any{"available": available}
	if opts, err := s.ResolveVisionOCR(r.Context()); err != nil {
		s.serverErr(w, "vision.resolve", err)
		return
	} else if opts.Model != "" {
		_, local, _ := netutil.ValidateLLMEndpoint(opts.Endpoint, true)
		vision := map[string]any{"model": opts.Model, "hosted": !local, "target": opts.Target()}
		if raw := r.URL.Query().Get("documents"); raw != "" {
			ids := []int64{}
			for part := range strings.SplitSeq(raw, ",") {
				id, err := strconv.ParseInt(part, 10, 64)
				if err != nil || id <= 0 || len(ids) >= bulkEditMaxDocuments {
					s.writeError(w, http.StatusBadRequest, "bad_parameters", "documents must list up to 500 positive document IDs")
					return
				}
				ids = append(ids, id)
			}
			decisions, err := s.documentPermissionDecisions(r.Context(), nil, p, ids, authz.PermChange)
			if err != nil {
				s.serverErr(w, "vision.authorize", err)
				return
			}
			authorized := make([]int64, 0, len(ids))
			for _, id := range ids {
				if decisions[id] {
					authorized = append(authorized, id)
				}
			}
			var rows []rescan.Row
			if len(authorized) > 0 {
				rows, err = rescan.Select(r.Context(), s.DB, rescan.Options{SystemID: systemID, IDs: authorized})
				if err != nil {
					s.serverErr(w, "vision.selection", err)
					return
				}
			}
			issues := rescan.VisionIssues(authorized, rows)
			for _, id := range ids {
				if !decisions[id] {
					issues[id] = "forbidden"
				}
			}
			vision["issues"] = issues
		}
		choices["vision"] = vision
	}
	s.writeJSON(w, http.StatusOK, choices)
}

func (status RuntimePreferencesStatus) availableRescanLanguages(ctx context.Context) []string {
	// HTTP has no discovery protocol. Accept its configured codes as well as
	// locally installed language models when both engines are enabled.
	codes := []string{}
	if packs := status.inspectOCR(ctx); packs != nil {
		codes = packs.Installed
	}
	if slices.Contains(status.OCREngines, "http") {
		codes = append(codes, status.OCRLanguages...)
	}
	codes = slices.DeleteFunc(codes, func(code string) bool {
		return code == "osd" || code == "equ" || !ocrPackCode.MatchString(code)
	})
	slices.Sort(codes)
	return slices.Compact(codes)
}

func selectedRescanLanguages(raw any, available []string) []string {
	values, ok := raw.([]any)
	if !ok || len(values) == 0 || len(values) > len(available) {
		return nil
	}
	selected := make([]string, 0, len(values))
	for _, value := range values {
		code, ok := value.(string)
		if !ok || !slices.Contains(available, code) || slices.Contains(selected, code) {
			return nil
		}
		selected = append(selected, code)
	}
	return selected
}

// reconcileClassifierReview closes classifier-owned review state in the same
// transaction as the human metadata edit.
func reconcileClassifierReview(ctx context.Context, tx *sql.Tx, systemID int64, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM document_tags
		WHERE classifier_owned=1 AND document_id IN (`+strings.Repeat("?,", len(ids)-1)+`?)
		  AND tag_id IN (SELECT id FROM tags WHERE slug='needs-review')
		RETURNING document_id`, args...)
	if err != nil {
		return err
	}
	var untagged []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		untagged = append(untagged, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// The removed review tag was part of the rendered `tag_list`.
	for _, id := range untagged {
		if err := view.EnqueueMove(ctx, tx, id); err != nil {
			return err
		}
	}
	_, err = approvals.ReconcileDocumentChangesInTx(ctx, tx, systemID, ids)
	return err
}

// paramInt64 coerces a JSON number or numeric string into int64. JSON numbers
// decode as float64 by default. Zero is allowed; it means
// "unset the FK" for set_* operations.
func paramInt64(params map[string]any, key string) (int64, error) {
	raw, ok := params[key]
	if !ok {
		return 0, fmt.Errorf("%w: parameters.%s is required", errBadParams, key)
	}
	switch v := raw.(type) {
	case json.Number:
		out, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%w: parameters.%s must be an integer", errBadParams, key)
		}
		return out, nil
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	case string:
		out, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w: parameters.%s must parse as an integer", errBadParams, key)
		}
		return out, nil
	}
	return 0, fmt.Errorf("%w: parameters.%s type not supported", errBadParams, key)
}
