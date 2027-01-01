// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/jobs"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/postingest"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func ocrReviewSession(p *pluginapi.Principal) bool {
	return p != nil && p.Kind == "user" && p.TokenID == 0 && p.SessionID != ""
}

func (s *Server) ocrReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p := auth.FromContext(r.Context())
	if !ocrReviewSession(p) {
		s.writeError(w, http.StatusUnauthorized, "session_required", "a browser session is required")
		return
	}
	id, err := parseIDPath(r)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_id", "invalid document id")
		return
	}
	if !s.authorize(w, r, p, authz.KindDocument, id, authz.PermChange) {
		return
	}
	ctx := r.Context()
	if r.Method != http.MethodPost {
		var review struct {
			ID      int64  `json:"id"`
			Content string `json:"content"`
		}
		err := s.DB.Read.QueryRowContext(ctx, `
			SELECT o.id, o.content FROM ocr_reviews o JOIN documents d ON d.id = o.document_id
			WHERE d.id = ? AND d.trashed_at IS NULL`, id).Scan(&review.ID, &review.Content)
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, http.StatusNotFound, "not_found", "no pending OCR review")
		} else if err != nil {
			s.serverErr(w, "ocr_review.read", err)
		} else {
			s.writeJSON(w, http.StatusOK, review)
		}
		return
	}

	var in struct {
		ID     int64 `json:"id"`
		Accept *bool `json:"accept"`
	}
	if err := decodeJSON(r, &in); err != nil || in.ID <= 0 || in.Accept == nil {
		s.writeError(w, http.StatusBadRequest, "bad_body", "review id and boolean accept required")
		return
	}
	var record audit.Record
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := requireLiveSession(ctx, tx, p); err != nil {
			return err
		}
		allowed, err := s.authorized(ctx, tx, p, authz.KindDocument, id, authz.PermChange)
		if err != nil {
			return err
		}
		if !allowed {
			return errNotFound
		}
		var current int64
		var processing bool
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(o.id, 0),
			       EXISTS (SELECT 1 FROM jobs j WHERE j.doc_id = d.id AND j.state IN ('pending', 'running') AND j.kind IN (?, ?))
			FROM documents d LEFT JOIN ocr_reviews o ON o.document_id = d.id
			WHERE d.id = ? AND d.trashed_at IS NULL`, postingest.Kind, postingest.PostClassifyKind, id).Scan(&current, &processing); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errNotFound
			}
			return err
		}
		if current != in.ID {
			return errStaleOCRReview
		}
		if *in.Accept {
			if processing {
				return errOCRReviewProcessing
			}
			var content []byte
			if err := tx.QueryRowContext(ctx, `
				UPDATE documents SET content = (SELECT content FROM ocr_reviews WHERE id = ?),
				content_source = 'server', extraction_note = '', pipeline_version_content = ?,
				pipeline_version_ocr = ?, updated_at = ? WHERE id = ? RETURNING content`,
				in.ID, postingest.PipelineVersionContent, postingest.PipelineVersionOCR, time.Now().Unix(), id).Scan(&content); err != nil {
				return err
			}
			if err := jobs.Enqueue(ctx, tx, postingest.Kind, id, selectedSystemID(ctx),
				fmt.Sprintf(`{"accepted_ocr_sha256":"%x"}`, sha256.Sum256(content))); err != nil {
				return err
			}
		}
		// The invalidation trigger only runs when the text actually changes.
		if _, err := tx.ExecContext(ctx, `DELETE FROM ocr_reviews WHERE id = ?`, in.ID); err != nil {
			return err
		}
		record, err = audit.RecordInTx(ctx, tx, audit.Event{
			SystemID: selectedSystemID(ctx), Actor: p, Action: "document.ocr_review",
			ObjectKind: "document", ObjectID: id,
			After: map[string]any{"review_id": in.ID, "accepted": *in.Accept},
		})
		return err
	})
	switch {
	case errors.Is(err, errSessionRevoked):
		s.writeError(w, http.StatusUnauthorized, "session_required", "session is no longer active")
	case errors.Is(err, errNotFound):
		s.writeError(w, http.StatusNotFound, "not_found", "document not found")
	case errors.Is(err, errOCRReviewProcessing):
		s.writeError(w, http.StatusConflict, "document_processing", "wait until document processing finishes before accepting")
	case errors.Is(err, errStaleOCRReview):
		s.writeError(w, http.StatusConflict, "stale_review", "refresh the document before reviewing")
	case err != nil:
		s.serverErr(w, "ocr_review.decide", err)
	default:
		record.Emit(ctx, s.Log)
		w.WriteHeader(http.StatusNoContent)
	}
}

var errStaleOCRReview = errors.New("stale OCR review")
var errOCRReviewProcessing = errors.New("document processing")
