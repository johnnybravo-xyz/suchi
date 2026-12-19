// SPDX-License-Identifier: AGPL-3.0-or-later

// CRUD + OAuth wiring for the email_accounts table.
//
// Entry gate is s.requireCapability(..., CapMailboxes): admins see
// everything; members see only rows they own, and only when the
// capability is granted. sealed_secret never appears in a response
// body and is never logged. Password writes accept a plaintext
// `password` field on the wire; the server seals it via
// emailaccounts.SealPassword before storing.
//
// The OAuth start/complete pair holds device-code results in an in-process
// map keyed by a short random handle. Microsoft polling runs independently
// of the request deadline; the SPA checks completion with short requests.
// Expired entries are swept lazily on the next lookup.

package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	imapclient "github.com/emersion/go-imap/client"

	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/emailaccounts"
	"github.com/johnnybravo-xyz/suchi/core/ingest/emailwatch"
	"github.com/johnnybravo-xyz/suchi/core/ingest/emailwatch/oauth"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/logx"
)

const (
	oauthFlowTTL         = 15 * time.Minute
	maxOAuthFlows        = 64
	maxOAuthFlowsPerUser = 4
)

type oauthFlowEntry struct {
	clientID  string
	ownerID   int64
	systemID  int64
	expiresAt time.Time
	completed *oauth.CompletedFlow
	err       error
	active    bool
}

// The browser handoff is distinct from at-rest credentials. Its authenticated
// payload binds the issuing user and cabinet without changing mailbox storage.
type oauthCreationHandoff struct {
	ActorID        int64                                  `json:"actor_id"`
	SystemID       int64                                  `json:"system_id"`
	Credential     emailaccounts.MicrosoftOAuthCredential `json:"credential"`
	Username       string                                 `json:"username"`
	OAuthAccountID string                                 `json:"oauth_account_id"`
}

func (s *Server) sealOAuthHandoff(actorID, systemID int64, clientID string, completed *oauth.CompletedFlow) (string, error) {
	body, err := json.Marshal(oauthCreationHandoff{ActorID: actorID, SystemID: systemID,
		Credential: emailaccounts.MicrosoftOAuthCredential{ClientID: clientID, CacheJSON: completed.CacheJSON},
		Username:   completed.PreferredUsername, OAuthAccountID: completed.HomeAccountID})
	if err != nil {
		return "", err
	}
	sealed, err := s.EmailwatchAEAD.Seal(body)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sealed), nil
}

var (
	errOAuthFlowMissing = errors.New("oauth flow missing")
	errOAuthFlowExpired = errors.New("oauth flow expired")
	errOAuthFlowPending = errors.New("oauth flow pending")
	errOAuthFlowActive  = errors.New("oauth flow completion already active")
)

type oauthFlowStore struct {
	mu      sync.Mutex
	entries map[string]oauthFlowEntry
}

func (s *oauthFlowStore) put(handle string, entry oauthFlowEntry, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]oauthFlowEntry)
	}
	for key, candidate := range s.entries {
		if !candidate.expiresAt.After(now) {
			delete(s.entries, key)
		}
	}
	if _, exists := s.entries[handle]; !exists {
		if len(s.entries) >= maxOAuthFlows {
			return false
		}
		owned := 0
		for _, candidate := range s.entries {
			if candidate.ownerID == entry.ownerID {
				owned++
			}
		}
		if owned >= maxOAuthFlowsPerUser {
			return false
		}
	}
	s.entries[handle] = entry
	return true
}

func (s *oauthFlowStore) begin(handle string, now time.Time, ownerID, systemID int64) (oauthFlowEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[handle]
	if !ok || entry.ownerID != ownerID || entry.systemID != systemID {
		return oauthFlowEntry{}, errOAuthFlowMissing
	}
	if !entry.expiresAt.After(now) {
		delete(s.entries, handle)
		return oauthFlowEntry{}, errOAuthFlowExpired
	}
	if entry.completed == nil && entry.err == nil {
		return oauthFlowEntry{}, errOAuthFlowPending
	}
	if entry.active {
		return oauthFlowEntry{}, errOAuthFlowActive
	}
	entry.active = true
	s.entries[handle] = entry
	return entry, nil
}

func (s *oauthFlowStore) finish(handle string, completed *oauth.CompletedFlow, err error) {
	s.mu.Lock()
	entry, ok := s.entries[handle]
	if ok {
		entry.completed = completed
		entry.err = err
		s.entries[handle] = entry
	}
	s.mu.Unlock()
}

func (s *oauthFlowStore) release(handle string) {
	s.mu.Lock()
	entry, ok := s.entries[handle]
	if ok {
		entry.active = false
		s.entries[handle] = entry
	}
	s.mu.Unlock()
}

func (s *oauthFlowStore) delete(handle string) {
	s.mu.Lock()
	delete(s.entries, handle)
	s.mu.Unlock()
}

// The caller holds mu, including across commit when invalidation must wait for
// successful persistence without letting a later flow overtake it.
func (s *oauthFlowStore) invalidateMemberLocked(userID, systemID int64) {
	for handle, entry := range s.entries {
		if entry.ownerID == userID && (systemID == 0 || entry.systemID == systemID) {
			delete(s.entries, handle)
		}
	}
}

// emailAccountInput is the wire shape for POST + PATCH bodies. Every
// mutable field is optional; the plaintext Password is server-sealed on
// write and never echoed back.
type emailAccountInput struct {
	Name            *string `json:"name,omitempty"`
	OwnerID         *int64  `json:"owner_id,omitempty"`
	Provider        *string `json:"provider,omitempty"`
	Host            *string `json:"host,omitempty"`
	Port            *int    `json:"port,omitempty"`
	UseTLS          *bool   `json:"use_tls,omitempty"`
	TLSCAFile       *string `json:"tls_ca_file,omitempty"`
	Folder          *string `json:"folder,omitempty"`
	ProcessedFolder *string `json:"processed_folder,omitempty"`
	PollIntervalMin *int    `json:"poll_interval_min,omitempty"`
	Username        *string `json:"username,omitempty"`
	Password        *string `json:"password,omitempty"`
	OAuthAccountID  *string `json:"oauth_account_id,omitempty"`
	// Only a server-sealed actor/system handoff is accepted, never at-rest bytes.
	SealedSecretB64 *string                     `json:"sealed_secret_b64,omitempty"`
	IntakePolicy    *emailaccounts.IntakePolicy `json:"intake_policy,omitempty"`
	// SyncSince is the unix-seconds initial-sync horizon. On create,
	// omit to default to time.Now() (SPA "add mailbox" only pulls fresh
	// mail). Send 0 to explicitly opt out (sync all UIDs after the durable
	// cursor). On PATCH,
	// omit = leave alone; 0 = clear (revert to sync-all); positive =
	// set. Watcher maps non-null values onto IMAP SEARCH SINCE.
	SyncSince *int64 `json:"sync_since,omitempty"`
	Enabled   *bool  `json:"enabled,omitempty"`
	// MarkSeen opts into the pre-cursor behaviour: after each successful
	// ingest the watcher STOREs +\Seen on the processed UIDs. Default
	// off — the watcher never touches \Seen so the operator's mail
	// client keeps its own read/unread state.
	MarkSeen *bool `json:"mark_seen,omitempty"`
}

// ---------- list + get + create + patch + delete ----------

// ListEmailAccounts — GET /api/email-accounts.
func (s *Server) ListEmailAccounts(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	if r.URL.Query().Get("counts") == "1" {
		var total, enabled int
		err := s.DB.Read.QueryRowContext(r.Context(), `
			SELECT COUNT(*), COUNT(*) FILTER (WHERE enabled = 1)
			FROM email_accounts WHERE system_id = ? AND (? OR owner_id = ?)`,
			systemID, isAdmin, p.UserID).Scan(&total, &enabled)
		if err != nil {
			s.serverErr(w, "email_accounts.count", err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]int{"count": total, "enabled_count": enabled})
		return
	}
	var (
		rows []emailaccounts.Account
		err  error
	)
	if isAdmin {
		rows, err = emailaccounts.List(r.Context(), s.DB, systemID)
	} else {
		rows, err = emailaccounts.ListByOwner(r.Context(), s.DB, systemID, p.UserID)
	}
	if err != nil {
		s.serverErr(w, "email_accounts.list", err)
		return
	}
	if rows == nil {
		rows = []emailaccounts.Account{}
	}
	oauthReady := s.EmailwatchMSAL != nil && s.EmailwatchMSAL.Ready()
	oauthReason := ""
	if !oauthReady {
		oauthReason = "The Suchi Microsoft sign-in registration is not available on this build."
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"accounts": rows,
		"capabilities": map[string]any{
			"microsoft_oauth": map[string]any{
				"ready": oauthReady, "reason": oauthReason,
			},
		},
	})
}

// GetEmailAccount — GET /api/email-accounts/{id}.
func (s *Server) GetEmailAccount(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireNamespaceObject(w, r, p, "email_accounts", id); !ok {
		return
	}
	acc, err := emailaccounts.Get(r.Context(), s.DB, id)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err != nil {
		s.serverErr(w, "email_accounts.get", err)
		return
	}
	if !isAdmin && acc.OwnerID != p.UserID {
		// Existence-safe 404 — members can't probe other users' rows.
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	s.writeJSON(w, http.StatusOK, acc)
}

// CreateEmailAccount — POST /api/email-accounts.
func (s *Server) CreateEmailAccount(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	var in emailAccountInput
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}

	acc := emailaccounts.Account{SystemID: systemID}
	if in.Name != nil {
		acc.Name = strings.TrimSpace(*in.Name)
	}
	if isAdmin {
		if in.OwnerID != nil {
			acc.OwnerID = *in.OwnerID
		}
	} else {
		// Members can't spoof an owner_id — server-force self before
		// validation so the wire value never lands in the row.
		acc.OwnerID = p.UserID
	}
	if in.Provider != nil {
		acc.Provider = emailaccounts.Provider(strings.TrimSpace(*in.Provider))
	}
	if in.Host != nil {
		acc.Host = strings.TrimSpace(*in.Host)
	}
	if in.Port != nil {
		acc.Port = *in.Port
	}
	if in.UseTLS != nil {
		acc.UseTLS = *in.UseTLS
	}
	if in.TLSCAFile != nil {
		acc.TLSCAFile = strings.TrimSpace(*in.TLSCAFile)
		if !isAdmin && acc.TLSCAFile != "" {
			s.writeError(w, http.StatusForbidden, "admin_required",
				"custom TLS CA files require the admin role")
			return
		}
	}
	if in.Folder != nil {
		acc.Folder = strings.TrimSpace(*in.Folder)
	}
	if in.ProcessedFolder != nil {
		acc.ProcessedFolder = strings.TrimSpace(*in.ProcessedFolder)
	}
	if in.PollIntervalMin != nil {
		acc.PollIntervalMin = *in.PollIntervalMin
		if err := emailaccounts.ValidatePollInterval(acc.PollIntervalMin); err != nil {
			s.writeError(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
	}
	if in.Username != nil {
		acc.Username = strings.TrimSpace(*in.Username)
	}
	if in.OAuthAccountID != nil {
		acc.OAuthAccountID = strings.TrimSpace(*in.OAuthAccountID)
	}
	if in.IntakePolicy != nil {
		acc.IntakePolicy = *in.IntakePolicy
	}
	// Initial-sync horizon. Omitted → "from now on"; explicit 0 → no
	// date floor (all UIDs after the durable cursor).
	if in.SyncSince == nil {
		nowTS := time.Now().Unix()
		acc.SyncSince = &nowTS
	} else if *in.SyncSince < 0 {
		s.writeError(w, http.StatusBadRequest, "validation",
			"sync_since must be zero or positive")
		return
	} else if *in.SyncSince > 0 {
		v := *in.SyncSince
		acc.SyncSince = &v
	}
	if in.Enabled != nil {
		acc.Enabled = *in.Enabled
	}
	if in.MarkSeen != nil {
		acc.MarkSeen = *in.MarkSeen
	}

	// Provider presets fill connection defaults and own the authentication
	// method. Host, port, and TLS remain overridable; auth does not.
	if acc.Provider != "" {
		p, ok := emailwatch.Presets[string(acc.Provider)]
		if !ok {
			s.writeError(w, http.StatusBadRequest, "unknown_provider",
				fmt.Sprintf("provider %q is not a known preset", acc.Provider))
			return
		}
		if acc.Host == "" {
			acc.Host = p.Host
		}
		if acc.Port == 0 {
			acc.Port = p.Port
		}
		if in.UseTLS == nil {
			acc.UseTLS = p.UseTLS
		}
		acc.AuthMethod = emailaccounts.AuthMethod(p.AuthMethod)
	}

	// OAuth create accepts the authenticated actor/system handoff returned by
	// completion, then stores the ordinary at-rest Microsoft credential.
	if acc.AuthMethod == emailaccounts.AuthXOAuth2 {
		if in.Password != nil && *in.Password != "" {
			s.writeError(w, http.StatusBadRequest, "oauth_required",
				"Microsoft mailboxes must use Sign in with Microsoft")
			return
		}
		if in.SealedSecretB64 == nil || *in.SealedSecretB64 == "" {
			s.writeError(w, http.StatusBadRequest, "oauth_required",
				"xoauth2 accounts require sealed_secret_b64 from /oauth/complete")
			return
		}
		if s.EmailwatchAEAD == nil {
			s.writeError(w, http.StatusServiceUnavailable, "no_aead", "server AEAD key not configured")
			return
		}
		sealed, err := base64.StdEncoding.DecodeString(*in.SealedSecretB64)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "bad_oauth_credential", "invalid OAuth handoff")
			return
		}
		payload, err := s.EmailwatchAEAD.Open(sealed)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "bad_oauth_credential", "invalid OAuth handoff")
			return
		}
		var handoff oauthCreationHandoff
		if err := json.Unmarshal(payload, &handoff); err != nil || handoff.ActorID != p.UserID || handoff.SystemID != systemID {
			s.writeError(w, http.StatusBadRequest, "bad_oauth_credential", "OAuth handoff belongs to another user or system")
			return
		}
		acc.SealedSecret, err = emailaccounts.SealMicrosoftOAuthCredential(s.EmailwatchAEAD, handoff.Credential)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "bad_oauth_credential", "invalid OAuth handoff")
			return
		}
		acc.Username, acc.OAuthAccountID = handoff.Username, handoff.OAuthAccountID
	} else {
		if in.SealedSecretB64 != nil || in.OAuthAccountID != nil {
			s.writeError(w, http.StatusBadRequest, "unsupported_oauth",
				"OAuth credentials are only supported for Microsoft mailboxes")
			return
		}
		if in.Password == nil || *in.Password == "" {
			s.writeError(w, http.StatusBadRequest, "missing_password",
				"a password is required for this provider")
			return
		}
		if s.EmailwatchAEAD == nil {
			s.writeError(w, http.StatusServiceUnavailable, "no_aead",
				"server AEAD key not configured")
			return
		}
		sealed, err := emailaccounts.SealPassword(s.EmailwatchAEAD, *in.Password)
		if err != nil {
			s.serverErr(w, "email_accounts.seal", err)
			return
		}
		acc.SealedSecret = sealed
	}

	if err := s.validateOwnerID(r.Context(), acc.OwnerID); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_owner", err.Error())
		return
	}

	var created *emailaccounts.Account
	err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if _, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID); err != nil {
			return err
		}
		var err error
		created, err = emailaccounts.Create(r.Context(), tx, acc, p)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "mailbox owner or system unavailable")
		return
	}
	if err != nil {
		if strings.HasPrefix(err.Error(), "emailaccounts:") {
			s.writeError(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		s.serverErr(w, "email_accounts.create", err)
		return
	}

	audit.Log(r.Context(), s.DB, s.Log, audit.Event{
		SystemID:   systemID,
		Actor:      auth.FromContext(r.Context()),
		Action:     "email_account.create",
		ObjectKind: "email_account",
		ObjectID:   created.ID,
		After:      accountAuditView(created),
		RequestID:  logx.RequestID(r.Context()),
	})
	s.reloadEmailwatch(r.Context())
	s.writeJSON(w, http.StatusCreated, created)
}

// PatchEmailAccount — PATCH /api/email-accounts/{id}.
func (s *Server) PatchEmailAccount(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireNamespaceObject(w, r, p, "email_accounts", id); !ok {
		return
	}
	var in emailAccountInput
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}

	before, err := emailaccounts.Get(r.Context(), s.DB, id)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err != nil {
		s.serverErr(w, "email_accounts.get", err)
		return
	}
	if !isAdmin && before.OwnerID != p.UserID {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	// Members can never re-owner a row via PATCH — silently ignore.
	if !isAdmin {
		if in.TLSCAFile != nil {
			s.writeError(w, http.StatusForbidden, "admin_required",
				"custom TLS CA files require the admin role")
			return
		}
		in.OwnerID = nil
	}
	if in.OAuthAccountID != nil || in.SealedSecretB64 != nil {
		s.writeError(w, http.StatusBadRequest, "oauth_managed",
			"Microsoft credentials can only be changed through Sign in with Microsoft")
		return
	}

	patch := emailaccounts.AccountPatch{
		Name:            trimStringPtr(in.Name),
		OwnerID:         in.OwnerID,
		Host:            trimStringPtr(in.Host),
		Port:            in.Port,
		UseTLS:          in.UseTLS,
		TLSCAFile:       trimStringPtr(in.TLSCAFile),
		Folder:          trimStringPtr(in.Folder),
		ProcessedFolder: trimStringPtr(in.ProcessedFolder),
		PollIntervalMin: in.PollIntervalMin,
		Username:        trimStringPtr(in.Username),
		IntakePolicy:    in.IntakePolicy,
		SyncSince:       in.SyncSince,
		Enabled:         in.Enabled,
		MarkSeen:        in.MarkSeen,
	}
	if patch.PollIntervalMin != nil {
		if err := emailaccounts.ValidatePollInterval(*patch.PollIntervalMin); err != nil {
			s.writeError(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
	}
	if in.Provider != nil {
		prov := emailaccounts.Provider(strings.TrimSpace(*in.Provider))
		if _, ok := emailwatch.Presets[string(prov)]; !ok {
			s.writeError(w, http.StatusBadRequest, "unknown_provider",
				fmt.Sprintf("provider %q is not a known preset", prov))
			return
		}
		if prov != before.Provider {
			s.writeError(w, http.StatusBadRequest, "provider_immutable",
				"mailbox provider cannot be changed; create a new mailbox instead")
			return
		}
	}

	passwordUpdated := false
	if in.Password != nil && *in.Password != "" {
		if before.Provider == emailaccounts.ProviderMicrosoft {
			s.writeError(w, http.StatusBadRequest, "oauth_required",
				"Microsoft mailboxes must use Sign in with Microsoft")
			return
		}
		if s.EmailwatchAEAD == nil {
			s.writeError(w, http.StatusServiceUnavailable, "no_aead",
				"server AEAD key not configured")
			return
		}
		sealed, err := emailaccounts.SealPassword(s.EmailwatchAEAD, *in.Password)
		if err != nil {
			s.serverErr(w, "email_accounts.seal", err)
			return
		}
		patch.SealedSecret = &sealed
		passwordUpdated = true
	}

	if patch.OwnerID != nil {
		if err := s.validateOwnerID(r.Context(), *patch.OwnerID); err != nil {
			s.writeError(w, http.StatusBadRequest, "bad_owner", err.Error())
			return
		}
	}

	var updated *emailaccounts.Account
	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		var err error
		updated, err = emailaccounts.Patch(r.Context(), tx, id, patch, p)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err != nil {
		if strings.HasPrefix(err.Error(), "emailaccounts:") {
			s.writeError(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		s.serverErr(w, "email_accounts.patch", err)
		return
	}

	after := accountAuditView(updated)
	if passwordUpdated {
		after["password_updated"] = true
	}
	audit.Log(r.Context(), s.DB, s.Log, audit.Event{
		SystemID:   before.SystemID,
		Actor:      auth.FromContext(r.Context()),
		Action:     "email_account.update",
		ObjectKind: "email_account",
		ObjectID:   id,
		Before:     accountAuditView(before),
		After:      after,
		RequestID:  logx.RequestID(r.Context()),
	})
	s.reloadEmailwatch(r.Context())
	s.writeJSON(w, http.StatusOK, updated)
}

// DeleteEmailAccount — DELETE /api/email-accounts/{id}.
func (s *Server) DeleteEmailAccount(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireNamespaceObject(w, r, p, "email_accounts", id); !ok {
		return
	}
	before, err := emailaccounts.Get(r.Context(), s.DB, id)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err != nil {
		s.serverErr(w, "email_accounts.get", err)
		return
	}
	if !isAdmin && before.OwnerID != p.UserID {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err := s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error { return emailaccounts.Delete(r.Context(), tx, id, p) }); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
			return
		}
		s.serverErr(w, "email_accounts.delete", err)
		return
	}
	audit.Log(r.Context(), s.DB, s.Log, audit.Event{
		SystemID:   before.SystemID,
		Actor:      auth.FromContext(r.Context()),
		Action:     "email_account.delete",
		ObjectKind: "email_account",
		ObjectID:   id,
		Before:     accountAuditView(before),
		RequestID:  logx.RequestID(r.Context()),
	})
	s.reloadEmailwatch(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// ---------- test dial ----------

// TestEmailAccount — POST /api/email-accounts/{id}/test.
//
// Dials the stored IMAP host, authenticates, logs out. Returns
// {ok, message}. Never 500s on a connect / auth failure — that is user
// data being wrong, not a server bug.
func (s *Server) TestEmailAccount(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireNamespaceObject(w, r, p, "email_accounts", id); !ok {
		return
	}
	acc, err := emailaccounts.Get(r.Context(), s.DB, id)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err != nil {
		s.serverErr(w, "email_accounts.get", err)
		return
	}
	if !isAdmin && acc.OwnerID != p.UserID {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	fail := func(message string, detail error, exposeDetail bool) {
		if detail != nil {
			if exposeDetail {
				message += ": " + detail.Error()
			} else {
				s.Log.Warn("api.email_accounts.test", "account_id", acc.ID, "err", detail.Error())
			}
		}
		if err := emailaccounts.MarkSync(r.Context(), s.DB, acc.ID, acc.LastSyncAt, message); err != nil {
			s.serverErr(w, "email_accounts.mark_test_failure", err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": message})
	}

	if acc.AuthMethod == emailaccounts.AuthXOAuth2 && s.EmailwatchMSAL == nil {
		fail("Microsoft OAuth is unavailable on this server", nil, false)
		return
	}
	if s.EmailwatchAEAD == nil {
		fail("Stored credentials are unavailable; check the server encryption configuration", nil, false)
		return
	}

	var authFn func(*imapclient.Client) error
	switch acc.AuthMethod {
	case emailaccounts.AuthPassword:
		pw, err := emailaccounts.OpenPassword(s.EmailwatchAEAD, acc.SealedSecret)
		if err != nil {
			fail("The stored password is unavailable; replace it and try again", err, false)
			return
		}
		authFn = func(c *imapclient.Client) error { return c.Login(acc.Username, pw) }
	case emailaccounts.AuthXOAuth2:
		credential, err := emailaccounts.OpenMicrosoftOAuthCredential(s.EmailwatchAEAD, acc.SealedSecret)
		if err != nil {
			fail("The Microsoft credential is unavailable; sign in again", err, false)
			return
		}
		client, err := s.EmailwatchMSAL.ClientFor(credential.ClientID)
		if err != nil {
			fail("The Microsoft sign-in registration is unavailable; check server configuration", err, false)
			return
		}
		refreshed, err := client.AcquireTokenSilent(r.Context(), credential.CacheJSON, acc.OAuthAccountID)
		if err != nil {
			fail("The Microsoft session expired; sign in again", err, false)
			return
		}
		if refreshed.Rotated {
			sealed, sealErr := emailaccounts.SealMicrosoftOAuthCredential(s.EmailwatchAEAD,
				emailaccounts.MicrosoftOAuthCredential{ClientID: credential.ClientID, CacheJSON: refreshed.CacheJSON})
			if sealErr == nil {
				_ = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
					_, err := emailaccounts.Patch(r.Context(), tx, acc.ID, emailaccounts.AccountPatch{SealedSecret: &sealed}, p)
					return err
				})
			}
		}
		token := refreshed.AccessToken
		authFn = func(c *imapclient.Client) error {
			return c.Authenticate(oauth.XOAUTH2Client(acc.Username, token))
		}
	default:
		fail("The stored authentication method is unsupported", nil, false)
		return
	}

	dialCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	c, err := emailwatch.DialAccount(dialCtx, acc)
	if err != nil {
		fail("Connect failed", err, true)
		return
	}
	defer c.Logout()

	if err := authFn(c); err != nil {
		fail("Login failed", err, true)
		return
	}
	// Clear only the failure this test observed. A poll that records a newer
	// error while authentication is in flight remains authoritative.
	if err := emailaccounts.ClearErrorIfCurrent(r.Context(), s.DB, acc.ID, acc.LastError); err != nil {
		s.serverErr(w, "email_accounts.clear_test_error", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "message": "Connected — mailbox reachable.",
	})
}

// PreviewEmailAccount evaluates a proposed policy against at most 25 recent,
// unchecked messages. Only envelope fields and attachment filenames are read.
func (s *Server) PreviewEmailAccount(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireNamespaceObject(w, r, p, "email_accounts", id); !ok {
		return
	}
	acc, err := emailaccounts.Get(r.Context(), s.DB, id)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err != nil {
		s.serverErr(w, "email_accounts.preview.get", err)
		return
	}
	if !isAdmin && acc.OwnerID != p.UserID {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	var body struct {
		IntakePolicy *emailaccounts.IntakePolicy `json:"intake_policy,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	policy := acc.IntakePolicy
	if body.IntakePolicy != nil {
		policy = *body.IntakePolicy
	}
	if _, err := emailaccounts.NormalizeIntakePolicy(policy); err != nil {
		s.writeError(w, http.StatusBadRequest, "validation", err.Error())
		return
	}

	previewAccount := *acc
	previewAccount.Enabled = true
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	watcher, err := emailwatch.New(ctx, &previewAccount, emailwatch.Config{}, s.DB,
		nil, nil, s.EmailwatchAEAD, s.EmailwatchMSAL, s.Log)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if watcher == nil {
		s.writeError(w, http.StatusBadRequest, "mailbox_unavailable",
			"The mailbox owner is disabled or no longer available")
		return
	}
	result, err := watcher.PreviewPolicy(ctx, policy)
	if err != nil {
		s.Log.Warn("api.email_accounts.preview", "account_id", id, "err", err.Error())
		s.writeError(w, http.StatusBadGateway, "preview_failed",
			"Could not inspect the mailbox; check the connection and try again")
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

// ---------- oauth device-code ----------

// StartEmailAccountOAuth — POST /api/email-accounts/oauth/start.
func (s *Server) StartEmailAccountOAuth(w http.ResponseWriter, r *http.Request) {
	p, _ := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	systemID, ok := s.requireSystem(w, r, p)
	if !ok {
		return
	}
	var body struct {
		Provider string `json:"provider"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if body.Provider != "microsoft" {
		s.writeError(w, http.StatusBadRequest, "unsupported_provider",
			"only microsoft device-code flow is supported")
		return
	}
	if s.EmailwatchMSAL == nil {
		s.writeError(w, http.StatusServiceUnavailable, "no_msal",
			"Microsoft OAuth is unavailable on this server")
		return
	}
	client, clientID, ready := s.EmailwatchMSAL.Active()
	if !ready {
		s.writeError(w, http.StatusServiceUnavailable, "no_msal",
			"The Suchi Microsoft sign-in registration is not available on this build")
		return
	}
	handle, err := newFlowHandle()
	if err != nil {
		s.serverErr(w, "email_accounts.oauth.handle", err)
		return
	}
	now := time.Now()
	entry := oauthFlowEntry{clientID: clientID, ownerID: p.UserID, systemID: systemID, expiresAt: now.Add(oauthFlowTTL)}
	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		if current.Role != "admin" {
			caps, err := s.userCapabilitiesInTx(r.Context(), tx, current.UserID)
			if err != nil {
				return err
			}
			if !caps.Has(authz.CapMailboxes) {
				return errSystemUnavailable
			}
		}
		if !s.oauthFlows.put(handle, entry, now) {
			return errOAuthFlowActive
		}
		return nil
	})
	if errors.Is(err, errOAuthFlowActive) {
		s.writeError(w, http.StatusTooManyRequests, "too_many_flows", "too many Microsoft sign-ins are already pending")
		return
	}
	if err != nil {
		s.serverErr(w, "email_accounts.oauth.entry", err)
		return
	}
	flow, err := client.DeviceCodeStart(r.Context())
	if err != nil {
		s.oauthFlows.delete(handle)
		s.serverErr(w, "email_accounts.oauth.start", err)
		return
	}
	if flow.ExpiresAt.Before(entry.expiresAt) {
		entry.expiresAt = flow.ExpiresAt
	}
	s.oauthFlows.mu.Lock()
	if current, exists := s.oauthFlows.entries[handle]; exists {
		current.expiresAt = entry.expiresAt
		s.oauthFlows.entries[handle] = current
	}
	s.oauthFlows.mu.Unlock()
	go func() {
		ctx, cancel := context.WithDeadline(context.Background(), entry.expiresAt)
		defer cancel()
		completed, err := client.DeviceCodeComplete(ctx, flow)
		s.oauthFlows.finish(handle, completed, err)
	}()
	s.writeJSON(w, http.StatusOK, map[string]any{
		"flow_handle":      handle,
		"user_code":        flow.UserCode,
		"verification_url": flow.VerificationURL,
		"expires_at":       entry.expiresAt.Unix(),
		"message":          flow.Message,
	})
}

// CompleteEmailAccountOAuth — POST /api/email-accounts/oauth/complete.
func (s *Server) CompleteEmailAccountOAuth(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	var body struct {
		FlowHandle string `json:"flow_handle"`
		AccountID  *int64 `json:"account_id,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	var systemID, accountID int64
	if body.AccountID != nil {
		accountID = *body.AccountID
		var ok bool
		systemID, ok = s.requireNamespaceObject(w, r, p, "email_accounts", accountID)
		if !ok {
			return
		}
	} else {
		var ok bool
		systemID, ok = s.requireSystem(w, r, p)
		if !ok {
			return
		}
	}
	// Existing-row completion is restricted to Microsoft mailboxes and
	// remains ownership-scoped for members.
	if body.AccountID != nil {
		existing, err := emailaccounts.Get(r.Context(), s.DB, *body.AccountID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !isAdmin && existing.OwnerID != p.UserID) {
			s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
			return
		}
		if err != nil {
			s.serverErr(w, "email_accounts.get", err)
			return
		}
		if existing.Provider != emailaccounts.ProviderMicrosoft {
			s.writeError(w, http.StatusBadRequest, "not_microsoft",
				"Microsoft sign-in can only be attached to a Microsoft mailbox")
			return
		}
	}
	if body.FlowHandle == "" {
		s.writeError(w, http.StatusBadRequest, "missing_handle", "flow_handle is required")
		return
	}
	if s.EmailwatchMSAL == nil {
		s.writeError(w, http.StatusServiceUnavailable, "no_msal",
			"Microsoft OAuth is unavailable on this server")
		return
	}

	entry, err := s.oauthFlows.begin(body.FlowHandle, time.Now(), p.UserID, systemID)
	if errors.Is(err, errOAuthFlowMissing) {
		s.writeError(w, http.StatusNotFound, "flow_gone",
			"flow_handle unknown or already consumed")
		return
	}
	if errors.Is(err, errOAuthFlowExpired) {
		s.writeError(w, http.StatusGone, "flow_expired",
			"flow_handle expired; start a new flow")
		return
	}
	if errors.Is(err, errOAuthFlowPending) {
		s.writeJSON(w, http.StatusAccepted, map[string]any{"status": "pending"})
		return
	}
	if errors.Is(err, errOAuthFlowActive) {
		s.writeError(w, http.StatusConflict, "flow_active",
			"flow completion is already in progress")
		return
	}
	defer s.oauthFlows.release(body.FlowHandle)
	if entry.ownerID != p.UserID {
		s.writeError(w, http.StatusNotFound, "flow_gone", "flow_handle unknown or already consumed")
		return
	}

	if entry.clientID == "" {
		s.writeError(w, http.StatusNotFound, "flow_gone", "OAuth flow has no issuing registration")
		return
	}
	if entry.err != nil {
		s.oauthFlows.delete(body.FlowHandle)
		if errors.Is(entry.err, context.DeadlineExceeded) {
			s.writeError(w, http.StatusGone, "flow_expired",
				"Microsoft sign-in expired; start a new flow")
			return
		}
		s.Log.Warn("api.email_accounts.oauth.complete", "err", entry.err.Error())
		s.writeError(w, http.StatusBadRequest, "oauth_failed",
			"Microsoft did not complete sign-in; retry or check the account's consent policy")
		return
	}
	completed := entry.completed

	if s.EmailwatchAEAD == nil {
		s.writeError(w, http.StatusServiceUnavailable, "no_aead",
			"server AEAD key not configured")
		return
	}

	if body.AccountID != nil {
		sealed, err := emailaccounts.SealMicrosoftOAuthCredential(s.EmailwatchAEAD,
			emailaccounts.MicrosoftOAuthCredential{ClientID: entry.clientID, CacheJSON: completed.CacheJSON})
		if err != nil {
			s.serverErr(w, "email_accounts.oauth.seal", err)
			return
		}
		am := emailaccounts.AuthXOAuth2
		oid := completed.HomeAccountID
		user := completed.PreferredUsername
		on := true
		patch := emailaccounts.AccountPatch{
			AuthMethod:     &am,
			SealedSecret:   &sealed,
			OAuthAccountID: &oid,
			Username:       &user,
			Enabled:        &on,
		}
		var updated *emailaccounts.Account
		err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
			if _, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID); err != nil {
				return err
			}
			s.oauthFlows.mu.Lock()
			_, exists := s.oauthFlows.entries[body.FlowHandle]
			s.oauthFlows.mu.Unlock()
			if !exists {
				return errSystemUnavailable
			}
			var provider string
			if err := tx.QueryRowContext(r.Context(), "SELECT provider FROM email_accounts WHERE id = ? AND system_id = ?", accountID, systemID).Scan(&provider); err != nil {
				return err
			}
			if provider != string(emailaccounts.ProviderMicrosoft) {
				return sql.ErrNoRows
			}
			var err error
			updated, err = emailaccounts.Patch(r.Context(), tx, accountID, patch, p)
			return err
		})
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
			return
		}
		if err != nil {
			s.serverErr(w, "email_accounts.oauth.patch", err)
			return
		}
		s.oauthFlows.delete(body.FlowHandle)
		audit.Log(r.Context(), s.DB, s.Log, audit.Event{
			SystemID:   systemID,
			Actor:      auth.FromContext(r.Context()),
			Action:     "email_account.oauth_complete",
			ObjectKind: "email_account",
			ObjectID:   updated.ID,
			After: map[string]any{
				"oauth_account_id":    completed.HomeAccountID,
				"username":            completed.PreferredUsername,
				"token_cache_updated": true,
			},
			RequestID: logx.RequestID(r.Context()),
		})
		s.reloadEmailwatch(r.Context())
		s.writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"username":         completed.PreferredUsername,
			"oauth_account_id": completed.HomeAccountID,
		})
		return
	}

	handoff, err := s.sealOAuthHandoff(p.UserID, systemID, entry.clientID, completed)
	if err != nil {
		s.serverErr(w, "email_accounts.oauth.handoff", err)
		return
	}
	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		current, err := s.currentWriterPrincipal(r.Context(), tx, p, systemID)
		if err != nil {
			return err
		}
		if current.Role != "admin" {
			caps, err := s.userCapabilitiesInTx(r.Context(), tx, current.UserID)
			if err != nil {
				return err
			}
			if !caps.Has(authz.CapMailboxes) {
				return errSystemUnavailable
			}
		}
		s.oauthFlows.mu.Lock()
		_, exists := s.oauthFlows.entries[body.FlowHandle]
		s.oauthFlows.mu.Unlock()
		if !exists {
			return errSystemUnavailable
		}
		return nil
	})
	if err != nil {
		s.serverErr(w, "email_accounts.oauth.pending", err)
		return
	}
	s.oauthFlows.delete(body.FlowHandle)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"username":          completed.PreferredUsername,
		"oauth_account_id":  completed.HomeAccountID,
		"sealed_secret_b64": handoff,
	})
}

// RevokeEmailAccountOAuth — POST /api/email-accounts/{id}/oauth/revoke.
//
// Clears the sealed token cache, drops the OAuth account id, and disables the
// row. The account remains a Microsoft OAuth mailbox and is unusable until the
// operator signs in again.
func (s *Server) RevokeEmailAccountOAuth(w http.ResponseWriter, r *http.Request) {
	p, isAdmin := s.requireCapability(w, r, authz.CapMailboxes)
	if p == nil {
		return
	}
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireNamespaceObject(w, r, p, "email_accounts", id); !ok {
		return
	}
	before, err := emailaccounts.Get(r.Context(), s.DB, id)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if err != nil {
		s.serverErr(w, "email_accounts.get", err)
		return
	}
	if !isAdmin && before.OwnerID != p.UserID {
		s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
		return
	}
	if before.Provider != emailaccounts.ProviderMicrosoft {
		s.writeError(w, http.StatusBadRequest, "not_microsoft",
			"Microsoft sign-in can only be revoked from a Microsoft mailbox")
		return
	}

	// The store rejects a zero-length sealed_secret because the column
	// is NOT NULL. A single-byte placeholder keeps the write valid while
	// making the row obviously unusable until re-credentialed.
	placeholder := []byte{0}
	empty := ""
	am := emailaccounts.AuthXOAuth2
	off := false
	patch := emailaccounts.AccountPatch{
		SealedSecret:   &placeholder,
		OAuthAccountID: &empty,
		AuthMethod:     &am,
		Enabled:        &off,
	}
	var updated *emailaccounts.Account
	err = s.DB.WriteTx(r.Context(), func(tx *sql.Tx) error {
		var err error
		updated, err = emailaccounts.Patch(r.Context(), tx, id, patch, p)
		return err
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.writeError(w, http.StatusNotFound, "not_found", "email account not found")
			return
		}
		s.serverErr(w, "email_accounts.oauth.revoke", err)
		return
	}
	audit.Log(r.Context(), s.DB, s.Log, audit.Event{
		SystemID:   before.SystemID,
		Actor:      auth.FromContext(r.Context()),
		Action:     "email_account.oauth_revoke",
		ObjectKind: "email_account",
		ObjectID:   id,
		Before:     accountAuditView(before),
		After:      accountAuditView(updated),
		RequestID:  logx.RequestID(r.Context()),
	})
	s.reloadEmailwatch(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// ---------- helpers ----------

// accountAuditView drops the sealed_secret before an audit row lands.
// Callers must use this helper — never marshal an Account directly into
// audit.Event.After / .Before.
func accountAuditView(a *emailaccounts.Account) map[string]any {
	if a == nil {
		return nil
	}
	return map[string]any{
		"id":                a.ID,
		"system_id":         a.SystemID,
		"name":              a.Name,
		"owner_id":          a.OwnerID,
		"provider":          string(a.Provider),
		"host":              a.Host,
		"port":              a.Port,
		"use_tls":           a.UseTLS,
		"folder":            a.Folder,
		"processed_folder":  a.ProcessedFolder,
		"poll_interval_min": a.PollIntervalMin,
		"auth_method":       string(a.AuthMethod),
		"username":          a.Username,
		"oauth_account_id":  a.OAuthAccountID,
		"intake_policy":     a.IntakePolicy,
		"sync_since":        syncSinceAudit(a.SyncSince),
		"enabled":           a.Enabled,
		"mark_seen":         a.MarkSeen,
	}
}

// syncSinceAudit returns 0 for nil (== "sync all") and the unix
// timestamp otherwise. The map value must be a plain int64 so audit
// diffs stay stable across restarts (a *int64 pointer would render
// as a pointer address).
func syncSinceAudit(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func (s *Server) pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeError(w, http.StatusBadRequest, "bad_id", "id must be a positive integer")
		return 0, false
	}
	return id, true
}

func (s *Server) validateOwnerID(ctx context.Context, uid int64) error {
	if uid <= 0 {
		return errors.New("owner_id required")
	}
	allowed, err := systems.CanEnter(ctx, s.DB.Read, uid, collectionSystemID(ctx, auth.FromContext(ctx)))
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("owner unavailable in this system")
	}
	return nil
}

// reloadEmailwatch is a no-op when the reloader wasn't wired (tests,
// headless smoke suites). Errors are logged and swallowed — a reload
// failure never blocks a write that already committed.
func (s *Server) reloadEmailwatch(ctx context.Context) {
	if s.EmailwatchReload == nil {
		return
	}
	if err := s.EmailwatchReload(ctx); err != nil {
		s.Log.Warn("email_accounts.reload_failed", "err", err.Error())
	}
}

// newFlowHandle returns a URL-safe 16-byte random handle.
func newFlowHandle() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// trimStringPtr preserves the sparse-patch contract: nil → nil (leave
// column alone), non-nil → trimmed value (may be empty, meaning "clear
// this column").
func trimStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	return &v
}
