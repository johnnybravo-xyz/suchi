// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func callMCPRead(t *testing.T, session *mcp.ClientSession, name string, args map[string]any, dest any) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	text := mcpResultText(t, result)
	if result.IsError || json.Unmarshal([]byte(text), dest) != nil {
		t.Fatalf("%s: unexpected response %s", name, text)
	}
}

func TestMCPDocumentDisclosure(t *testing.T) {
	preview := strings.Repeat("文", 4096)
	full := preview + "private remainder"
	session, requests := connectMCPTestSession(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		// Simulate an older API that ignores include_content.
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":41,"original_blob":"original","archive_blob":"archive","thumb_sha":"thumb","archive_serial_number":9007199254740993,"content":"`+full+`"}`)
	})
	for i, tc := range []struct {
		mode, suffix, want string
	}{
		{"", "?include_content=0", ""},
		{"metadata", "?include_content=0", ""},
		{"preview", "?include_content=preview", preview},
		{"full", "", full},
	} {
		args := map[string]any{"id": 41}
		if tc.mode != "" {
			args["content"] = tc.mode
		}
		var doc struct {
			Content, URL string
			Original     string `json:"original_blob"`
			Archive      string `json:"archive_blob"`
			Thumb        string `json:"thumb_sha"`
			Truncated    bool   `json:"content_truncated"`
			Serial       int64  `json:"archive_serial_number"`
		}
		callMCPRead(t, session, "get_document", args, &doc)
		if doc.Original != "" || doc.Archive != "" || doc.Thumb != "" {
			t.Fatalf("mode %q leaked blob hashes", tc.mode)
		}
		if doc.Content != tc.want || doc.Truncated != (tc.mode == "preview") || doc.Serial != 9007199254740993 || !strings.HasSuffix(doc.URL, "/app/#/doc/41?system=S02") {
			t.Fatalf("mode %q: got %d bytes, truncated=%t, serial=%d, url=%s", tc.mode, len(doc.Content), doc.Truncated, doc.Serial, doc.URL)
		}
		if got := (*requests)[i].path; got != "/api/documents/41"+tc.suffix {
			t.Errorf("mode %q: %s", tc.mode, got)
		}
	}
}

func TestMCPMetadataEditNeedsExactConsent(t *testing.T) {
	for _, tc := range []struct {
		name, action, value   string
		wantForms, wantWrites int
	}{
		{"no arbitrary methods", "trash", "Rent", 0, 0},
		{"no blank title", "rename", " ", 0, 0},
		{"no prefix match", "add_tag", "Ren", 0, 0},
		{"trashed", "add_tag", "Rent", 0, 0},
		{"declined", "rename", "Rent", 1, 0},
		{"reassigned", "add_tag", "Rent", 1, 0},
		{"forbidden", "add_tag", "Rent", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forms, writes := 0, 0
			opts := &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				forms++
				message := req.Params.Message
				if !strings.Contains(message, `#41 "Receipt"`) || !strings.Contains(message, `"Rent"`) || strings.Contains(message, "private") {
					t.Errorf("unexpected edit review: %s", message)
				}
				if tc.name == "declined" {
					return &mcp.ElicitResult{Action: "decline"}, nil
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, nil
			}}
			session, _ := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /api/autocomplete/":
					if tc.name == "reassigned" && forms > 0 {
						_, _ = io.WriteString(w, `{"results":[{"kind":"tag","value":"Rent","id":9}]}`)
					} else {
						_, _ = io.WriteString(w, `{"results":[{"kind":"tag","value":"Rent","id":7}]}`)
					}
				case "GET /api/documents/41":
					if tc.name == "trashed" {
						_, _ = io.WriteString(w, `{"id":41,"title":"Receipt","trashed_at":1}`)
					} else {
						_, _ = io.WriteString(w, `{"id":41,"title":"Receipt","content":"private"}`)
					}
				case "POST /api/documents/bulk_edit":
					writes++
					_, _ = io.WriteString(w, `{"applied":0,"results":[{"id":41,"ok":false,"code":"forbidden"}]}`)
				default:
					t.Errorf("unexpected API call: %s %s", r.Method, r.URL)
				}
			})
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
				Name: "edit_document_metadata", Arguments: editMetadataArgs{DocumentID: 41, Action: tc.action, Value: tc.value},
			})
			if err != nil || !result.IsError || forms != tc.wantForms || writes != tc.wantWrites {
				t.Fatalf("forms=%d writes=%d result=%+v err=%v", forms, writes, result, err)
			}
		})
	}
}

func TestMCPInboxSearchPages(t *testing.T) {
	session, requests := connectMCPTestSession(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":51,"next":"/api/search/?page=3","previous":"/api/search/?page=1","results":[{"id":9007199254740993,"snippet":"private excerpt","title":"Letter"}]}`)
	})
	for i, tc := range []struct {
		args           map[string]any
		query, snippet string
		pages          int
	}{
		{map[string]any{"query": "is:inbox"}, "include_snippets=0&page=1&page_size=10&q=is%3Ainbox", "", 6},
		{map[string]any{"query": "is:inbox", "page": 2, "page_size": 25, "include_snippets": true}, "page=2&page_size=25&q=is%3Ainbox", "private excerpt", 3},
	} {
		var page struct {
			Count, Page    int
			Pages          int `json:"total_pages"`
			Next, Previous string
			Results        []struct {
				ID                  int64
				URL, Title, Snippet string
			}
		}
		callMCPRead(t, session, "search_documents", tc.args, &page)
		if (*requests)[i].path != "/api/search/?"+tc.query || page.Count != 51 || page.Page != i+1 || page.Pages != tc.pages || page.Next != "" || page.Previous != "" || len(page.Results) != 1 {
			t.Fatalf("%+v: %+v", (*requests)[i], page)
		}
		hit := page.Results[0]
		if hit.ID != 9007199254740993 || hit.Title != "Letter" || hit.Snippet != tc.snippet || !strings.HasSuffix(hit.URL, "/app/#/doc/9007199254740993?system=S02") {
			t.Fatalf("unexpected hit: %+v", hit)
		}
	}
}

func TestMCPInvalidDocumentReads(t *testing.T) {
	session, requests := connectMCPTestSession(t, nil, func(http.ResponseWriter, *http.Request) {})
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"search_documents", map[string]any{"query": "tax", "page": -1}},
		{"search_documents", map[string]any{"query": "tax", "page_size": 26}},
		{"get_document", map[string]any{"id": 41, "content": "all"}},
		{"list_approvals", map[string]any{"limit": 201}},
		{"list_jobs", map[string]any{"doc_id": 0}},
	} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
		if err != nil || !result.IsError || len(*requests) != 0 {
			t.Fatalf("%+v: result=%+v err=%v requests=%v", tc, result, err, *requests)
		}
	}
}

func TestMCPTaskQueuesAreSeparate(t *testing.T) {
	session, requests := connectMCPTestSession(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("limit") == "2" {
			_, _ = io.WriteString(w, `{"counts":{"approvals_open":0,"running":0},"results":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"counts":{"approvals_open":1,"dead":1},"results":[{"id":3,"state":"dead","doc_id":9}],"approval_tasks":[{"id":7,"doc_id":9,"choices":["accept","reject"]}]}`)
	})
	type task struct {
		ID          int
		URL         string
		DocumentURL string `json:"document_url"`
		Choices     []string
	}
	type queue struct {
		URL       string
		Counts    map[string]int
		Approvals []task `json:"approval_tasks"`
		Results   []task
	}
	var approvals, jobs, empty queue
	callMCPRead(t, session, "list_approvals", map[string]any{"limit": 1}, &approvals)
	callMCPRead(t, session, "list_jobs", map[string]any{"doc_id": 9, "state": "dead", "limit": 10, "kind": "ocr"}, &jobs)
	callMCPRead(t, session, "list_approvals", map[string]any{"limit": 2}, &empty)
	if (*requests)[0].path != "/api/tasks/?include=approvals&limit=1" || (*requests)[1].path != "/api/tasks/?doc_id=9&include=jobs&kind=ocr&limit=10&state=dead" {
		t.Fatalf("requests: %+v", *requests)
	}
	if len(approvals.Counts) != 1 || approvals.Counts["approvals_open"] != 1 || approvals.Results != nil || len(approvals.Approvals) != 1 || empty.Approvals == nil || len(empty.Approvals) != 0 {
		t.Fatalf("approvals=%+v empty=%+v", approvals, empty)
	}
	decision := approvals.Approvals[0]
	if decision.ID != 7 || len(decision.Choices) != 2 || decision.URL != "" || !strings.HasSuffix(approvals.URL, "/app/#/tasks?system=S02") || !strings.HasSuffix(decision.DocumentURL, "/app/#/doc/9?system=S02") {
		t.Fatalf("approvals: %+v", approvals)
	}
	if jobs.Approvals != nil || len(jobs.Counts) != 1 || jobs.Counts["dead"] != 1 || len(jobs.Results) != 1 || jobs.Results[0].ID != 3 || jobs.Results[0].DocumentURL != decision.DocumentURL {
		t.Fatalf("jobs: %+v", jobs)
	}
}

func TestMCPViewLinks(t *testing.T) {
	opts := &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}, nil
	}}
	session, _ := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST":
			_, _ = io.WriteString(w, `{"id":19}`)
		case r.URL.Path == "/api/saved_views/":
			_, _ = io.WriteString(w, `{"count":2,"results":[{"id":11,"filter_json":"{\"jd_category_id\":7,\"document_ids\":[5,9],\"q\":\"A & B\"}"},{"id":12,"filter_json":"{\"coverage\":{\"from\":\"2026-01\",\"to\":\"2026-12\",\"basis\":\"issued\"}}"}]}`)
		case r.URL.Path == "/api/saved_views/12/coverage":
			start := r.URL.Query().Get("start_month")
			if start != "1" && start != "4" {
				t.Errorf("missing or invalid start_month: %s", r.URL)
			}
			_, _ = io.WriteString(w, `{"start_month":`+start+`,"has_more":true,"results":[{"id":9,"title":"March"}]}`)
		}
	})
	var created struct{ URL string }
	callMCPRead(t, session, "create_saved_view", map[string]any{"name": "Letters", "query": "A & B"}, &created)
	if !strings.HasSuffix(created.URL, "/app/#/documents?q=A+%26+B&system=S02") {
		t.Fatalf("created ordinary View: %s", created.URL)
	}
	var views struct {
		Results []struct {
			URL    string
			Filter string `json:"filter_json"`
		}
	}
	callMCPRead(t, session, "list_saved_views", map[string]any{}, &views)
	if len(views.Results) != 2 || !strings.HasSuffix(views.Results[0].URL, "/app/#/documents?document_ids=5%2C9&jd=7&q=A+%26+B&system=S02") || !strings.HasSuffix(views.Results[1].URL, "/app/#/views?recurring=12&system=S02") {
		t.Fatalf("views: %+v", views)
	}
	if filter := views.Results[1].Filter; !strings.Contains(filter, `"recurring":`) || strings.Contains(filter, `"coverage":`) {
		t.Fatalf("unexpected MCP filter: %s", filter)
	}
	var month struct {
		URL     string
		More    bool `json:"has_more"`
		Results []struct{ URL string }
	}
	args := map[string]any{"view_id": 12, "year": 2026, "month": "3", "basis": "issued", "page": 2}
	callMCPRead(t, session, "get_recurring_view", args, &month)
	if !month.More || !strings.HasSuffix(month.URL, "/app/#/views?basis=issued&month=3&recurring=12&start_month=1&system=S02&year=2026") || len(month.Results) != 1 || !strings.HasSuffix(month.Results[0].URL, "/app/#/doc/9?system=S02") {
		t.Fatalf("month: %+v", month)
	}
	args["start_month"] = 4
	callMCPRead(t, session, "get_recurring_view", args, &month)
	if !strings.HasSuffix(month.URL, "/app/#/views?basis=issued&month=3&recurring=12&start_month=4&system=S02&year=2026") {
		t.Fatalf("cross-year month: %+v", month)
	}
}
