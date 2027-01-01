// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johnnybravo-xyz/suchi/core/automations"
)

type failingMCPTransport struct{}

func (failingMCPTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("private-transport-detail")
}

func TestSuchiClientRedactsTransportFailures(t *testing.T) {
	client := newSuchiClient("https://suchi.example", "private-token")
	client.http.Transport = failingMCPTransport{}
	_, err := client.do(context.Background(), "GET", "/api/search/?q=private-query", nil)
	if err == nil || err.Error() != "suchi GET /api/search/: request failed" {
		t.Fatalf("transport error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.do(ctx, "GET", "/api/search/?q=private-query", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request error = %v", err)
	}
}

func TestSuchiClientRejectsRedirectWithoutForwardingToken(t *testing.T) {
	const token = "private-token-value"
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("redirect target received Authorization %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"unexpected":true}`))
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Token "+token {
			t.Errorf("origin Authorization = %q", got)
		}
		http.Redirect(w, r, target.URL+"/leak", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(origin.Close)

	client := newSuchiClient(origin.URL, token)
	_, err := client.do(context.Background(), "GET", "/api/search/?q=private-query", nil)
	if err == nil {
		t.Fatal("redirect response unexpectedly succeeded")
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d request(s)", got)
	}
	for _, private := range []string{token, "private-query", target.URL} {
		if strings.Contains(err.Error(), private) {
			t.Fatalf("redirect error exposed %q: %v", private, err)
		}
	}
	if !strings.Contains(err.Error(), "307") {
		t.Fatalf("redirect error = %v, want status 307", err)
	}
}

func TestSuchiClientRequiresBoundedJSON(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		wantError   string
	}{
		{
			name:        "wrong content type",
			contentType: "text/html",
			body:        `{"ok":true}`,
			wantError:   "non-JSON response",
		},
		{
			name:        "malformed JSON",
			contentType: "application/json",
			body:        `{"ok":`,
			wantError:   "malformed JSON",
		},
		{
			name:        "oversized body",
			contentType: "application/json",
			body:        strings.Repeat("x", maxMCPResponseBytes+1),
			wantError:   "exceeds 8 MiB",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", test.contentType)
				_, _ = w.Write([]byte(test.body))
			}))
			t.Cleanup(server.Close)

			_, err := newSuchiClient(server.URL, "token").do(
				context.Background(),
				"GET",
				"/api/whoami",
				nil,
			)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %v, want %q", err, test.wantError)
			}
		})
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)
	body, err := newSuchiClient(server.URL, "token").do(
		context.Background(),
		"GET",
		"/api/whoami",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"ok":true}` {
		t.Fatalf("body = %q", got)
	}
}

func TestSuchiClientSeparatesJSONAndNoContentResponses(t *testing.T) {
	t.Run("JSON request rejects no content", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(server.Close)
		if err := newSuchiClient(server.URL, "token").ping(context.Background()); err == nil ||
			!strings.Contains(err.Error(), "unexpected 204 No Content") {
			t.Fatalf("ping error = %v", err)
		}
	})

	t.Run("no-content write rejects JSON success", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		t.Cleanup(server.Close)
		err := newSuchiClient(server.URL, "token").doNoContent(
			context.Background(), http.MethodPut, "/api/documents/41/custom_fields/7", strings.NewReader(`{"value":12}`),
		)
		if err == nil || !strings.Contains(err.Error(), "did not return 204 No Content") {
			t.Fatalf("write error = %v", err)
		}
	})
}

func TestSafeAPIResponseErrorRedactsRequestAndBody(t *testing.T) {
	err := safeAPIResponseError(
		"GET",
		"/api/search/?q=private-query",
		http.StatusBadRequest,
		[]byte(`{"code":"bad_request","error":"private-response"}`),
	)
	if got, want := err.Error(), "suchi GET /api/search/: 400 (bad_request)"; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	for _, private := range []string{"private-query", "private-response"} {
		if strings.Contains(err.Error(), private) {
			t.Fatalf("error exposed %q: %v", private, err)
		}
	}
}

type recordedMCPRequest struct {
	method string
	path   string
	body   string
}

// connectMCPTestSession serves every registered tool over an in-memory MCP
// transport, backed by a fake Suchi API that records each request.
func connectMCPTestSession(t *testing.T, opts *mcp.ClientOptions, handler http.HandlerFunc) (*mcp.ClientSession, *[]recordedMCPRequest) {
	t.Helper()
	var requests []recordedMCPRequest
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, recordedMCPRequest{method: r.Method, path: r.URL.RequestURI(), body: string(body)})
		handler(w, r)
	}))
	t.Cleanup(api.Close)

	target := newSuchiClient(api.URL, "token")
	target.canRead, target.canWrite, target.canDraft = true, true, true
	target.canDates, target.canShare = true, true
	target.systemCode = "S02"
	session, err := localMCPSession(t.Context(), target.mcpServer(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, &requests
}

func mcpResultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) != 1 {
		t.Fatalf("content blocks = %d", len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content = %T", result.Content[0])
	}
	return text.Text
}

func acceptMCPForm(t *testing.T, want ...string) *mcp.ClientOptions {
	t.Helper()
	return &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		for _, part := range want {
			if !strings.Contains(req.Params.Message, part) {
				t.Errorf("confirmation omitted %q: %s", part, req.Params.Message)
			}
		}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, nil
	}}
}

func TestMCPResolveApprovalTask(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{http.StatusNoContent, `{"status":"resolved"}`},
		{http.StatusConflict, "409 (already_resolved)"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			session, requests := connectMCPTestSession(t, acceptMCPForm(t, "reject", "Receipt", "17", "Rent"), func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"approval_tasks":[{"id":16,"prompt":"Other decision"},{"id":17,"approval_name":"document-change","doc_id":42,"doc_title":"Receipt","prompt":"Apply change?","choices":["apply","reject"],"vars":{"field":"title","current_value":"Receipt","proposed_value":"Rent"}}]}`)
					return
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusConflict {
					_, _ = io.WriteString(w, `{"code":"already_resolved"}`)
				}
			})
			got, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "resolve_approval_task", Arguments: map[string]any{"task_id": 17, "choice": "reject"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got.IsError != (tc.status == http.StatusConflict) || !strings.Contains(mcpResultText(t, got), tc.want) {
				t.Fatalf("unexpected tool result: %+v", got)
			}
			want := recordedMCPRequest{method: "POST", path: "/api/approvals/tasks/17/resolve", body: `{"choice":"reject"}`}
			if len(*requests) != 2 || (*requests)[0].path != "/api/tasks/?include=approvals&task_id=17" || (*requests)[1] != want {
				t.Fatalf("expected one preview and decision: got %+v", *requests)
			}
		})
	}
}

func TestMCPRecurringViewDoesNotSave(t *testing.T) {
	const query = `sender:"HDFC Bank" tag:"Savings & current"`
	session, requests := connectMCPTestSession(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/documents/coverage" || r.URL.Query().Get("q") != query || r.URL.Query().Get("start_month") != "1" {
			t.Errorf("unexpected one-time check: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"months":[1,0,1,0,0,0,0,0,0,0,0,0],"unknown":2}`)
	})
	for _, tc := range []struct {
		query string
		id    int
		valid bool
	}{
		{query, 0, true},
		{query, 1, false},
		{" ", 0, false},
		{"", -1, false},
	} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "get_recurring_view", Arguments: map[string]any{"query": tc.query, "view_id": tc.id, "year": 2026, "basis": "start"},
		})
		if err != nil || result.IsError == tc.valid {
			t.Fatalf("%+v: result = %+v, err = %v", tc, result, err)
		}
		if tc.valid && !strings.Contains(mcpResultText(t, result), `"unknown":2`) {
			t.Fatal("missing unknown-date count")
		}
	}
	if len(*requests) != 1 {
		t.Fatalf("ambiguous or empty scope reached the API: %+v", *requests)
	}
}

func TestMCPRecurringViewRequiresMatchingStartMonth(t *testing.T) {
	session, _ := connectMCPTestSession(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("month") {
			_, _ = io.WriteString(w, `{"start_month":1,"results":[],"has_more":false}`)
			return
		}
		_, _ = io.WriteString(w, `{"months":[1,0,0,0,0,0,0,0,0,0,0,0],"unknown":0}`)
	})
	for _, args := range []map[string]any{
		{"query": "invoice", "year": 2026, "basis": "issued", "start_month": 4},
		{"view_id": 12, "year": 2026, "basis": "issued", "start_month": 4, "month": "3"},
	} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_recurring_view", Arguments: args})
		if err != nil || !result.IsError || !strings.Contains(mcpResultText(t, result), "start_month") {
			t.Fatalf("%+v: result = %+v, err = %v", args, result, err)
		}
	}
}

func TestMCPViewNeedsConfirmation(t *testing.T) {
	const query = `sender:"HDFC Bank" tag:"Bank statement"`
	for _, tc := range []struct {
		name   string
		answer *mcp.ElicitResult
		save   bool
	}{
		{"unsupported", nil, false},
		{"cancelled", &mcp.ElicitResult{Action: "cancel"}, false},
		{"declined", &mcp.ElicitResult{Action: "decline"}, false},
		{"unchecked", &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": false}}, false},
		{"confirmed", &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts mcp.ClientOptions
			if tc.answer != nil {
				opts.ElicitationHandler = func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					for _, field := range []string{"Statements", "HDFC Bank", "Bank statement", "2025-12", "2026-02", "start"} {
						if !strings.Contains(r.Params.Message, field) {
							t.Errorf("confirmation omitted %q: %s", field, r.Params.Message)
						}
					}
					return tc.answer, nil
				}
			}
			session, requests := connectMCPTestSession(t, &opts, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":42}`)
			})
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
				Name: "create_saved_view", Arguments: map[string]any{
					"name": "Statements", "query": query,
					"recurring": map[string]string{"from": "2025-12", "to": "2026-02", "basis": "start"},
				},
			})
			if err != nil || result.IsError == tc.save {
				t.Fatalf("create_saved_view = %+v, %v", result, err)
			}
			if !tc.save {
				if len(*requests) != 0 {
					t.Fatal("unconfirmed proposal reached Suchi")
				}
				return
			}
			if len(*requests) != 1 || (*requests)[0].method != "POST" || (*requests)[0].path != "/api/saved_views/" {
				t.Fatalf("expected one saved View: %+v", *requests)
			}
			var view struct {
				Shared bool   `json:"shared"`
				Filter string `json:"filter_json"`
			}
			var filter struct {
				Query    string `json:"q"`
				Coverage struct{ From, To, Basis string }
			}
			if json.Unmarshal([]byte((*requests)[0].body), &view) != nil || view.Shared || json.Unmarshal([]byte(view.Filter), &filter) != nil ||
				filter.Query != query || filter.Coverage.From != "2025-12" || filter.Coverage.To != "2026-02" || filter.Coverage.Basis != "start" {
				t.Fatalf("did not save the approved private filter: %+v", view)
			}
			var link struct {
				URL    string
				Filter string `json:"filter_json"`
			}
			if json.Unmarshal([]byte(mcpResultText(t, result)), &link) != nil || !strings.Contains(link.Filter, `"recurring":`) || strings.Contains(link.Filter, `"coverage":`) {
				t.Fatalf("unexpected MCP filter: %s", link.Filter)
			}
			if !strings.HasSuffix(link.URL, "/app/#/views?recurring=42&system=S02") {
				t.Fatalf("wrong filing system in link: %s", link.URL)
			}
		})
	}
}

func TestMCPAutomationDraft(t *testing.T) {
	const rule = `{"id":12,"name":"Bank statements","enabled":false}`
	var accept bool
	opts := &mcp.ClientOptions{
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			for _, field := range []string{"disabled", "Bank statements", "HDFC Bank", "Add tags", "Monthly statement"} {
				if !strings.Contains(req.Params.Message, field) {
					t.Errorf("confirmation omitted %q: %s", field, req.Params.Message)
				}
			}
			if !accept {
				return &mcp.ElicitResult{Action: "decline"}, nil
			}
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, nil
		},
	}
	session, requests := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET":
			_, _ = io.WriteString(w, `{"count":1,"results":[`+rule+`]}`)
		case r.URL.Path == "/api/automations/describe":
			_, _ = io.WriteString(w, `{"description":"When the sender is HDFC Bank\n1. Add tags Monthly statement"}`)
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, rule)
		}
	})
	params := &mcp.CallToolParams{
		Name: "create_automation", Arguments: map[string]any{
			"name":     "Bank statements",
			"triggers": []any{map[string]any{"type": 2, "filter_has_correspondent": 42}},
			"actions":  []any{map[string]any{"type": "assign_tags", "params": map[string]any{"tag_ids": []int{73}}}},
		},
	}
	result, err := session.CallTool(t.Context(), params)
	if err != nil || !result.IsError || len(*requests) != 1 || (*requests)[0].path != "/api/automations/describe" {
		t.Fatalf("declined draft should only be described: %+v, %v", *requests, err)
	}
	accept = true
	result, err = session.CallTool(t.Context(), params)
	var savedRule automationResult
	if err != nil || result.IsError || json.Unmarshal([]byte(mcpResultText(t, result)), &savedRule) != nil ||
		savedRule.Duplicate || savedRule.Enabled || savedRule.ID != 12 || !strings.HasSuffix(savedRule.URL, "/app/#/automations?edit=12&system=S02") {
		t.Fatalf("save: %+v, %v", result, err)
	}
	if len(*requests) != 3 || (*requests)[1].path != "/api/automations/describe" || (*requests)[1].body != (*requests)[2].body {
		t.Fatalf("expected one write of the exact proposal: %+v", *requests)
	}
	post := (*requests)[2]
	saved := automations.Automation{Enabled: true}
	if post.method != "POST" || post.path != "/api/automations/" || json.Unmarshal([]byte(post.body), &saved) != nil ||
		saved.Enabled || len(saved.Triggers) != 1 || saved.Triggers[0].FilterCorrID != 42 ||
		len(saved.Actions) != 1 || saved.Actions[0].Kind != "assign_tags" || !strings.Contains(post.body, "73") {
		t.Fatalf("unexpected draft: %+v", post)
	}
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_automations"})
	if err != nil || result.IsError || !strings.Contains(mcpResultText(t, result), rule) ||
		len(*requests) != 4 || (*requests)[3].path != "/api/automations/" || (*requests)[3].method != "GET" {
		t.Fatalf("list: %+v, %v", result, err)
	}
}

func TestMCPAutomationDuplicateOpensExistingRule(t *testing.T) {
	opts := &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, nil
		},
	}
	session, requests := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/automations/describe" {
			_, _ = io.WriteString(w, `{"description":"When a new document has been read\n1. Add tags Statements"}`)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"code":"duplicate_rule","error":"private message","match":{"id":55,"name":"Already filed","enabled":true,"url":"https://untrusted.test","notes":"private"}}`)
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "create_automation", Arguments: map[string]any{
		"name": "Statements", "triggers": []any{map[string]int{"type": 2}},
		"actions": []any{map[string]any{"type": "assign_tags", "params": map[string]any{"tag_ids": []int{13}}}},
	}})
	if err != nil || result.IsError || len(*requests) != 2 {
		t.Fatalf("duplicate: %+v, %v; calls=%+v", result, err, *requests)
	}
	text := mcpResultText(t, result)
	var match automationResult
	if json.Unmarshal([]byte(text), &match) != nil || !match.Duplicate || !match.Enabled || match.Name != "Already filed" ||
		!strings.HasSuffix(match.URL, "/app/#/automations?edit=55&system=S02") || strings.Contains(text, "untrusted") || strings.Contains(text, "private") {
		t.Fatalf("wrong existing rule or leaked error: %s", text)
	}
}

func TestMCPAutomationDiscoveryAndTestAreReadOnly(t *testing.T) {
	session, calls := connectMCPTestSession(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/automations/schema":
			_, _ = io.WriteString(w, `{"triggers":[{"type":"document_added","code":2}],"actions":[{"kind":"assign_title"}]}`)
		case "POST /api/automations/test":
			_, _ = io.WriteString(w, `{"checked":5,"matches":[{"id":42,"title":"Rent receipt"}],"untestable":1}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})
	got, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_automation_schema"})
	if err != nil || got.IsError || !strings.Contains(mcpResultText(t, got), "assign_title") {
		t.Fatalf("schema: %+v, %v", got, err)
	}
	got, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "test_automation", Arguments: map[string]any{
		"triggers": []any{map[string]any{"type": 2, "filter_title_matching": "receipt"}, map[string]int{"type": 1}},
	}})
	if err != nil || got.IsError || !strings.Contains(mcpResultText(t, got), `"untestable":1`) ||
		!strings.Contains(mcpResultText(t, got), "Rent receipt") || len(*calls) != 2 || !strings.Contains((*calls)[1].body, "receipt") {
		t.Fatalf("preview: %+v, %v; calls=%+v", got, err, *calls)
	}
}

func TestMCPCustomFieldTools(t *testing.T) {
	var prompts []string
	opts := &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		prompts = append(prompts, r.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, nil
	}}
	session, requests := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/custom_fields/":
			_, _ = io.WriteString(w, `{"count":2,"results":[{"id":8,"name":"007","data_type":"text"},{"id":7,"name":"Service record","data_type":"documentlink"}]}`)
		case "GET /api/documents/41":
			_, _ = io.WriteString(w, `{"id":41,"title":"Invoice","custom_fields":[{"field_id":7,"name":"Service record","display_value":"Previous record"}]}`)
		case "GET /api/documents/12":
			_, _ = io.WriteString(w, `{"id":12,"title":"Repair receipt","content":"private text"}`)
		case "PUT /api/documents/41/custom_fields/7", "DELETE /api/documents/41/custom_fields/7":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})
	ctx := context.Background()

	listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_custom_fields"})
	if err != nil || listed.IsError {
		t.Fatalf("list_custom_fields = %+v, %v", listed, err)
	}
	if text := mcpResultText(t, listed); !strings.Contains(text, `"Service record"`) {
		t.Fatalf("list text = %s", text)
	}

	set, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "set_custom_field",
		Arguments: map[string]any{"document_id": 41, "field": "Service record", "value": 12},
	})
	if err != nil || set.IsError {
		t.Fatalf("set_custom_field = %+v, %v", set, err)
	}
	if got, want := mcpResultText(t, set), `{"document_id":41,"field":"Service record","status":"set"}`; got != want {
		t.Fatalf("set text = %s, want %s", got, want)
	}

	cleared, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "clear_custom_field",
		Arguments: map[string]any{"document_id": 41, "field": "007"},
	})
	if err != nil || cleared.IsError {
		t.Fatalf("clear_custom_field = %+v, %v", cleared, err)
	}

	if len(prompts) != 2 || !strings.Contains(prompts[0], `#12 "Repair receipt"`) || strings.Contains(prompts[1], "Repair receipt") {
		t.Fatalf("wrong link review: %q", prompts)
	}
	for _, prompt := range prompts {
		if !strings.Contains(prompt, `#7 "Service record"`) || !strings.Contains(prompt, "Invoice") ||
			!strings.Contains(prompt, "Previous record") || strings.Contains(prompt, "private text") {
			t.Fatalf("wrong field review: %s", prompt)
		}
	}
	var writes []recordedMCPRequest
	for _, r := range *requests {
		if r.method != "GET" {
			writes = append(writes, r)
		} else if strings.HasPrefix(r.path, "/api/documents/") && !strings.HasSuffix(r.path, "?include_content=0") {
			t.Fatalf("requested document text: %s", r.path)
		}
	}
	if len(writes) != 2 || writes[0] != (recordedMCPRequest{method: "PUT", path: "/api/documents/41/custom_fields/7", body: `{"value":12}`}) ||
		writes[1] != (recordedMCPRequest{method: "DELETE", path: "/api/documents/41/custom_fields/7"}) {
		t.Fatalf("wrong field writes: %+v", writes)
	}
}

func TestMCPCustomFieldConsent(t *testing.T) {
	for _, tc := range []struct {
		name, tool string
		reassign   bool
		change     bool
		decline    bool
	}{
		{"reassigned before set", "set_custom_field", true, false, false},
		{"reassigned before clear", "clear_custom_field", true, false, false},
		{"changed value", "set_custom_field", false, true, false},
		{"declined", "clear_custom_field", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := acceptMCPForm(t)
			opts.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}
			var reassigned atomic.Bool
			session, _ := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /api/custom_fields/":
					if reassigned.Load() {
						_, _ = io.WriteString(w, `{"results":[{"id":9,"name":"Rent","data_type":"number"}]}`)
					} else {
						_, _ = io.WriteString(w, `{"results":[{"id":7,"name":"Rent","data_type":"number"}]}`)
					}
				case "GET /api/documents/41":
					_, _ = io.WriteString(w, `{"id":41,"title":"Invoice"}`)
				default:
					t.Errorf("unconfirmed request: %s %s", r.Method, r.URL)
				}
			})
			args := map[string]any{"document_id": 41, "field": "Rent"}
			if tc.tool == "set_custom_field" {
				args["value"] = 50
			}
			call := &mcp.CallToolParams{Name: tc.tool, Arguments: args}
			form, err := session.CallTool(t.Context(), call)
			if err != nil || len(form.InputRequests) != 1 {
				t.Fatalf("form = %+v, err = %v", form, err)
			}
			reassigned.Store(tc.reassign)
			if tc.change {
				args["value"] = 60
			}
			answer := &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}
			if tc.decline {
				answer = &mcp.ElicitResult{Action: "decline"}
			}
			for key := range form.InputRequests {
				call.InputResponses = mcp.InputResponseMap{key: answer}
			}
			call.RequestState = form.RequestState
			result, err := session.CallTool(t.Context(), call)
			if err != nil || !result.IsError {
				t.Fatalf("invalid consent: result=%+v, err=%v", result, err)
			}
		})
	}
}

func TestMCPCustomFieldUnavailableLink(t *testing.T) {
	opts := &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		t.Errorf("offered unavailable link: %s", r.Params.Message)
		return &mcp.ElicitResult{Action: "decline"}, nil
	}}
	session, _ := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/custom_fields/?page_size=500&page=1":
			_, _ = io.WriteString(w, `{"count":501,"results":[{"id":1,"name":"Other","data_type":"text"}]}`)
		case "GET /api/custom_fields/?page_size=500&page=2":
			_, _ = io.WriteString(w, `{"count":501,"results":[{"id":7,"name":"Receipt","data_type":"documentlink"}]}`)
		case "GET /api/documents/41?include_content=0":
			_, _ = io.WriteString(w, `{"id":41,"title":"Invoice"}`)
		case "GET /api/documents/12?include_content=0":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"not_found","error":"private receipt"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "set_custom_field", Arguments: map[string]any{"document_id": 41, "field": "Receipt", "value": "12"},
	})
	if err != nil || !result.IsError {
		t.Fatalf("unavailable link: result=%+v, err=%v", result, err)
	}
	if text := mcpResultText(t, result); !strings.Contains(text, "404") || strings.Contains(text, "private") {
		t.Fatalf("unexpected link refusal: %s", text)
	}
}

func TestMCPSetCustomFieldReportsInvalidInput(t *testing.T) {
	session, requests := connectMCPTestSession(t, acceptMCPForm(t, "lots", "Odometer"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/custom_fields/" {
			_, _ = io.WriteString(w, `{"results":[{"id":17,"name":"Odometer","data_type":"number"}]}`)
			return
		}
		if r.Method == "GET" {
			_, _ = io.WriteString(w, `{"id":41,"title":"Invoice"}`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"bad_value","error":"private detail"}`))
	})
	ctx := context.Background()

	for name, args := range map[string]map[string]any{
		"missing value": {"document_id": 41, "field": "Odometer"},
		"null value":    {"document_id": 41, "field": "Odometer", "value": nil},
		"blank value":   {"document_id": 41, "field": "Odometer", "value": "  "},
		"missing field": {"document_id": 41, "field": " ", "value": 1},
		"bad document":  {"document_id": 0, "field": "Odometer", "value": 1},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "set_custom_field", Arguments: args})
		if err != nil || !result.IsError {
			t.Fatalf("%s: result = %+v, err = %v", name, result, err)
		}
	}
	if len(*requests) != 0 {
		t.Fatalf("invalid input reached the API: %+v", *requests)
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "set_custom_field",
		Arguments: map[string]any{"document_id": 41, "field": "Odometer", "value": "lots"},
	})
	if err != nil || !result.IsError {
		t.Fatalf("rejected value: result = %+v, err = %v", result, err)
	}
	text := mcpResultText(t, result)
	if !strings.Contains(text, "400 (bad_value)") || strings.Contains(text, "private detail") {
		t.Fatalf("rejected value text = %s", text)
	}
}
