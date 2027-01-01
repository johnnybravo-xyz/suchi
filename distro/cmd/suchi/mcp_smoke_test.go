// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/distro/app"
)

// Only the MCP transport is in memory. The adapter talks to a fresh Suchi
// archive over HTTP, including the production authentication and scope checks.
func TestMCPSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("starts the Suchi application")
	}
	ctx := t.Context()
	base := startMCPSmokeArchive(t)
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	request := func(method, path, body string, status int, out any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got %d, want %d", method, path, resp.StatusCode, status)
		}
		if out != nil {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	request("POST", "/api/login", `{"email":"dev@suchi.local","password":"devdevdev"}`, 204, nil)
	connect := func(scopes string, opts *mcp.ClientOptions) *mcp.ClientSession {
		t.Helper()
		var issued struct{ Token string }
		request("POST", "/api/tokens/", `{"scopes":"`+scopes+`"}`, 201, &issued)
		client := newSuchiClient(base, issued.Token)
		if err := client.ping(ctx); err != nil {
			t.Fatal(err)
		}
		session, err := localMCPSession(ctx, client.mcpServer(), opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	call := func(session *mcp.ClientSession, name string, args, out any) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		text := mcpResultText(t, result)
		if result.IsError || strings.Contains(text, "PRIVATE_OCR_MARKER") {
			t.Fatalf("%s returned an error or exposed OCR: %s", name, text)
		}
		if err := json.Unmarshal([]byte(text), out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	reader := connect("documents:read", nil)
	tools, err := reader.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		switch tool.Name {
		case "create_saved_view", "create_automation", "resolve_approval_task", "create_share_link", "revoke_share_link", "set_custom_field", "clear_custom_field", "edit_document_metadata":
			t.Fatalf("read token offered %s", tool.Name)
		}
	}
	type document struct {
		ID                      int64
		Title, Snippet, Content string
	}
	var hits struct{ Results []document }
	call(reader, "search_documents", map[string]string{"query": "needle"}, &hits)
	want := document{ID: 41, Title: "Receipt"}
	if len(hits.Results) != 1 || hits.Results[0] != want {
		t.Fatalf("expected one metadata-only hit: %+v", hits)
	}
	var doc document
	get := map[string]int64{"id": hits.Results[0].ID}
	call(reader, "get_document", get, &doc)
	if doc != want {
		t.Fatalf("expected metadata only: %+v", doc)
	}
	for _, filters := range []map[string]string{
		{"from": "2026-02-29"}, {"to": "2026-07"}, {"from": "2026-05-01", "to": "2026-04-30"}, {"role": "due,signed"},
	} {
		result, err := reader.CallTool(ctx, &mcp.CallToolParams{Name: "list_document_dates", Arguments: filters})
		if err != nil || !result.IsError || !strings.Contains(mcpResultText(t, result), "400") {
			t.Fatalf("invalid date filter %v: %+v, %v", filters, result, err)
		}
	}
	var coverage struct{ Unknown int }
	call(reader, "get_recurring_view", map[string]any{"query": "needle", "year": 2026, "basis": "start"}, &coverage)
	var views struct{ Results []json.RawMessage }
	call(reader, "list_saved_views", nil, &views)
	if coverage.Unknown != 1 || views.Results == nil || len(views.Results) != 0 {
		t.Fatalf("one-off coverage: %+v, views: %+v", coverage, views)
	}

	var confirmed atomic.Bool
	drafter := connect("documents:read,automations:draft", &mcp.ClientOptions{
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			if !strings.Contains(req.Params.Message, "disabled") || !strings.Contains(req.Params.Message, "Rename receipts") {
				return &mcp.ElicitResult{Action: "decline"}, nil
			}
			confirmed.Store(true)
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, nil
		},
	})
	triggers := []any{map[string]any{"type": 2, "filter_title_matching": "receipt"}}
	var preview struct{ Matches []document }
	call(drafter, "test_automation", map[string]any{"triggers": triggers}, &preview)
	if len(preview.Matches) != 1 || preview.Matches[0] != want {
		t.Fatalf("rule preview: %+v", preview)
	}
	var saved automationResult
	call(drafter, "create_automation", map[string]any{
		"name": "Rename receipts", "triggers": triggers,
		"actions": []any{map[string]any{"type": "assign_title", "params": map[string]string{"template": "Paid receipt"}}},
	}, &saved)
	var rules struct{ Results []automationResult }
	call(drafter, "list_automations", nil, &rules)
	if !confirmed.Load() || saved.ID <= 0 || saved.Enabled || len(rules.Results) != 1 || rules.Results[0].ID != saved.ID || rules.Results[0].Enabled {
		t.Fatalf("expected confirmed disabled rule: saved=%+v rules=%+v", saved, rules)
	}

	writer := connect("documents:read,documents:write", acceptMCPForm(t, "#41", "Receipt"))
	edit := func(action, value string) {
		t.Helper()
		var saved struct {
			DocumentID  int64 `json:"document_id"`
			Status, URL string
		}
		call(writer, "edit_document_metadata", editMetadataArgs{DocumentID: 41, Action: action, Value: value}, &saved)
		if saved.DocumentID != 41 || saved.Status != "updated" || saved.URL != base+"/app/#/doc/41" {
			t.Fatalf("%s: unexpected receipt %+v", action, saved)
		}
	}
	edit("refile", "22 Housing")
	edit("set_primary_sender", "Oak Street")
	edit("add_tag", "Rent paid")
	var filed struct {
		Title          string
		Owner          string `json:"title_owner"`
		Category       int    `json:"jd_category_code"`
		Tags           []string
		Correspondents []struct{ Name, Role string }
	}
	call(reader, "get_document", get, &filed)
	if filed.Category != 22 || strings.Join(filed.Tags, ",") != "keep,rent-paid" ||
		len(filed.Correspondents) != 2 || filed.Correspondents[0].Name != "Oak Street" || filed.Correspondents[1].Name != "Agent" ||
		filed.Correspondents[0].Role != "sender" || filed.Correspondents[1].Role != "sender" {
		t.Fatalf("filing lost existing metadata or selected the wrong target: %+v", filed)
	}
	edit("remove_tag", "Rent paid")
	edit("rename", "May rent receipt")
	call(reader, "get_document", get, &filed)
	if filed.Title != "May rent receipt" || filed.Owner != "human" || filed.Category != 22 || strings.Join(filed.Tags, ",") != "keep" {
		t.Fatalf("expected pinned title and only the selected tag removed: %+v", filed)
	}

	var tokens struct {
		Results []struct {
			ID     int64
			Scopes string
		}
	}
	request("GET", "/api/tokens/", "", 200, &tokens)
	for _, token := range tokens.Results {
		if token.Scopes == "documents:read" {
			request("DELETE", fmt.Sprintf("/api/tokens/%d", token.ID), "", 204, nil)
		}
	}
	result, err := reader.CallTool(ctx, &mcp.CallToolParams{Name: "get_document", Arguments: get})
	if err != nil || !result.IsError || !strings.Contains(mcpResultText(t, result), "401") {
		t.Fatalf("revoked session should fail authentication: %+v, %v", result, err)
	}
}

func startMCPSmokeArchive(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	opts := app.Options{
		Config: config.Config{PublicURL: "http://" + addr, ListenAddr: addr, DataDir: dir, DecryptKeyPath: filepath.Join(dir, "decrypt.key"), DevMode: true, BodyLimit: 1 << 20, OCRLanguages: []string{"eng"}},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Configure: func(s *app.Services) error {
			_, err := s.DB.ExecWrite(ctx, `INSERT INTO documents(system_id,id,owner_id,original_blob,original_size,title,content,jd_category_id,created_at,updated_at)
				VALUES(1,41,(SELECT id FROM users WHERE email='dev@suchi.local'),'fixture',0,'Receipt','needle PRIVATE_OCR_MARKER',
				(SELECT inbox_category_id FROM jd_systems WHERE id=1),0,0);
				INSERT INTO jd_areas(system_id,code_start,code_end,name,position) VALUES(1,20,29,'Home',1);
				INSERT INTO jd_categories(system_id,area_start,code,name) VALUES(1,20,22,'Housing');
				INSERT INTO tags(id,system_id,name,slug,created_at,updated_at) VALUES
					(71,1,'Keep','keep',0,0),(72,1,'Rent paid','rent-paid',0,0);
				INSERT INTO document_tags(document_id,tag_id) VALUES(41,71);
				INSERT INTO correspondents(id,system_id,name,slug,created_at,updated_at) VALUES
					(81,1,'Agent','agent',0,0),(82,1,'Oak Street','oak-street',0,0);
				INSERT INTO document_correspondents(document_id,correspondent_id,role) VALUES(41,81,'sender')`)
			return err
		},
	}
	done := make(chan error, 1)
	go func() { defer close(done); done <- app.Run(ctx, opts) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Error("Suchi did not stop")
		}
	})
	client := &http.Client{Timeout: time.Second}
	deadline := time.After(15 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("Suchi stopped during startup: %v", err)
		case <-deadline:
			t.Fatal("Suchi never became ready")
		case <-time.After(20 * time.Millisecond):
			resp, err := client.Get(opts.Config.PublicURL + "/readyz")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return opts.Config.PublicURL
				}
			}
		}
	}
}
