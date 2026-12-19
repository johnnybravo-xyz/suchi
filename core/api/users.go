// SPDX-License-Identifier: AGPL-3.0-or-later

// User profile and account identity endpoints.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"

	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/emailaccounts"
	"github.com/johnnybravo-xyz/suchi/core/i18n"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/logx"
)

var errLastActiveAdmin = errors.New("at least one active administrator is required")

const (
	EmailChangeModePassword = "password"
	EmailChangeModeOIDC     = "oidc"
	EmailChangeModeDisabled = "disabled"
)

func (s *Server) emailChangeMode(p *pluginapi.Principal) string {
	if s.EmailChangeModeFor == nil {
		return EmailChangeModeDisabled
	}
	switch mode := s.EmailChangeModeFor(p); mode {
	case EmailChangeModePassword, EmailChangeModeOIDC, EmailChangeModeDisabled:
		return mode
	default:
		return EmailChangeModeDisabled
	}
}

func requireActiveAdminInTx(ctx context.Context, tx *sql.Tx, userID int64) error {
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND disabled=0 AND role='admin')`, userID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return errSystemUnavailable
	}
	return nil
}

// UserSelf is returned by GET /api/whoami and PATCH /api/users/me.
type UserSelf struct {
	Kind                 string   `json:"kind"`
	UserID               int64    `json:"user_id"`
	Email                string   `json:"email"`
	DisplayName          string   `json:"display_name,omitempty"`
	Locale               string   `json:"locale,omitempty"`
	InstanceHost         string   `json:"instance_host,omitempty"`
	BuildVersion         string   `json:"build_version,omitempty"`
	BuildRevision        string   `json:"build_revision,omitempty"`
	PublicShareAvailable bool     `json:"public_share_available"`
	Role                 string   `json:"role"`
	AuthNBy              string   `json:"authn_by,omitempty"`
	EmailChangeMode      string   `json:"email_change_mode"`
	AvatarURL            string   `json:"avatar_url,omitempty"`
	SystemID             *int64   `json:"system_id,omitempty"`
	SystemName           *string  `json:"system_name,omitempty"`
	SystemCode           *string  `json:"system_code,omitempty"`
	FilingTreeName       string   `json:"filing_tree_name,omitempty"`
	Capabilities         []string `json:"capabilities"`
	Scopes               []string `json:"scopes"`
}

// Whoami serves GET /api/whoami. Reads the current user row so
// display_name + avatar_url reflect any recent PATCH.
func (s *Server) Whoami(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}
	self, err := s.loadSelf(r.Context(), p)
	if err != nil {
		s.serverErr(w, "whoami.load", err)
		return
	}
	self.InstanceHost = shareHost(s.PublicURL)
	self.PublicShareAvailable = strings.TrimSpace(s.SharePublicURL) != ""
	self.BuildVersion, self.BuildRevision = s.BuildVersion, s.BuildRevision
	s.writeJSON(w, http.StatusOK, self)
}

// PatchSelf serves PATCH /api/users/me. Display name and locale are sparse,
// independently updateable profile fields. An empty locale restores browser
// negotiation.
func (s *Server) PatchSelf(w http.ResponseWriter, r *http.Request) {
	p := auth.FromContext(r.Context())
	if p == nil {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "auth required")
		return
	}

	var body struct {
		DisplayName *string `json:"display_name,omitempty"`
		Locale      *string `json:"locale,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if body.DisplayName == nil && body.Locale == nil {
		s.writeError(w, http.StatusBadRequest, "no_fields", "body has no updateable fields")
		return
	}

	var name string
	if body.DisplayName != nil {
		name = strings.TrimSpace(*body.DisplayName)
		if name == "" {
			s.writeError(w, http.StatusBadRequest, "empty_display_name", "display_name cannot be empty")
			return
		}
		if len(name) > 120 {
			s.writeError(w, http.StatusBadRequest, "display_name_too_long", "display_name must be 120 characters or fewer")
			return
		}
	}

	var locale string
	if body.Locale != nil {
		requested := strings.TrimSpace(*body.Locale)
		if requested != "" && requested != "auto" {
			if s.Catalogs == nil || !s.Catalogs.Supports(requested) {
				s.writeError(w, http.StatusBadRequest, "unsupported_locale", "locale is not available")
				return
			}
			locale = s.Catalogs.Resolve(requested).Locale
		}
	}

	var oldName, oldLocale string
	if err := s.DB.Read.QueryRowContext(r.Context(),
		"SELECT display_name, locale FROM users WHERE id = ?", p.UserID).Scan(&oldName, &oldLocale); err != nil {
		s.serverErr(w, "patchself.snapshot", err)
		return
	}

	err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		switch {
		case body.DisplayName != nil && body.Locale != nil:
			_, err := tx.ExecContext(r.Context(),
				"UPDATE users SET display_name = ?, locale = ?, updated_at = ? WHERE id = ?",
				name, locale, time.Now().Unix(), p.UserID)
			return err
		case body.DisplayName != nil:
			_, err := tx.ExecContext(r.Context(),
				"UPDATE users SET display_name = ?, updated_at = ? WHERE id = ?",
				name, time.Now().Unix(), p.UserID)
			return err
		default:
			_, err := tx.ExecContext(r.Context(),
				"UPDATE users SET locale = ?, updated_at = ? WHERE id = ?",
				locale, time.Now().Unix(), p.UserID)
			return err
		}
	})
	if err != nil {
		s.serverErr(w, "patchself.write", err)
		return
	}

	if body.DisplayName != nil {
		audit.Log(r.Context(), s.DB, s.Log, audit.Event{
			Actor: p, Action: "user.display_name_changed",
			ObjectKind: "user", ObjectID: p.UserID,
			Before: map[string]any{"display_name": oldName},
			After:  map[string]any{"display_name": name},
		})
	}
	if body.Locale != nil {
		audit.Log(r.Context(), s.DB, s.Log, audit.Event{
			Actor: p, Action: "user.locale_changed",
			ObjectKind: "user", ObjectID: p.UserID,
			Before: map[string]any{"locale": oldLocale},
			After:  map[string]any{"locale": locale},
		})
		cookie := &http.Cookie{
			Name: i18n.CookieName, Value: locale, Path: "/", SameSite: http.SameSiteLaxMode,
			Secure: r.TLS != nil, MaxAge: 31536000,
		}
		if locale == "" {
			cookie.MaxAge = -1
		}
		http.SetCookie(w, cookie)
	}

	self, err := s.loadSelf(r.Context(), p)
	if err != nil {
		s.serverErr(w, "patchself.reload", err)
		return
	}
	s.writeJSON(w, http.StatusOK, self)
}

// AdminUser is a compact projection of a users row for admin
// listings (mailbox owner pickers, admin panel roster). No
// password_hash, no avatar_sha, no session bookkeeping — those stay
// off the wire. Capabilities is always present (empty array when
// unset) so the SPA can trust the shape.
type AdminUser struct {
	ID               int64    `json:"id"`
	Email            string   `json:"email"`
	DisplayName      string   `json:"display_name,omitempty"`
	Role             string   `json:"role"`
	Disabled         bool     `json:"disabled"`
	TwoFactorEnabled bool     `json:"two_factor_enabled"`
	Capabilities     []string `json:"capabilities"`
}

// ListUsers serves GET /api/admin/users. Admin-only. Returns every row
// ordered by id in {results:[]}, or just the total with ?counts=1.
func (s *Server) ListUsers(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if r.URL.Query().Get("counts") == "1" {
		var count int
		if err := s.DB.Read.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
			s.serverErr(w, "users.count", err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]int{"count": count})
		return
	}
	rows, err := s.DB.Read.QueryContext(r.Context(),
		`SELECT id, email, COALESCE(display_name, ''), role, COALESCE(disabled, 0),
		        EXISTS(SELECT 1 FROM local_auth_totp t WHERE t.user_id = users.id),
		        COALESCE(capabilities, '[]')
		 FROM users ORDER BY id`)
	if err != nil {
		s.serverErr(w, "users.list", err)
		return
	}
	defer rows.Close()
	out := make([]AdminUser, 0, 8)
	for rows.Next() {
		var u AdminUser
		var disabled, twoFactorEnabled int
		var capsRaw string
		if err := rows.Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &disabled, &twoFactorEnabled, &capsRaw); err != nil {
			s.serverErr(w, "users.list.scan", err)
			return
		}
		u.Disabled = disabled == 1
		u.TwoFactorEnabled = twoFactorEnabled == 1
		set, err := authz.ParseJSON([]byte(capsRaw))
		if err != nil {
			s.serverErr(w, "users.list.caps", err)
			return
		}
		u.Capabilities = set.SliceStrings()
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "users.list.rows", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

// PatchUser serves PATCH /api/admin/users/{id}. Sparse update over
// display_name, role, disabled, capabilities. On capabilities diff,
// the corresponding revoke hooks run for each removed slug, and one
// audit event is emitted per granted / revoked slug.
func (s *Server) PatchUser(w http.ResponseWriter, r *http.Request) {
	p := s.requireAdmin(w, r)
	if p == nil {
		return
	}
	uid, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || uid <= 0 {
		s.writeError(w, http.StatusBadRequest, "bad_id", "id must be a positive integer")
		return
	}
	var body struct {
		DisplayName  *string   `json:"display_name,omitempty"`
		Role         *string   `json:"role,omitempty"`
		Disabled     *bool     `json:"disabled,omitempty"`
		Capabilities *[]string `json:"capabilities,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if uid == p.UserID && body.Disabled != nil && *body.Disabled {
		s.writeError(w, http.StatusForbidden, "cannot_disable_self", "you cannot disable your own account")
		return
	}

	// Build the update in a sparse fashion so untouched columns stay
	// alone. Every branch appends to sets/args in the same order.
	sets := []string{"updated_at = ?"}
	args := []any{time.Now().Unix()}

	if body.DisplayName != nil {
		name := strings.TrimSpace(*body.DisplayName)
		if name == "" {
			s.writeError(w, http.StatusBadRequest, "empty_display_name",
				"display_name cannot be empty")
			return
		}
		if len(name) > 120 {
			s.writeError(w, http.StatusBadRequest, "display_name_too_long",
				"display_name must be 120 characters or fewer")
			return
		}
		sets = append(sets, "display_name = ?")
		args = append(args, name)
	}
	var requestedRole string
	if body.Role != nil {
		requestedRole = strings.TrimSpace(*body.Role)
		if requestedRole != "admin" && requestedRole != "member" {
			s.writeError(w, http.StatusBadRequest, "bad_role",
				`role must be "admin" or "member"`)
			return
		}
		sets = append(sets, "role = ?")
		args = append(args, requestedRole)
	}
	if body.Disabled != nil {
		v := 0
		if *body.Disabled {
			v = 1
		}
		sets = append(sets, "disabled = ?")
		args = append(args, v)
	}

	var (
		requestedCaps  authz.Set
		added, removed authz.Set
		revokedCounts  map[authz.Capability]int64
		auditRecords   []audit.Record
		oauthLocked    bool
	)
	capsWereTouched := body.Capabilities != nil || body.Role != nil
	if body.Capabilities != nil {
		requestedCaps, err = authz.ParseWire(*body.Capabilities)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "bad_capability", err.Error())
			return
		}
	}

	defer func() {
		if oauthLocked {
			s.oauthFlows.mu.Unlock()
		}
	}()
	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if err := requireActiveAdminInTx(r.Context(), tx, p.UserID); err != nil {
			return err
		}
		var priorRole, priorCapsRaw string
		var priorDisabled bool
		if err := tx.QueryRowContext(r.Context(),
			`SELECT role, disabled, COALESCE(capabilities, '[]') FROM users WHERE id=?`, uid,
		).Scan(&priorRole, &priorDisabled, &priorCapsRaw); err != nil {
			return err
		}
		priorSet, err := authz.ParseJSON([]byte(priorCapsRaw))
		if err != nil {
			return err
		}
		nextRole := priorRole
		if body.Role != nil {
			nextRole = requestedRole
		}
		nextSet := priorSet
		if body.Capabilities != nil {
			nextSet = requestedCaps
		}
		// Keep opt-ins across role changes without reviving legacy hidden grants.
		if nextRole == "admin" || (priorRole == "admin" && body.Capabilities == nil) {
			nextSet = nextSet.AdminGrants()
		}
		updateSets, updateArgs := sets, args
		if capsWereTouched || priorRole == "admin" {
			encoded, err := json.Marshal(nextSet.SliceStrings())
			if err != nil {
				return err
			}
			updateSets = append(updateSets, "capabilities = ?")
			updateArgs = append(updateArgs, string(encoded))
		}
		if capsWereTouched {
			if priorRole != "admin" && nextRole != "admin" {
				added, removed = nextSet.Diff(priorSet)
			} else {
				// Diff effective access, not storage: promotion must not revoke resources.
				added, removed = authz.NewSet(), authz.NewSet()
				for cap := range authz.KnownCapabilities {
					had := priorSet.Has(cap) || (priorRole == "admin" && cap.ImplicitForAdmin())
					has := nextSet.Has(cap) || (nextRole == "admin" && cap.ImplicitForAdmin())
					if has && !had {
						added.Add(cap)
					} else if had && !has {
						removed.Add(cap)
					}
				}
			}
		}
		updateArgs = append(updateArgs, uid)
		res, err := tx.ExecContext(r.Context(),
			"UPDATE users SET "+strings.Join(updateSets, ", ")+" WHERE id = ?", updateArgs...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		if body.Role != nil || body.Disabled != nil {
			var hasActiveAdmin bool
			if err := tx.QueryRowContext(r.Context(),
				`SELECT EXISTS(SELECT 1 FROM users WHERE role='admin' AND disabled=0)`).Scan(&hasActiveAdmin); err != nil {
				return err
			}
			if !hasActiveAdmin {
				return errLastActiveAdmin
			}
		}
		// A later regrant must not overtake revocations from this transition.
		for cap := range removed {
			hook, ok := revokeHooks[cap]
			if !ok {
				continue
			}
			n, err := hook.apply(r.Context(), tx, uid)
			if err != nil {
				return err
			}
			if revokedCounts == nil {
				revokedCounts = make(map[authz.Capability]int64, len(revokeHooks))
			}
			revokedCounts[cap] = n
		}
		recordChange := func(action string, before, after any) error {
			record, err := audit.RecordInTx(r.Context(), tx, audit.Event{
				Actor: p, Action: action, ObjectKind: "user", ObjectID: uid,
				Before: before, After: after, RequestID: logx.RequestID(r.Context()),
			})
			if err != nil {
				return err
			}
			auditRecords = append(auditRecords, record)
			return nil
		}
		if priorRole != nextRole {
			if err := recordChange("user.role_changed", map[string]string{"role": priorRole}, map[string]string{"role": nextRole}); err != nil {
				return err
			}
		}
		if body.Disabled != nil && *body.Disabled != priorDisabled {
			// Also clear credentials on re-enable: accounts disabled before
			// this policy may still have live rows from their last active period.
			if err := revokeAccountCredentials(r.Context(), tx, uid, removed.Has(authz.CapShareLinks)); err != nil {
				return err
			}
			action := "user.enabled"
			if *body.Disabled {
				action = "user.disabled"
			}
			if err := recordChange(action, map[string]bool{"disabled": priorDisabled}, map[string]bool{"disabled": *body.Disabled}); err != nil {
				return err
			}
		}
		for cap := range added {
			if err := recordChange("user.capability_granted", nil, map[string]any{"capability": string(cap)}); err != nil {
				return err
			}
		}
		for cap := range removed {
			if err := recordChange("user.capability_revoked", map[string]any{"capability": string(cap)}, nil); err != nil {
				return err
			}
		}
		if body.Disabled != nil && *body.Disabled {
			// Preserve writer -> flow-store lock order through commit. A later
			// re-enable/start cannot slip between commit and invalidation.
			s.oauthFlows.mu.Lock()
			oauthLocked = true
		}
		return nil
	})
	if oauthLocked {
		if err == nil {
			s.oauthFlows.invalidateMemberLocked(uid, 0)
		}
		s.oauthFlows.mu.Unlock()
		oauthLocked = false
	}
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "user not found")
		return
	}
	if errors.Is(err, errLastActiveAdmin) {
		s.writeError(w, http.StatusConflict, "last_active_admin", errLastActiveAdmin.Error())
		return
	}
	if err != nil {
		s.serverErr(w, "users.patch.write", err)
		return
	}

	// Report only committed cascades, without holding the writer during logging.
	for cap, n := range revokedCounts {
		hook := revokeHooks[cap]
		s.Log.Info(hook.event, "owner_id", uid, hook.countField, n)
	}
	for _, record := range auditRecords {
		record.Emit(r.Context(), s.Log)
	}
	if (body.Disabled != nil || removed.Has(authz.CapMailboxes)) && s.EmailwatchReload != nil {
		if err := s.EmailwatchReload(r.Context()); err != nil {
			s.Log.Warn("users.patch.emailwatch_reload", "user_id", uid, "err", err.Error())
		}
	}

	// Reload the row so the response reflects post-write reality.
	updated, err := s.readAdminUser(r.Context(), uid)
	if err != nil {
		s.serverErr(w, "users.patch.reload", err)
		return
	}
	s.writeJSON(w, http.StatusOK, updated)
}

// readAdminUser reads one users row into the AdminUser projection.
// Called by PatchUser to return the post-write shape.
func (s *Server) readAdminUser(ctx context.Context, id int64) (AdminUser, error) {
	var (
		u                          AdminUser
		disabled, twoFactorEnabled int
		capsRaw                    string
	)
	err := s.DB.Read.QueryRowContext(ctx,
		`SELECT id, email, COALESCE(display_name, ''), role, COALESCE(disabled, 0),
		        EXISTS(SELECT 1 FROM local_auth_totp t WHERE t.user_id = users.id),
		        COALESCE(capabilities, '[]')
		 FROM users WHERE id = ?`, id,
	).Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &disabled, &twoFactorEnabled, &capsRaw)
	if err != nil {
		return AdminUser{}, err
	}
	u.Disabled = disabled == 1
	u.TwoFactorEnabled = twoFactorEnabled == 1
	set, err := authz.ParseJSON([]byte(capsRaw))
	if err != nil {
		return AdminUser{}, err
	}
	u.Capabilities = set.SliceStrings()
	return u, nil
}

// revokeHooks apply local database cascades in the user mutation's transaction.
// They must not acquire another writer or perform external side effects. Logging,
// audit fan-out, and runtime reloads happen only after the transaction commits.
//
// INVARIANT — revoke is terminal. There is no symmetric grantHooks
// map by design: when the admin later re-grants the capability, the
// previously-quarantined artefacts (disabled mailboxes, revoked share
// links) MUST NOT be resurrected. The admin re-enables what they still
// want, individually, via the resource's own PATCH surface. This
// posture is pinned by TestPatchUser_regrant_does_not_resurrect_share_links
// and TestPatchUser_regrant_does_not_reenable_mailboxes — do not add a
// grant hook that clears revoked_at / re-enables rows without first
// re-litigating that security tradeoff.
var revokeHooks = map[authz.Capability]struct {
	apply      func(context.Context, *sql.Tx, int64) (int64, error)
	event      string
	countField string
}{
	authz.CapMailboxes:  {emailaccounts.DisableAllByOwner, "emailaccounts.capability_revoked", "disabled_count"},
	authz.CapShareLinks: {revokeShareLinksFor, "share_links.capability_revoked", "revoked_count"},
	authz.CapShareViews: {revokeSharedViewsFor, "saved_views.capability_revoked", "unshared_count"},
}

func revokeAccountCredentials(ctx context.Context, tx *sql.Tx, userID int64, sharesAlreadyRevoked bool) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = unixepoch() WHERE user_id = ? AND revoked_at IS NULL`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mobile_pairings WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if !sharesAlreadyRevoked {
		_, err := revokeShareLinksFor(ctx, tx, userID)
		return err
	}
	return nil
}

// revokeShareLinksFor soft-revokes the creator's live shares across all systems.
func revokeShareLinksFor(ctx context.Context, tx *sql.Tx, userID int64) (int64, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE share_links SET revoked_at = ?
		 WHERE created_by = ? AND revoked_at IS NULL`,
		time.Now().Unix(), userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// revokeSharedViewsFor removes dashboard-wide visibility from every
// saved view owned by userID. The views remain available to their owner.
func revokeSharedViewsFor(ctx context.Context, tx *sql.Tx, userID int64) (int64, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE saved_views SET shared = 0, updated_at = ?
		 WHERE owner_id = ? AND shared = 1`,
		time.Now().Unix(), userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// loadSelf rereads canonical row-backed identity fields and composes the
// UserSelf payload. Token scopes are request credentials, not user data.
// Stateless demo-anon principals are the only identity allowed without a row.
func (s *Server) loadSelf(ctx context.Context, p *pluginapi.Principal) (UserSelf, error) {
	self := UserSelf{
		Kind:            p.Kind,
		UserID:          p.UserID,
		Email:           p.Email,
		DisplayName:     p.Display,
		Role:            p.Role,
		AuthNBy:         p.AuthNBy,
		EmailChangeMode: EmailChangeModeDisabled,
		Capabilities:    []string{},
		Scopes:          []string{},
	}
	var (
		email       string
		role        string
		displayName sql.NullString
		locale      string
		avatarSha   sql.NullString
		capsRaw     string
	)
	err := s.DB.Read.QueryRowContext(ctx, `
		SELECT email, role, display_name, locale, avatar_sha, COALESCE(capabilities, '[]')
		FROM users WHERE id = ?
	`, p.UserID).Scan(&email, &role, &displayName, &locale, &avatarSha, &capsRaw)
	if errors.Is(err, sql.ErrNoRows) {
		if p.Kind != PrincipalKindDemoAnon {
			return UserSelf{}, err
		}
		self.EmailChangeMode = s.emailChangeMode(p)
		return self, nil
	}
	if err != nil {
		return UserSelf{}, err
	}
	self.Email = email
	self.Role = role
	self.DisplayName = ""
	self.Locale = locale
	canonical := *p
	canonical.Email = email
	canonical.Role = role
	self.EmailChangeMode = s.emailChangeMode(&canonical)

	if p.Kind == "token" {
		self.Scopes = append(self.Scopes, p.Scopes...)
		system, err := systems.Get(ctx, s.DB.Read, tokenSystemID(p))
		if err != nil {
			return UserSelf{}, err
		}
		self.SystemID = &system.ID
		self.SystemName = &system.Name
		self.SystemCode = &system.Code
		// The archive name is independent of its last applied tree.
		var tree struct {
			Name string `json:"name"`
		}
		if system.AuthoringJSON != "" && json.Unmarshal([]byte(system.AuthoringJSON), &tree) == nil {
			self.FilingTreeName = strings.TrimSpace(tree.Name)
		}
	}
	if displayName.Valid {
		self.DisplayName = displayName.String
	}
	if avatarSha.Valid && avatarSha.String != "" {
		self.AvatarURL = "/api/users/" + strconv.FormatInt(p.UserID, 10) + "/avatar?v=" + avatarSha.String
	}
	if capsRaw != "" {
		set, err := authz.ParseJSON([]byte(capsRaw))
		if err == nil {
			self.Capabilities = set.SliceStrings()
		}
	}
	return self, nil
}
