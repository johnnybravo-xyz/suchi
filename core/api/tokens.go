// SPDX-License-Identifier: AGPL-3.0-or-later

// /api/tokens/ — session-only, self-service API-token management. Browser
// cookie and OIDC sessions can mint, list, and revoke tokens; API-token
// credentials are rejected at the route boundary.
//
// Sibling to /api/token/ (singular), which is the direct
// credential-exchange endpoint (email+password → token). /api/tokens/
// is the "I'm already logged in, mint one for another device" surface.
//
// Response for POST returns the token plaintext exactly once. It is
// never persisted; only sha256(token) hits `api_tokens.token_hash`.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/logx"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

// APITokenView is the projection returned by GET /api/tokens/.
// Never carries the plaintext token or the hash; those are secret.
type APITokenView struct {
	ID         int64  `json:"id"`
	UserID     int64  `json:"user_id"`
	SystemCode string `json:"system_code,omitempty"`
	Source     string `json:"source,omitempty"`
	Name       string `json:"name"`
	Scopes     string `json:"scopes"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at,omitempty"`
}

// CreateTokenRequest is what POST /api/tokens/ accepts. Both fields
// optional; missing name defaults to "device", missing scopes defaults
// to "documents:read,documents:write".
type CreateTokenRequest struct {
	Name   string `json:"name,omitempty"`
	Scopes string `json:"scopes,omitempty"`
}

// CreateToken — POST /api/tokens/.
//
// Authentication: browser cookie or OIDC session. API-token credentials are
// rejected at the route boundary; anonymous callers get 401.
//
// Only administrators can delegate automation drafting.
func (s *Server) CreateToken(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil || p.UserID == 0 {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	if p.Kind != "user" {
		s.writeError(w, http.StatusForbidden, "forbidden", "session required")
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	if s.TokenIssuer == nil {
		s.writeError(w, http.StatusNotImplemented, "no_issuer",
			"token issuance not wired at boot")
		return
	}
	var body CreateTokenRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &body); err != nil {
			s.writeError(w, http.StatusBadRequest, "bad_body", "invalid JSON")
			return
		}
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "device"
	}
	if len(name) > 64 {
		s.writeError(w, http.StatusBadRequest, "bad_name", "name must be <= 64 chars")
		return
	}
	rawScopes := strings.TrimSpace(body.Scopes)
	if rawScopes == "" {
		rawScopes = auth.ScopeDocumentsRead + "," + auth.ScopeDocumentsWrite
	}
	seen := map[string]bool{}
	scopeList := make([]string, 0, 5)
	for _, rawScope := range strings.Split(rawScopes, ",") {
		scope := strings.TrimSpace(rawScope)
		if !auth.IsKnownScope(scope) {
			s.writeError(w, http.StatusBadRequest, "bad_scope", "unknown API token scope")
			return
		}
		if !seen[scope] {
			seen[scope] = true
			scopeList = append(scopeList, scope)
		}
	}
	scopes := strings.Join(scopeList, ",")

	var token string
	var tokenID int64
	err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if err := requireLiveSession(r.Context(), tx, p); err != nil {
			return err
		}
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		if seen[auth.ScopeAutomationsDraft] && current.Role != "admin" {
			return errForbidden
		}
		token, tokenID, err = s.TokenIssuer(r.Context(), tx, p.UserID, systemID, name, scopes, "")
		return err
	})
	if errors.Is(err, errSessionRevoked) {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	if errors.Is(err, errForbidden) {
		s.writeError(w, http.StatusForbidden, "forbidden", "admin role required")
		return
	}
	if err != nil {
		s.serverErr(w, "tokens.mint", err)
		return
	}
	audit.Log(r.Context(), s.DB, s.Log, audit.Event{
		SystemID: systemID,
		Actor:    p, Action: "api_token.create",
		ObjectKind: "api_token", ObjectID: tokenID,
		After:     map[string]any{"name": name, "scopes": scopes},
		RequestID: logx.RequestID(r.Context()),
	})
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusCreated, map[string]any{
		"id":     tokenID,
		"token":  token,
		"name":   name,
		"scopes": scopes,
	})
}

var errSessionRevoked = errors.New("api: session revoked")

// requireLiveSession confirms, inside the caller's writer transaction, that the
// session which authenticated p still exists. Middleware authenticates before
// the writer is held, so a session deleted meanwhile (logout, password change,
// two-factor enablement) must not mint a durable credential. Principals without
// a stored session digest (API tokens, external identities) pass unchanged.
func requireLiveSession(ctx context.Context, tx *sql.Tx, p *pluginapi.Principal) error {
	if p.SessionID == "" {
		return nil
	}
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ? AND user_id = ? AND expires_at > ?`,
		p.SessionID, p.UserID, time.Now().Unix()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return errSessionRevoked
	}
	return err
}

// ListTokens — GET /api/tokens/. Returns the caller's own tokens.
// Admin sees everyone's — useful when a support ticket says "which
// token did user X use last week?".
func (s *Server) ListTokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p := auth.FromContext(r.Context())
	if p == nil || p.UserID == 0 {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	if p.Kind != "user" {
		s.writeError(w, http.StatusForbidden, "forbidden", "session required")
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	q := `SELECT t.id, t.user_id, t.source, t.name, COALESCE(t.scopes, ''), t.created_at,
	             COALESCE(t.last_used_at, 0), s.code
	      FROM api_tokens t JOIN jd_systems s ON s.id = t.system_id WHERE t.revoked_at IS NULL AND t.system_id = ?`
	args := []any{systemID}
	if p.Role != "admin" {
		q += ` AND t.user_id = ?`
		args = append(args, p.UserID)
	}
	q += ` ORDER BY t.created_at DESC, t.id DESC`
	rows, err := s.DB.Read.QueryContext(r.Context(), q, args...)
	if err != nil {
		s.serverErr(w, "tokens.list", err)
		return
	}
	defer rows.Close()
	out := []APITokenView{}
	for rows.Next() {
		var t APITokenView
		if err := rows.Scan(&t.ID, &t.UserID, &t.Source, &t.Name, &t.Scopes, &t.CreatedAt, &t.LastUsedAt, &t.SystemCode); err != nil {
			s.serverErr(w, "tokens.scan", err)
			return
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "tokens.iterate", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

// DeleteToken — DELETE /api/tokens/{id}. Revokes a token. Members
// can only revoke their own; admins can revoke anyone's.
func (s *Server) DeleteToken(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil || p.UserID == 0 {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	if p.Kind != "user" {
		s.writeError(w, http.StatusForbidden, "forbidden", "session required")
		return
	}
	id, ok := parsePathID(r, "id")
	if !ok {
		s.writeError(w, http.StatusBadRequest, "bad_id", "id must be positive")
		return
	}
	systemID, ok := s.requireNamespaceObject(w, r, p, "api_tokens", id)
	if !ok {
		return
	}
	var n int64
	if err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		q := `DELETE FROM api_tokens WHERE id = ? AND system_id = ?`
		args := []any{id, systemID}
		if current.Role != "admin" {
			q += ` AND user_id = ?`
			args = append(args, current.UserID)
		}
		res, err := tx.ExecContext(r.Context(), q, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	}); err != nil {
		s.serverErr(w, "tokens.delete", err)
		return
	}
	if n == 0 {
		// Either the id doesn't exist or it belongs to someone else.
		// Same status either way to avoid leaking existence.
		s.writeError(w, http.StatusNotFound, "not_found", "token not found")
		return
	}
	audit.Log(r.Context(), s.DB, s.Log, audit.Event{
		SystemID: systemID,
		Actor:    p, Action: "api_token.revoke",
		ObjectKind: "api_token", ObjectID: id,
		RequestID: logx.RequestID(r.Context()),
	})
	w.WriteHeader(http.StatusNoContent)
}
