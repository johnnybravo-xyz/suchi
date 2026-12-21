// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/api"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/httpx"
	"github.com/johnnybravo-xyz/suchi/core/jd"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
	localauth "github.com/johnnybravo-xyz/suchi/plugins/local-auth"
)

func TestTokenPolicyProtectsDocumentAndAccountHandlers(t *testing.T) {
	ctx := t.Context()
	log := testLogger()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	migs, err := db.LoadMigrations(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, d, migs, log); err != nil {
		t.Fatal(err)
	}
	if err := jd.ApplyPreset(ctx, d, log, "household", jd.ApplyPresetOpts{SystemID: 1}); err != nil {
		t.Fatal(err)
	}
	_, err = d.ExecWrite(ctx, `
		INSERT INTO users(id,email,display_name,role,created_at,updated_at) VALUES
		(1,'admin@example.test','Admin','admin',0,0),(2,'member@example.test','Member','member',0,0),(3,'reader@example.test','Reader','member',0,0);
		INSERT INTO documents(system_id,id,owner_id,original_blob,original_size,title,content,jd_category_id,created_at,updated_at)
		VALUES(1,1,2,'fixture',0,'Private fixture','PRIVATE_OCR_MARKER',(SELECT id FROM jd_categories WHERE system_id=1 LIMIT 1),0,0);
		INSERT INTO api_tokens(system_id,id,user_id,name,token_hash,scopes,created_at)
		VALUES(1,2,2,'member-device','fixture-token-hash','documents:read',0);
		INSERT INTO tags(system_id,id,name,slug,created_at,updated_at)
		VALUES(1,99,'Delete by session','delete-by-session',0,0)`)
	if err != nil {
		t.Fatal(err)
	}
	local, err := localauth.New(ctx, d, log, false, false)
	if err != nil {
		t.Fatal(err)
	}
	s := &api.Server{DB: d, Log: log, Authz: authz.ACLAuthorizer{DB: d}, PasswordHasher: localauth.HashPassword, TokenIssuer: local.IssueAPIToken}
	mux := http.NewServeMux()
	s.Register(mux)
	mux.HandleFunc("POST /oidc/email-change", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/account/two-factor", local.GetTwoFactorStatus)
	mux.HandleFunc("POST /api/admin/users/{id}/two-factor/reset", local.AdminResetTwoFactor)
	handler := buildHTTPHandler(mux, &config.Config{BodyLimit: 1024}, &auth.Chain{}, "", nil, httpx.NewMetrics(), log)
	for _, tc := range []struct {
		name, method, path, body, scope, role, kind string
		userID                                      int64
		want                                        int
	}{
		{name: "events cannot read OCR", method: "GET", path: "/api/documents/1", scope: auth.ScopeEventsRead, role: "member", kind: "token", userID: 2, want: 403},
		{name: "read scope can read owned OCR", method: "GET", path: "/api/documents/1", scope: auth.ScopeDocumentsRead, role: "member", kind: "token", userID: 2, want: 200},
		{name: "read token can list filing systems", method: "GET", path: "/api/jd/systems", scope: auth.ScopeDocumentsRead, role: "member", kind: "token", userID: 2, want: 200},
		{name: "events token cannot list filing systems", method: "GET", path: "/api/jd/systems", scope: auth.ScopeEventsRead, role: "member", kind: "token", userID: 2, want: 403},
		{name: "read token reaches address validation", method: "GET", path: "/api/jd/resolve?address=invalid", scope: auth.ScopeDocumentsRead, role: "member", kind: "token", userID: 2, want: 400},
		{name: "admin read token cannot manage membership", method: "GET", path: "/api/admin/jd/systems/S01/members", scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin token cannot pause processing", method: "PUT", path: "/api/processing/", body: `{"paused":true}`, scope: auth.ScopeDocumentsWrite, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin draft token lists rules", method: "GET", path: "/api/automations/", scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 200},
		{name: "draft token sees builder vocabulary", method: "GET", path: "/api/automations/schema", scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 200},
		{name: "demoted draft owner cannot use schema", method: "GET", path: "/api/automations/schema", scope: auth.ScopeAutomationsDraft, role: "member", kind: "token", userID: 2, want: 403},
		{name: "draft token describes rule without documents", method: "POST", path: "/api/automations/describe", body: `{"triggers":[{"type":2}],"actions":[{"type":"assign_tags","params":{"tag_ids":[99]}}]}`, scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 200},
		{name: "reader cannot describe rules", method: "POST", path: "/api/automations/describe", body: `{}`, scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "draft alone cannot test on documents", method: "POST", path: "/api/automations/test", body: `{"triggers":[{"type":2}]}`, scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "reader alone cannot test rules", method: "POST", path: "/api/automations/test", body: `{"triggers":[{"type":2}]}`, scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin draft token looks up metadata", method: "GET", path: "/api/autocomplete/?q=jd:1", scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 200},
		{name: "draft token cannot read documents", method: "GET", path: "/api/documents/1", scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "member token cannot list rules", method: "GET", path: "/api/automations/", scope: auth.ScopeAutomationsDraft, role: "member", kind: "token", userID: 2, want: 403},
		{name: "member cannot mint draft token", method: "POST", path: "/api/tokens/", body: `{"scopes":"documents:read,automations:draft"}`, role: "member", kind: "user", userID: 2, want: 403},
		{name: "admin read token cannot list rules", method: "GET", path: "/api/automations/", scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin write token cannot create rules", method: "POST", path: "/api/automations/", body: `{}`, scope: auth.ScopeDocumentsWrite, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "draft token cannot enable on creation", method: "POST", path: "/api/automations/", body: `{"enabled":true}`, scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "draft token cannot activate", method: "PATCH", path: "/api/automations/1", body: `{"enabled":true}`, scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "draft token cannot delete", method: "DELETE", path: "/api/automations/1", scope: auth.ScopeAutomationsDraft, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "scope does not replace document ACL", method: "GET", path: "/api/documents/1", scope: auth.ScopeDocumentsRead, role: "member", kind: "token", userID: 3, want: 404},
		{name: "admin read token cannot create account", method: "POST", path: "/api/admin/users", body: `{"email":"blocked@example.test","password":"test-password-123","role":"admin"}`, scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin session can create account", method: "POST", path: "/api/admin/users", body: `{"email":"allowed@example.test","password":"test-password-123","role":"admin"}`, role: "admin", kind: "user", userID: 1, want: 201},
		{name: "admin token cannot list credentials", method: "GET", path: "/api/tokens/", scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin token cannot revoke member credential", method: "DELETE", path: "/api/tokens/2", scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "token cannot delegate itself", method: "POST", path: "/api/tokens/", body: `{"name":"blocked-token","scopes":"documents:read"}`, scope: auth.ScopeDocumentsRead, role: "member", kind: "token", userID: 2, want: 403},
		{name: "token cannot change account email", method: "POST", path: "/api/users/me/email", body: `{"email":"changed@example.test","current_password":"secret"}`, scope: auth.ScopeDocumentsWrite, role: "member", kind: "token", userID: 2, want: 403},
		{name: "token cannot inspect two-factor state", method: "GET", path: "/api/account/two-factor", scope: auth.ScopeDocumentsRead, role: "member", kind: "token", userID: 2, want: 403},
		{name: "admin token cannot reset two-factor", method: "POST", path: "/api/admin/users/2/two-factor/reset", body: `{}`, scope: auth.ScopeDocumentsWrite, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "token cannot start OIDC email synchronization", method: "POST", path: "/oidc/email-change", scope: auth.ScopeDocumentsWrite, role: "member", kind: "token", userID: 2, want: 403},
		{name: "member session can start OIDC email synchronization", method: "POST", path: "/oidc/email-change", role: "member", kind: "user", userID: 2, want: 204},
		{name: "scratch cannot mint credentials", method: "POST", path: "/api/tokens/", body: `{"name":"blocked-token","scopes":"documents:read"}`, scope: auth.ScopeDocumentsRead, role: "member", kind: "demo-scratch", userID: 2, want: 403},
		{name: "member session can mint credential", method: "POST", path: "/api/tokens/", body: `{"name":"allowed-token","scopes":"documents:read"}`, role: "member", kind: "user", userID: 2, want: 201},
		{name: "admin session can list credentials", method: "GET", path: "/api/tokens/", role: "admin", kind: "user", userID: 1, want: 200},
		{name: "admin session can revoke member credential", method: "DELETE", path: "/api/tokens/2", role: "admin", kind: "user", userID: 1, want: 204},
		{name: "admin token cannot preview taxonomy", method: "POST", path: "/api/admin/taxonomy/import", body: `{"content":"invalid","format":"toml"}`, scope: auth.ScopeDocumentsWrite, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin write token cannot delete tag catalog", method: "DELETE", path: "/api/tags/", body: `{"ids":[99]}`, scope: auth.ScopeDocumentsWrite, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "admin session can delete tag catalog", method: "DELETE", path: "/api/tags/", body: `{"ids":[99]}`, role: "admin", kind: "user", userID: 1, want: 204},
		{name: "admin token cannot export taxonomy", method: "GET", path: "/api/admin/taxonomy/export", scope: auth.ScopeDocumentsRead, role: "admin", kind: "token", userID: 1, want: 403},
		{name: "scratch cannot import taxonomy", method: "POST", path: "/api/admin/taxonomy/import", body: `{"content":"invalid","format":"toml"}`, role: "admin", kind: "demo-scratch", userID: 2, want: 403},
		{name: "member cannot import taxonomy", method: "POST", path: "/api/admin/taxonomy/import", body: `{"content":"invalid","format":"toml"}`, role: "member", kind: "user", userID: 2, want: 403},
		{name: "admin session validates taxonomy", method: "POST", path: "/api/admin/taxonomy/import", body: `{"content":"invalid","format":"toml"}`, role: "admin", kind: "user", userID: 1, want: 400},
		{name: "admin session exports taxonomy", method: "GET", path: "/api/admin/taxonomy/export", role: "admin", kind: "user", userID: 1, want: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(auth.WithPrincipal(ctx, &pluginapi.Principal{Kind: tc.kind, Role: tc.role, UserID: tc.userID, Scopes: []string{tc.scope}}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.path == "/api/documents/1" && strings.Contains(rec.Body.String(), "PRIVATE_OCR_MARKER") != (tc.want == 200) {
				t.Fatalf("unexpected OCR visibility: %s", rec.Body.String())
			}
		})
	}
	var blocked, allowed int
	if err := d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE email='blocked@example.test'`).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if err := d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE email='allowed@example.test'`).Scan(&allowed); err != nil {
		t.Fatal(err)
	}
	if blocked != 0 || allowed != 1 {
		t.Fatalf("persisted accounts: blocked=%d allowed=%d", blocked, allowed)
	}
	if err := d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE name='blocked-token'`).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if err := d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE name='allowed-token'`).Scan(&allowed); err != nil {
		t.Fatal(err)
	}
	if blocked != 0 || allowed != 1 {
		t.Fatalf("persisted tokens: blocked=%d allowed=%d", blocked, allowed)
	}
	var survivingTags int
	if err := d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM tags WHERE id=99`).Scan(&survivingTags); err != nil || survivingTags != 0 {
		t.Fatalf("tag after session delete=%d err=%v", survivingTags, err)
	}
}

func TestScratchBrowserEntriesKeepAPIRestrictions(t *testing.T) {
	mux := http.NewServeMux()
	public := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	for _, pattern := range []string{"GET /app/", "GET /app", "GET /{$}", "GET /login", "GET /api/admin/users"} {
		mux.HandleFunc(pattern, public)
	}
	h := httpx.EnforceTokenScopes(tokenScopeResolver(mux))(mux)
	for _, path := range []string{"/", "/app", "/app/", "/app/assets/index.js", "/login", "/api/admin/users", "/unknown"} {
		r := httptest.NewRequest("GET", path, nil)
		r = r.WithContext(auth.WithPrincipal(r.Context(), &pluginapi.Principal{Kind: "demo-scratch", Role: "member"}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		want := http.StatusNoContent
		if path == "/api/admin/users" || path == "/unknown" {
			want = http.StatusForbidden
		}
		if w.Code != want {
			t.Errorf("%s status=%d want=%d", path, w.Code, want)
		}
	}
}

func TestTokenPolicyRoutingBoundaries(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/documents/{id}/decrypt", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, pattern := range []string{"GET /api/handshake", "GET /api/documents/", "POST /api/documents/hash-lookup", "PUT /api/device-folders", "GET /api/watched-folders", "GET /api/documents/{id}/download", "PATCH /api/documents/{id}", "GET /api/events/", "GET /api/future-secret", "GET /debug/pprof/", "POST /api/tokens/", "POST /api/chat", "POST /api/approvals/definitions", "POST /api/admin/settings/llm/subscriptions/{provider}/{action}", "GET /api/admin/settings/llm/subscriptions/{provider}/models"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	}
	mux.Handle("GET /metrics", requireOperationalAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	handler := buildHTTPHandler(mux, &config.Config{BodyLimit: 1024}, &auth.Chain{}, "", nil, httpx.NewMetrics(), testLogger())
	for _, tc := range []struct {
		name, method, path, scope, role, kind string
		want                                  int
	}{
		{"handshake has no scope", "GET", "/api/handshake", "", "member", "token", 204},
		{"slashless collection", "GET", "/api/documents", auth.ScopeDocumentsRead, "member", "token", 204},
		{"HEAD read scope", "HEAD", "/api/documents/", auth.ScopeDocumentsRead, "member", "token", 204},
		{"HEAD still needs scope", "HEAD", "/api/documents/", auth.ScopeEventsRead, "member", "token", 403},
		{"no implicit read from write", "GET", "/api/documents/", auth.ScopeDocumentsWrite, "member", "token", 403},
		{"read cannot write", "PATCH", "/api/documents/1", auth.ScopeDocumentsRead, "admin", "token", 403},
		{"write can write", "PATCH", "/api/documents/1", auth.ScopeDocumentsWrite, "member", "token", 204},
		{"document decryption write compatibility", "POST", "/api/documents/1/decrypt", auth.ScopeDocumentsWrite, "member", "token", 204},
		{"hash lookup reads documents", "POST", "/api/documents/hash-lookup", auth.ScopeDocumentsRead, "member", "token", 204},
		{"device folders need write", "PUT", "/api/device-folders", auth.ScopeDocumentsWrite, "member", "token", 204},
		{"device folders deny read token", "PUT", "/api/device-folders", auth.ScopeDocumentsRead, "member", "token", 403},
		{"watched folders session only", "GET", "/api/watched-folders", auth.ScopeDocumentsRead, "member", "token", 403},
		{"hash lookup denies events token", "POST", "/api/documents/hash-lookup", auth.ScopeEventsRead, "member", "token", 403},
		{"document decryption requires write", "POST", "/api/documents/1/decrypt", auth.ScopeDocumentsRead, "member", "token", 403},
		{"events scope", "GET", "/api/events", auth.ScopeEventsRead, "member", "token", 204},
		{"unknown handler fails closed", "GET", "/api/future-secret", auth.ScopeDocumentsRead, "admin", "token", 403},
		{"subtree cannot inherit scope", "GET", "/api/documents/1/unknown", auth.ScopeDocumentsRead, "admin", "token", 403},
		{"raw originals session only", "GET", "/api/documents/1/download?raw=1", auth.ScopeDocumentsRead, "admin", "token", 403},
		{"profiling session only", "GET", "/debug/pprof/", auth.ScopeDocumentsRead, "admin", "token", 403},
		{"metrics admin token compatibility", "GET", "/metrics", auth.ScopeEventsRead, "admin", "token", 204},
		{"metrics remains admin only", "GET", "/metrics", auth.ScopeEventsRead, "member", "token", 403},
		{"Subscription catalog session only", "GET", "/api/admin/settings/llm/subscriptions/openai_chatgpt/models", auth.ScopeDocumentsRead, "admin", "token", 403},
		{"Subscription login session only", "POST", "/api/admin/settings/llm/subscriptions/openai_chatgpt/start", auth.ScopeDocumentsWrite, "admin", "token", 403},
		{"token management session only", "POST", "/api/tokens/", auth.ScopeDocumentsRead, "member", "token", 403},
		{"chat reads documents", "POST", "/api/chat", auth.ScopeDocumentsRead, "member", "token", 204},
		{"chat denies events token", "POST", "/api/chat", auth.ScopeEventsRead, "member", "token", 403},
		{"approval registration write compatibility", "POST", "/api/approvals/definitions", auth.ScopeDocumentsWrite, "admin", "token", 204},
		{"scratch tokens constrained", "GET", "/api/future-secret", auth.ScopeDocumentsRead, "admin", "demo-scratch", 403},
		{"browser role checks left to handler", "GET", "/api/future-secret", "", "admin", "user", 204},
		{"demo visitor left to demo policy", "GET", "/api/documents/", "", "member", "demo-anon", 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{Kind: tc.kind, Role: tc.role, Scopes: []string{tc.scope}}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
