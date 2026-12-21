// SPDX-License-Identifier: AGPL-3.0-or-later

package localauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
)

// SetupRequest is the payload for POST /setup.
type SetupRequest struct {
	Token       string `json:"token"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

// SetupHandler completes first-boot initialization. Consumes the setup
// token on success; refuses to run when the instance is already
// initialized.
func (p *Plugin) SetupHandler(w http.ResponseWriter, r *http.Request) {
	if p.SetupToken() == "" {
		http.Error(w, "already initialized", http.StatusConflict)
		return
	}
	var req SetupRequest
	if err := decodeJSONRequest(w, r, &req); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if _, err := p.applySetup(r.Context(), req); err != nil {
		status := setupErrStatus(err)
		if status == http.StatusServiceUnavailable {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", "1")
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// SetupFormHandler is the browser sibling of SetupHandler. Accepts a
// url-encoded form, creates the admin, plants a session cookie, and
// 302s to /. On any error redirects back to /bootstrap?error=... so the
// UI can display the failure. Kept separate from SetupHandler so
// API JSON contracts and browser flows don't fight over one
// response shape.
func (p *Plugin) SetupFormHandler(w http.ResponseWriter, r *http.Request) {
	if p.SetupToken() == "" {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/bootstrap?error="+url.QueryEscape("bad form"), http.StatusFound)
		return
	}
	req := SetupRequest{
		Token:       r.PostForm.Get("token"),
		Email:       r.PostForm.Get("email"),
		DisplayName: r.PostForm.Get("display_name"),
		Password:    r.PostForm.Get("password"),
	}
	userID, err := p.applySetup(r.Context(), req)
	if err != nil {
		if setupErrStatus(err) == http.StatusServiceUnavailable {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", "1")
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, "/bootstrap?error="+url.QueryEscape(err.Error()),
			http.StatusFound)
		return
	}
	// Auto-login: plant a session cookie so the operator lands on / as
	// the admin they just created, no re-typing.
	cookie, err := p.IssueSession(r.Context(), userID, r)
	if err != nil {
		p.log.Error("localauth.setup.session_failed", "err", err.Error())
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, "/", http.StatusFound)
}

// applySetup is the shared core of SetupHandler + SetupFormHandler.
// Returns the created user id + a friendly error suitable for either
// JSON or a query-string redirect.
func (p *Plugin) applySetup(ctx context.Context, req SetupRequest) (int64, error) {
	if req.Token == "" || strings.TrimSpace(req.Email) == "" || req.Password == "" {
		return 0, errSetupMissing
	}
	normalizedEmail, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		return 0, errSetupInvalidEmail
	}
	req.Email = normalizedEmail
	if len(req.Password) < MinPasswordLen {
		return 0, errSetupWeakPassword
	}
	p.setupMu.Lock()
	defer p.setupMu.Unlock()
	if p.setupToken == "" {
		return 0, errSetupBadToken
	}
	if time.Since(p.setupTokenIssuedAt) >= SetupTokenTTL {
		if err := p.mintSetupToken(); err != nil {
			return 0, errSetupMint
		}
		return 0, errSetupExpired
	}
	// Constant-time compare — a length-difference leak would let attackers
	// binary-search the token length. Cheap defense.
	if len(req.Token) != len(p.setupToken) ||
		!constantTimeEq(req.Token, p.setupToken) {
		return 0, errSetupBadToken
	}
	hash, err := HashPassword(req.Password)
	if err != nil {
		if errors.Is(err, errPasswordWorkBusy) {
			return 0, errSetupHashBusy
		}
		return 0, errSetupHash
	}
	displayName := req.DisplayName
	if displayName == "" {
		displayName = req.Email
	}
	var userID int64
	err = p.db.WriteTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		res, err := tx.ExecContext(ctx, `
			INSERT INTO users(email, display_name, role, password_hash, created_at, updated_at)
			VALUES (?, ?, 'admin', ?, ?, ?)
		`, req.Email, displayName, hash, now, now)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		userID = id
		return nil
	})
	if err != nil {
		p.log.Error("localauth.setup.insert_failed", "err", err.Error())
		return 0, errSetupInsert
	}
	p.setupToken = "" // burn the token
	p.setupTokenIssuedAt = time.Time{}
	p.log.Info("localauth.setup.completed", "email", req.Email)
	return userID, nil
}

// Setup errors — exported strings match the /bootstrap query-param the
// UI reads.
var (
	errSetupMissing      = &setupErr{msg: "token, email, and password required", code: http.StatusBadRequest}
	errSetupBadToken     = &setupErr{msg: "invalid token", code: http.StatusUnauthorized}
	errSetupExpired      = &setupErr{msg: "setup token expired; a replacement was written to the server log", code: http.StatusUnauthorized}
	errSetupWeakPassword = &setupErr{
		msg: "password must be at least 8 characters", code: http.StatusBadRequest,
	}
	errSetupInvalidEmail = &setupErr{msg: "email address is invalid or reserved", code: http.StatusBadRequest}
	errSetupMint         = &setupErr{msg: "token generation failed", code: http.StatusInternalServerError}
	errSetupHashBusy     = &setupErr{msg: "password hashing temporarily busy", code: http.StatusServiceUnavailable}
	errSetupHash         = &setupErr{msg: "password hashing failed", code: http.StatusInternalServerError}
	errSetupInsert       = &setupErr{msg: "account creation failed", code: http.StatusInternalServerError}
)

type setupErr struct {
	msg  string
	code int
}

func (e *setupErr) Error() string { return e.msg }

func setupErrStatus(err error) int {
	if se, ok := err.(*setupErr); ok {
		return se.code
	}
	return http.StatusInternalServerError
}

// LoginRequest is shared by POST /api/login and /api/token/.
type LoginRequest struct {
	Email         string `json:"email"`
	Password      string `json:"password"`
	TwoFactorCode string `json:"two_factor_code,omitempty"`
}

// LoginHandler validates credentials and creates a browser session. API
// clients use TokenHandler instead; keeping the two credential exchanges
// separate prevents headless clients from accumulating unused session rows.
func (p *Plugin) LoginHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	credentials, ok := p.authenticateCredentials(w, r)
	if !ok {
		return
	}
	prepared, err := p.PrepareSession(r)
	if err != nil {
		http.Error(w, "session failed", http.StatusInternalServerError)
		return
	}
	err = p.db.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if err := credentials.factor.consume(r.Context(), tx, credentials.userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(r.Context(),
			"DELETE FROM sessions WHERE expires_at <= ?", prepared.createdAt); err != nil {
			return err
		}
		return prepared.insert(r.Context(), tx, credentials.userID)
	})
	if p.handleCredentialCommitError(w, r, credentials.userID, err) {
		return
	}
	http.SetCookie(w, prepared.Cookie())
	w.WriteHeader(http.StatusNoContent)
}

// TokenHandler validates credentials and returns a scoped API token. It never
// creates a browser session or sets a cookie.
func (p *Plugin) TokenHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	credentials, ok := p.authenticateCredentials(w, r)
	if !ok {
		return
	}
	systemID := systems.DefaultID
	if values, present := r.URL.Query()["system"]; present {
		if len(values) != 1 || !systems.ValidCode(values[0]) {
			http.Error(w, "system unavailable", http.StatusNotFound)
			return
		}
		system, err := systems.ByCode(r.Context(), p.db.Read, values[0])
		if err != nil {
			http.Error(w, "system unavailable", http.StatusNotFound)
			return
		}
		systemID = system.ID
	}
	prepared, err := prepareAPIToken("login",
		auth.ScopeDocumentsRead+","+auth.ScopeDocumentsWrite, "")
	if err != nil {
		http.Error(w, "token failed", http.StatusInternalServerError)
		return
	}
	err = p.db.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if err := credentials.factor.consume(r.Context(), tx, credentials.userID); err != nil {
			return err
		}
		_, err := prepared.insert(r.Context(), tx, credentials.userID, systemID)
		return err
	})
	if errors.Is(err, errTokenSystemUnavailable) {
		http.Error(w, "system unavailable", http.StatusNotFound)
		return
	}
	if p.handleCredentialCommitError(w, r, credentials.userID, err) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": prepared.token})
}

type verifiedCredentials struct {
	userID int64
	factor factorUse
}

func (p *Plugin) authenticateCredentials(w http.ResponseWriter, r *http.Request) (verifiedCredentials, bool) {
	var req LoginRequest
	if err := decodeJSONRequest(w, r, &req); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return verifiedCredentials{}, false
	}
	if req.Email == "" || req.Password == "" {
		http.Error(w, "email and password required", http.StatusBadRequest)
		return verifiedCredentials{}, false
	}

	credentials, err := p.prepareCredentials(r.Context(), req)
	if err != nil {
		p.writeAuthenticationError(w, err)
		return verifiedCredentials{}, false
	}
	return credentials, true
}

func (p *Plugin) prepareCredentials(ctx context.Context, req LoginRequest) (verifiedCredentials, error) {
	account, err := p.verifyCredentials(ctx, req.Email, req.Password)
	if err != nil {
		return verifiedCredentials{}, err
	}
	factor, err := p.prepareFactor(ctx, account.userID, account.factor, req.TwoFactorCode, time.Now())
	if err != nil {
		return verifiedCredentials{}, err
	}
	return verifiedCredentials{userID: account.userID, factor: factor}, nil
}

func (p *Plugin) writeAuthenticationError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPasswordWorkBusy) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "authentication temporarily busy", http.StatusServiceUnavailable)
		return
	}
	status, code, retryAfter := factorErrorResponse(err)
	if status == http.StatusInternalServerError {
		http.Error(w, "server error", status)
		return
	}
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}
	writeJSONErrorCode(w, status, code)
}

// factorErrorResponse maps credential and factor errors to an HTTP status, a
// JSON error code, and Retry-After seconds (zero when not limited).
func factorErrorResponse(err error) (int, string, int) {
	var rateLimit *factorRateLimitError
	switch {
	case errors.As(err, &rateLimit):
		return http.StatusTooManyRequests, "too_many_attempts", rateLimit.retryAfter
	case errors.Is(err, errFactorLocked):
		return http.StatusForbidden, "two_factor_locked", 0
	case errors.Is(err, errTwoFactorRequired):
		return http.StatusUnauthorized, "two_factor_required", 0
	case errors.Is(err, errInvalidCredentials):
		return http.StatusUnauthorized, "invalid_credentials", 0
	default:
		return http.StatusInternalServerError, "server_error", 0
	}
}

func (p *Plugin) handleCredentialCommitError(w http.ResponseWriter, r *http.Request, userID int64, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errFactorRejected) {
		err = p.rejectFactor(r.Context(), userID, time.Now())
	}
	p.writeAuthenticationError(w, err)
	return true
}

func writeJSONErrorCode(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code})
}

// LoginFormHandler is the sibling of LoginHandler for browser HTML forms.
// Cookie-only — never issues tokens on this path.
func (p *Plugin) LoginFormHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	req := LoginRequest{
		Email:         r.PostForm.Get("email"),
		Password:      r.PostForm.Get("password"),
		TwoFactorCode: r.PostForm.Get("two_factor_code"),
	}
	if req.Email == "" || req.Password == "" {
		http.Redirect(w, r, "/login?error=missing", http.StatusFound)
		return
	}

	credentials, err := p.prepareCredentials(r.Context(), req)
	if err != nil {
		p.writeLoginFormError(w, r, req, err)
		return
	}

	prepared, err := p.PrepareSession(r)
	if err != nil {
		http.Error(w, "session failed", http.StatusInternalServerError)
		return
	}
	err = p.db.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if err := credentials.factor.consume(r.Context(), tx, credentials.userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(r.Context(),
			"DELETE FROM sessions WHERE expires_at <= ?", prepared.createdAt); err != nil {
			return err
		}
		return prepared.insert(r.Context(), tx, credentials.userID)
	})
	if errors.Is(err, errFactorRejected) {
		err = p.rejectFactor(r.Context(), credentials.userID, time.Now())
	}
	if err != nil {
		p.writeLoginFormError(w, r, req, err)
		return
	}
	http.SetCookie(w, prepared.Cookie())
	next := r.URL.Query().Get("next")
	if !safeLocalRedirect(next) {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusFound)
}

// writeLoginFormError redirects back to the HTML login page with a stable error
// code that core/ui maps to a translated message.
func (p *Plugin) writeLoginFormError(w http.ResponseWriter, r *http.Request, req LoginRequest, err error) {
	var rateLimit *factorRateLimitError
	code := ""
	switch {
	case errors.Is(err, errPasswordWorkBusy):
		w.Header().Set("Retry-After", "1")
		http.Error(w, "authentication temporarily busy", http.StatusServiceUnavailable)
		return
	case errors.As(err, &rateLimit):
		code = "too_many_attempts"
	case errors.Is(err, errFactorLocked):
		code = "two_factor_locked"
	case errors.Is(err, errTwoFactorRequired):
		code = "two_factor_required"
	case errors.Is(err, errInvalidCredentials) && req.TwoFactorCode != "":
		code = "two_factor_invalid"
	case errors.Is(err, errInvalidCredentials):
		code = "invalid_credentials"
	default:
		p.log.Error("localauth.login_form.failed", "err", err.Error())
		http.Error(w, "server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/login?error="+code, http.StatusFound)
}

func decodeJSONRequest(w http.ResponseWriter, r *http.Request, into any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON object")
		}
		return err
	}
	return nil
}

func safeLocalRedirect(target string) bool {
	if target == "" || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.Contains(target, `\`) {
		return false
	}
	u, err := url.ParseRequestURI(target)
	return err == nil && !u.IsAbs() && u.Host == ""
}

var errInvalidCredentials = errors.New("local-auth: invalid credentials")

// A valid encoded hash keeps unknown, disabled, and passwordless accounts on
// the same expensive verification path as a wrong password.
const dummyPasswordHash = "$argon2id$v=19$m=65536,t=2,p=2$00000000000000000000000000000000$0000000000000000000000000000000000000000000000000000000000000000"

type credentialAccount struct {
	userID int64
	factor factorState
}

func (p *Plugin) verifyCredentials(ctx context.Context, email, password string) (credentialAccount, error) {
	// Take capacity before looking up the account so overload behavior and timing
	// do not reveal whether the submitted email exists.
	if !startPasswordWork() {
		return credentialAccount{}, errPasswordWorkBusy
	}
	defer finishPasswordWork()

	email = strings.ToLower(strings.TrimSpace(email))
	var (
		userID       int64
		hash         sql.NullString
		factorUserID sql.NullInt64
		ciphertext   []byte
		lastUsedStep sql.NullInt64
		failures     sql.NullInt64
		blockedUntil sql.NullInt64
	)
	err := p.db.Read.QueryRowContext(ctx, `
		SELECT u.id, u.password_hash, t.user_id, t.secret_ciphertext, t.last_used_step,
		       t.failed_attempts, t.blocked_until
		FROM users u
		LEFT JOIN local_auth_totp t ON t.user_id = u.id
		WHERE u.email = ? AND u.disabled = 0`, email).
		Scan(&userID, &hash, &factorUserID, &ciphertext, &lastUsedStep, &failures, &blockedUntil)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return credentialAccount{}, err
	}
	encoded := dummyPasswordHash
	found := err == nil && hash.Valid
	if found {
		encoded = hash.String
	}
	if err := verifyPassword(encoded, password); err != nil || !found {
		return credentialAccount{}, errInvalidCredentials
	}
	if factorUserID.Valid != lastUsedStep.Valid {
		return credentialAccount{}, errors.New("local-auth: incomplete two-factor state")
	}
	return credentialAccount{
		userID: userID,
		factor: factorState{
			enabled: factorUserID.Valid, ciphertext: ciphertext, lastUsedStep: lastUsedStep.Int64,
			failedAttempts: int(failures.Int64), blockedUntil: blockedUntil.Int64,
		},
	}, nil
}

// PreparedSession holds a fresh opaque browser credential and the request
// metadata needed to persist its digest. Prepare it before entering a writer
// transaction; Cookie is safe to send only after that transaction commits.
type PreparedSession struct {
	cookie               http.Cookie
	digest               string
	createdAt, expiresAt int64
	userAgent, ip        string
}

// Cookie returns a copy so callers cannot mutate the prepared credential.
func (s *PreparedSession) Cookie() *http.Cookie {
	if s == nil {
		return nil
	}
	cookie := s.cookie
	return &cookie
}

// Rotate deletes every browser session for userID and inserts this replacement
// inside the caller's transaction. API tokens are intentionally untouched.
func (s *PreparedSession) Rotate(ctx context.Context, tx *sql.Tx, userID int64) (int64, error) {
	if s == nil {
		return 0, errors.New("local-auth: nil prepared session")
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	if err != nil {
		return 0, err
	}
	revoked, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := s.insert(ctx, tx, userID); err != nil {
		return 0, err
	}
	return revoked, nil
}

func (s *PreparedSession) insert(ctx context.Context, tx *sql.Tx, userID int64) error {
	// Password verification or an OIDC callback may have preceded a disable.
	result, err := tx.ExecContext(ctx, `
		INSERT INTO sessions(id, user_id, created_at, expires_at, last_seen_at, user_agent, ip)
		SELECT ?, id, ?, ?, ?, ?, ? FROM users WHERE id = ? AND disabled = 0
	`, s.digest, s.createdAt, s.expiresAt, s.createdAt, s.userAgent, s.ip, userID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errInvalidCredentials
	}
	return nil
}

// PrepareSession creates a normal browser credential without taking the writer.
func (p *Plugin) PrepareSession(r *http.Request) (*PreparedSession, error) {
	return p.prepareSession(r, SessionTTL)
}

func (p *Plugin) prepareSession(r *http.Request, ttl time.Duration) (*PreparedSession, error) {
	if r == nil || ttl <= 0 {
		return nil, errors.New("local-auth: session requires a request and positive lifetime")
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	sid := hex.EncodeToString(raw[:])
	now := time.Now()
	expires := now.Add(ttl)
	return &PreparedSession{
		cookie:    p.sessionCookie(sid, expires),
		digest:    digest(sid),
		createdAt: now.Unix(), expiresAt: expires.Unix(),
		userAgent: r.UserAgent(), ip: r.RemoteAddr,
	}, nil
}

// IssueSession creates a fresh session row and returns its centrally-built
// cookie. OIDC delegates here so every normal login uses identical attributes.
func (p *Plugin) IssueSession(ctx context.Context, userID int64, r *http.Request) (*http.Cookie, error) {
	return p.issueSession(ctx, userID, r, SessionTTL)
}

// IssueDemoSession uses the normal digest-backed session with the visitor TTL.
// Scratch identity and scopes are resolved from its reserved user row on reads.
func (p *Plugin) IssueDemoSession(w http.ResponseWriter, r *http.Request, userID int64, ttl time.Duration) error {
	if !p.demoMode || ttl <= 0 {
		return errors.New("demo session requires demo mode and a positive lifetime")
	}
	cookie, err := p.issueSession(r.Context(), userID, r, ttl)
	if err != nil {
		return err
	}
	http.SetCookie(w, cookie)
	return nil
}

func (p *Plugin) issueSession(ctx context.Context, userID int64, r *http.Request, ttl time.Duration) (*http.Cookie, error) {
	prepared, err := p.prepareSession(r, ttl)
	if err != nil {
		return nil, err
	}
	err = p.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM sessions WHERE expires_at <= ?", prepared.createdAt); err != nil {
			return err
		}
		return prepared.insert(ctx, tx, userID)
	})
	if err != nil {
		return nil, err
	}
	return prepared.Cookie(), nil
}

func (p *Plugin) sessionCookie(sid string, expires time.Time) http.Cookie {
	return http.Cookie{
		Name: CookieName, Value: sid, Path: "/",
		Expires: expires, HttpOnly: true,
		Secure: p.cookieSecure, SameSite: http.SameSiteLaxMode,
	}
}

func (p *Plugin) expiredSessionCookie() *http.Cookie {
	cookie := p.sessionCookie("", time.Unix(1, 0))
	cookie.MaxAge = -1
	return &cookie
}

// LogoutHandler revokes the active browser session and login-issued API token.
// It is idempotent so stale clients can always clear their cookie safely.
func (p *Plugin) LogoutHandler(w http.ResponseWriter, r *http.Request) {
	var sessionHash string
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		sessionHash = digest(c.Value)
	}
	principal := auth.FromContext(r.Context())
	err := p.db.WriteTx(r.Context(), func(tx *sql.Tx) error {
		if sessionHash != "" {
			if _, err := tx.ExecContext(r.Context(), "DELETE FROM sessions WHERE id = ?", sessionHash); err != nil {
				return err
			}
		}
		if principal != nil && principal.TokenID != 0 {
			if _, err := tx.ExecContext(r.Context(),
				"UPDATE api_tokens SET revoked_at = unixepoch() WHERE id = ? AND revoked_at IS NULL",
				principal.TokenID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		http.Error(w, "logout failed", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, p.expiredSessionCookie())
	if p.demoMode {
		http.SetCookie(w, &http.Cookie{
			Name: "suchi_demo_anon", Path: "/", MaxAge: -1,
			HttpOnly: true, Secure: p.cookieSecure, SameSite: http.SameSiteLaxMode,
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

var errTokenSystemUnavailable = errors.New("token system unavailable")

type preparedAPIToken struct {
	token, hashHex, name, scopes, source string
	createdAt                            int64
}

func prepareAPIToken(name, scopes, source string) (*preparedAPIToken, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(token))
	return &preparedAPIToken{
		token: token, hashHex: hex.EncodeToString(sum[:]),
		name: name, scopes: scopes, source: source, createdAt: time.Now().Unix(),
	}, nil
}

func (token *preparedAPIToken) insert(ctx context.Context, tx *sql.Tx, userID, systemID int64) (int64, error) {
	allowed, err := systems.CanEnter(ctx, tx, userID, systemID)
	if err != nil {
		return 0, err
	}
	if !allowed {
		return 0, errTokenSystemUnavailable
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO api_tokens(system_id, user_id, name, token_hash, scopes, created_at, source)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, systemID, userID, token.name, token.hashHex, token.scopes, token.createdAt, token.source)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// IssueAPIToken inserts one system-bound credential into the caller's writer
// transaction. Only the digest reaches disk; plaintext is returned once.
func (p *Plugin) IssueAPIToken(ctx context.Context, tx *sql.Tx, userID, systemID int64, name, scopes, source string) (string, int64, error) {
	if tx == nil {
		return "", 0, errors.New("token issuance requires a caller-owned transaction")
	}
	prepared, err := prepareAPIToken(name, scopes, source)
	if err != nil {
		return "", 0, err
	}
	id, err := prepared.insert(ctx, tx, userID, systemID)
	if err != nil {
		return "", 0, err
	}
	return prepared.token, id, nil
}

func constantTimeEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}
