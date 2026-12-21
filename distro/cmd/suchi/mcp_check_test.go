// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPCheckScopes(t *testing.T) {
	for _, tc := range []struct {
		name, identity string
		want, absent   []string
	}{
		{"reader", `"role":"member","scopes":["documents:read"]`, []string{"search_documents", "list_approvals", "list_share_links", "Read-only"}, []string{"list_document_dates", "resolve_approval_task", "create_automation"}},
		{"member", `"role":"member","scopes":["documents:read","documents:write"],"capabilities":["archive_intelligence"]`, []string{"list_document_dates", "revoke_share_link", "resolve_approval_task", "edit_document_metadata"}, []string{"create_share_link", "create_automation"}},
		{"writer", `"role":"member","scopes":["documents:write"]`, []string{"create_saved_view"}, []string{"edit_document_metadata"}},
		{"drafter", `"role":"admin","scopes":["automations:draft"]`, []string{"create_automation", "complete_query"}, []string{"search_documents", "list_document_dates", "test_automation", "create_share_link", "edit_document_metadata"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/whoami" || r.Method != "GET" {
					t.Errorf("check accessed archive data: %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"system_name":"Household","system_code":"S02","build_version":"test-build","email":"private@example.test",`+tc.identity+`}`)
			}))
			defer api.Close()
			c := newSuchiClient(api.URL, "private-token")
			if err := c.ping(t.Context()); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			if err := c.checkMCP(t.Context(), c.mcpServer(), &out); err != nil {
				t.Fatal(err)
			}
			for _, part := range append(tc.want, "Household", "S02", "test-build") {
				if !strings.Contains(out.String(), part) {
					t.Errorf("missing %q: %s", part, &out)
				}
			}
			for _, part := range append(tc.absent, "private") {
				if strings.Contains(out.String(), part) {
					t.Errorf("unexpected %q: %s", part, &out)
				}
			}
		})
	}
}

func TestMCPStaleApprovalNeedsFreshReview(t *testing.T) {
	err := safeAPIResponseError("POST", "/api/tasks/7/resolve", 409, []byte(`{"code":"stale_proposal","error":"private"}`))
	if got := err.Error(); !strings.Contains(got, "fresh suggestion") || strings.Contains(got, "private") {
		t.Fatalf("expected a safe recovery step for a superseded decision: %s", got)
	}
}

func TestMCPRecoveryHintsAreSafe(t *testing.T) {
	for _, tc := range []struct{ body, hint string }{
		{`{"code":"bad_query","filter":"tag","position":0,"suggestions":["private"]}`, "tag at byte 0"},
		{`{"code":"bad_query","filter":"private","error":"private"}`, "complete_query"},
		{`{"code":"insufficient_scope","error":"private"}`, "mcp --check"},
		{`{"code":"bad_value","error":"private"}`, "list_custom_fields"},
	} {
		got := safeAPIResponseError("GET", "/api/search/?q=private", 400, []byte(tc.body)).Error()
		if !strings.Contains(got, tc.hint) || strings.Contains(got, "private") {
			t.Errorf("want safe hint %q, got %s", tc.hint, got)
		}
	}
}
