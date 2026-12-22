// SPDX-License-Identifier: AGPL-3.0-or-later

// Saved views: named query + display config. Each user owns their own set and
// may expose individual views to other users. Client hits POST /api/saved_views/
// with {name, filter_json, display, position} and later reads them via
// GET /api/saved_views/. UNIQUE(owner_id, name) prevents duplicates.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/searchquery"
)

// SavedViewRow is the JSON projection of one saved_views row.
type SavedViewRow struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	FilterJSON string `json:"filter_json"`
	Display    string `json:"display"`
	Position   int    `json:"position"`
	Shared     bool   `json:"shared,omitempty"`
	OwnerID    int64  `json:"owner_id,omitempty"` // populated only on shared rows the caller doesn't own
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

// SavedViewUpsert is what POST / PATCH accept.
type SavedViewUpsert struct {
	Name       *string `json:"name,omitempty"`
	FilterJSON *string `json:"filter_json,omitempty"`
	Display    *string `json:"display,omitempty"`
	Position   *int    `json:"position,omitempty"`
	Shared     *bool   `json:"shared,omitempty"`
}

const (
	maxSavedViewsPerUser     = 50
	maxSavedViewNameBytes    = 120
	maxSavedViewDisplayBytes = 32
)

// ListSavedViews — GET /api/saved_views/.
//
// By default returns the caller's own views. Passing ?include=shared
// also returns every other user's `shared = 1` view. Rows the caller
// doesn't own carry the owner_id field so the client can render
// "shared by user #N" and skip the edit affordance.
func (s *Server) ListSavedViews(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	includeShared := r.URL.Query().Get("include") == "shared" || isDemoCorpusKind(p.Kind)
	where := "system_id = ? AND owner_id = ?"
	if includeShared {
		where = "system_id = ? AND (owner_id = ? OR shared = 1)"
	}

	var total int
	if err := s.DB.Read.QueryRowContext(r.Context(),
		"SELECT COUNT(*) FROM saved_views WHERE "+where, systemID, p.UserID).Scan(&total); err != nil {
		s.serverErr(w, "saved_views.count", err)
		return
	}
	pp := ParsePageParams(r, 100, 500)
	rows, err := s.DB.Read.QueryContext(r.Context(), `
		SELECT id, owner_id, name, filter_json, display, position, shared,
		       created_at, updated_at
		FROM saved_views
		WHERE `+where+`
		ORDER BY (owner_id = ?) DESC, position ASC, name ASC, id ASC
		LIMIT ? OFFSET ?
	`, systemID, p.UserID, p.UserID, pp.PageSize, pp.Offset())
	if err != nil {
		s.serverErr(w, "saved_views.list", err)
		return
	}
	defer rows.Close()
	out := make([]SavedViewRow, 0, min(total, pp.PageSize))
	for rows.Next() {
		var (
			v       SavedViewRow
			ownerID int64
			shared  int
		)
		if err := rows.Scan(&v.ID, &ownerID, &v.Name, &v.FilterJSON, &v.Display,
			&v.Position, &shared, &v.CreatedAt, &v.UpdatedAt); err != nil {
			s.serverErr(w, "saved_views.scan", err)
			return
		}
		v.Shared = shared == 1
		if ownerID != p.UserID {
			v.OwnerID = ownerID // shared row from another user — expose so the client can label + gate edits
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "saved_views.iterate", err)
		return
	}
	s.writeJSON(w, http.StatusOK, BuildEnvelope(r, total, pp, out))
}

var errSavedViewLimit = errors.New("a user can hold at most 50 saved views")

// CreateSavedView — POST /api/saved_views/.
func (s *Server) CreateSavedView(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	var in SavedViewUpsert
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if in.Shared != nil && *in.Shared {
		if allowed, _ := s.requireCapability(w, r, authz.CapShareViews); allowed == nil {
			return
		}
	}
	if in.Name == nil || strings.TrimSpace(*in.Name) == "" {
		s.writeError(w, http.StatusBadRequest, "missing_name", "name is required")
		return
	}
	name := strings.TrimSpace(*in.Name)
	if len(name) > maxSavedViewNameBytes {
		s.writeError(w, http.StatusBadRequest, "bad_name", "name must be at most 120 bytes")
		return
	}
	filterJSON := "{}"
	if in.FilterJSON != nil && strings.TrimSpace(*in.FilterJSON) != "" {
		normalized, err := s.normalizeSavedViewFilterJSON(r.Context(), *in.FilterJSON)
		if err != nil {
			s.writeSavedViewFilterError(w, "saved_views.create", err)
			return
		}
		filterJSON = normalized
	}

	display := "table"
	if in.Display != nil {
		display = strings.TrimSpace(*in.Display)
		if display == "" || len(display) > maxSavedViewDisplayBytes {
			s.writeError(w, http.StatusBadRequest, "bad_display", "display must be 1 to 32 bytes")
			return
		}
	}
	position := 0
	if in.Position != nil {
		position = *in.Position
	}
	shared := 0
	if in.Shared != nil && *in.Shared {
		shared = 1
	}
	now := time.Now().Unix()
	var id int64
	err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		if shared == 1 && current.Role != "admin" {
			caps, err := s.userCapabilitiesInTx(r.Context(), tx, current.UserID)
			if err != nil {
				return err
			}
			if !caps.Has(authz.CapShareViews) {
				return errSystemUnavailable
			}
		}
		// Concurrent creates must not both claim the last slot.
		var count int
		if err := tx.QueryRowContext(r.Context(),
			"SELECT COUNT(*) FROM saved_views WHERE system_id = ? AND owner_id = ?", systemID, p.UserID).Scan(&count); err != nil {
			return err
		}
		if count >= maxSavedViewsPerUser {
			return errSavedViewLimit
		}
		res, err := tx.ExecContext(r.Context(), `
			INSERT INTO saved_views(system_id, owner_id, name, filter_json, display, position, shared, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, systemID, p.UserID, name, filterJSON, display, position, shared, now, now)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		if errors.Is(err, errSavedViewLimit) {
			s.writeError(w, http.StatusConflict, "limit_reached", errSavedViewLimit.Error())
			return
		}
		if isUniqueViolation(err) {
			s.writeError(w, http.StatusConflict, "conflict",
				"a saved view with that name already exists")
			return
		}
		s.serverErr(w, "saved_views.create", err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// UpdateSavedView — PATCH /api/saved_views/{id}. Owner-scoped.
func (s *Server) UpdateSavedView(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_id", "id must be integer")
		return
	}
	systemID, ok := s.requireNamespaceObject(w, r, p, "saved_views", id)
	if !ok {
		return
	}
	var in SavedViewUpsert
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if in.Shared != nil && *in.Shared {
		if allowed, _ := s.requireCapability(w, r, authz.CapShareViews); allowed == nil {
			return
		}
	}
	sets := []string{}
	args := []any{}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || len(name) > maxSavedViewNameBytes {
			s.writeError(w, http.StatusBadRequest, "bad_name", "name must be 1 to 120 bytes")
			return
		}
		sets = append(sets, "name = ?")
		args = append(args, name)
	}
	if in.FilterJSON != nil {
		normalized, err := s.normalizeSavedViewFilterJSON(r.Context(), *in.FilterJSON)
		if err != nil {
			s.writeSavedViewFilterError(w, "saved_views.update", err)
			return
		}
		sets = append(sets, "filter_json = ?")
		args = append(args, normalized)
	}
	if in.Display != nil {
		display := strings.TrimSpace(*in.Display)
		if display == "" || len(display) > maxSavedViewDisplayBytes {
			s.writeError(w, http.StatusBadRequest, "bad_display", "display must be 1 to 32 bytes")
			return
		}
		sets = append(sets, "display = ?")
		args = append(args, display)
	}
	if in.Position != nil {
		sets = append(sets, "position = ?")
		args = append(args, *in.Position)
	}
	if in.Shared != nil {
		sets = append(sets, "shared = ?")
		v := 0
		if *in.Shared {
			v = 1
		}
		args = append(args, v)
	}
	if len(sets) == 0 {
		s.writeError(w, http.StatusBadRequest, "no_fields", "no updateable fields in body")
		return
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, time.Now().Unix())
	args = append(args, id, p.UserID)

	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		if in.Shared != nil && *in.Shared && current.Role != "admin" {
			caps, err := s.userCapabilitiesInTx(r.Context(), tx, current.UserID)
			if err != nil {
				return err
			}
			if !caps.Has(authz.CapShareViews) {
				return errSystemUnavailable
			}
		}
		res, err := tx.ExecContext(r.Context(),
			"UPDATE saved_views SET "+strings.Join(sets, ", ")+
				" WHERE id = ? AND owner_id = ?", args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errNotFound) {
			s.writeError(w, http.StatusNotFound, "not_found", "no such saved view")
			return
		}
		if isUniqueViolation(err) {
			s.writeError(w, http.StatusConflict, "conflict",
				"a saved view with that name already exists")
			return
		}
		s.serverErr(w, "saved_views.update", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

// DeleteSavedView — DELETE /api/saved_views/{id}. Owner-scoped.
func (s *Server) DeleteSavedView(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_id", "id must be integer")
		return
	}
	systemID, ok := s.requireNamespaceObject(w, r, p, "saved_views", id)
	if !ok {
		return
	}
	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if _, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID); err != nil {
			return err
		}
		res, err := tx.ExecContext(r.Context(),
			`DELETE FROM saved_views WHERE id = ? AND owner_id = ?`, id, p.UserID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errNotFound) {
			s.writeError(w, http.StatusNotFound, "not_found", "no such saved view")
			return
		}
		s.serverErr(w, "saved_views.delete", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

const savedViewFilterMaxBytes = 2048

var savedViewAllowedKeys = map[string]bool{
	"q":                      true,
	"tags__id__in":           true,
	"correspondents__id__in": true,
	"jd_category_id":         true,
	"sensitivity":            true,
	"ordering":               true,
	"document_ids":           true,
	"version":                true,
	"coverage":               true,
}

// NormalizeSavedViewFilterJSON validates the transitional flat shape and
// canonicalizes q when present. Existing flat filters remain readable.
func NormalizeSavedViewFilterJSON(raw string) (string, error) {
	if len(raw) > savedViewFilterMaxBytes {
		return "", &savedViewFilterError{message: "filter_json exceeds 2KB"}
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var filter map[string]any
	if err := dec.Decode(&filter); err != nil || filter == nil {
		return "", &savedViewFilterError{message: "filter_json must be a JSON object"}
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return "", &savedViewFilterError{message: "filter_json must contain one JSON object"}
	}
	for key, value := range filter {
		if !savedViewAllowedKeys[key] {
			return "", &savedViewFilterError{message: "unknown filter key: " + key}
		}
		if key == "coverage" {
			// Display bounds, not document filters: keep undated matches available.
			window, _ := value.(map[string]any)
			from, _ := window["from"].(string)
			to, _ := window["to"].(string)
			basis, _ := window["basis"].(string)
			_, startErr := time.Parse("2006-01", from)
			_, endErr := time.Parse("2006-01", to)
			for field, raw := range window {
				switch field {
				case "from", "to", "basis":
				case "start_month":
					number, _ := raw.(json.Number)
					month, err := number.Int64()
					if err != nil || month < 1 || month > 12 {
						return "", &savedViewFilterError{message: "coverage start_month must be an integer from 1 to 12"}
					}
				default:
					return "", &savedViewFilterError{message: "unknown coverage field: " + field}
				}
			}
			if startErr != nil || endErr != nil || from < "1000-01" || from > to || !validCoverageBasis(basis) {
				return "", &savedViewFilterError{message: "coverage requires ordered YYYY-MM months from and to, and a date basis"}
			}
			continue
		}
		switch typed := value.(type) {
		case string, json.Number, bool, nil:
		case []any:
			for _, item := range typed {
				switch item.(type) {
				case string, json.Number, bool, nil:
				default:
					return "", &savedViewFilterError{message: "filter key " + key + " has a non-scalar array element"}
				}
			}
		default:
			return "", &savedViewFilterError{message: "filter key " + key + " is not a scalar or array of scalars"}
		}
	}
	if value, exists := filter["document_ids"]; exists {
		items, ok := value.([]any)
		if !ok {
			return "", &savedViewFilterError{message: "filter key document_ids must be an array"}
		}
		if len(items) == 0 || len(items) > maxDocumentScopeIDs {
			return "", &savedViewFilterError{message: "filter key document_ids must contain 1 to 100 ids"}
		}
		ids := make([]int64, 0, len(items))
		seen := make(map[int64]bool, len(items))
		for _, item := range items {
			number, ok := item.(json.Number)
			if !ok {
				return "", &savedViewFilterError{message: "filter key document_ids must contain integers"}
			}
			id, err := strconv.ParseInt(number.String(), 10, 64)
			if err != nil || id <= 0 {
				return "", &savedViewFilterError{message: "filter key document_ids must contain positive integers"}
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		filter["document_ids"] = ids
	}
	for _, key := range []string{"tags__id__in", "correspondents__id__in"} {
		value, exists := filter[key]
		if !exists {
			continue
		}
		ids, err := scopeIDs(value)
		if err != nil {
			return "", &savedViewFilterError{message: "filter key " + key + " must contain positive integers"}
		}
		if len(ids) > maxDocumentScopeIDs {
			return "", &savedViewFilterError{message: "filter key " + key + " must contain at most 100 unique positive integers"}
		}
		filter[key] = ids
	}
	if value, exists := filter["q"]; exists {
		query, ok := value.(string)
		if !ok {
			return "", &savedViewFilterError{message: "filter key q must be a string"}
		}
		parsed, err := searchquery.Parse(query)
		if err != nil {
			return "", &savedViewFilterError{message: "filter key q: " + err.Error()}
		}
		filter["q"] = searchquery.Normalize(parsed)
	}
	if value, exists := filter["version"]; exists {
		raw, ok := value.(string)
		if !ok {
			return "", &savedViewFilterError{message: "filter key version must be latest, all, or older"}
		}
		mode, err := parseVersionMode(raw)
		if err != nil {
			return "", &savedViewFilterError{message: "filter key version must be latest, all, or older"}
		}
		filter["version"] = string(mode)
	}
	normalized, err := json.Marshal(filter)
	if err != nil {
		return "", &savedViewFilterError{message: "filter_json could not be normalized"}
	}
	return string(normalized), nil
}

func (s *Server) normalizeSavedViewFilterJSON(ctx context.Context, raw string) (string, error) {
	normalized, err := NormalizeSavedViewFilterJSON(raw)
	if err != nil {
		return "", err
	}
	scope, err := documentScopeFromSavedViewJSON(normalized)
	if err != nil {
		return "", err
	}
	plan, err := s.compileQuery(ctx, scope.Query)
	if err != nil {
		var queryErr *searchquery.Error
		if errors.As(err, &queryErr) {
			return "", &savedViewFilterError{message: "filter key q: " + queryErr.Error()}
		}
		return "", err
	}
	if _, err := resolveDocumentVersionMode(scope, plan, len(scope.DocumentIDs) > 0 || plan.SelectsTrash); err != nil {
		return "", &savedViewFilterError{message: err.Error()}
	}
	return normalized, nil
}

func (s *Server) writeSavedViewFilterError(w http.ResponseWriter, operation string, err error) {
	var filterErr *savedViewFilterError
	if errors.As(err, &filterErr) {
		s.writeError(w, http.StatusBadRequest, "invalid_filter", filterErr.Error())
		return
	}
	s.serverErr(w, operation+".validate_filter", err)
}

type savedViewFilterError struct{ message string }

func (e *savedViewFilterError) Error() string { return e.message }
