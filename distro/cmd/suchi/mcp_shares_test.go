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

func TestMCPWritesRequireConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"create_share_link", map[string]any{"doc_ids": []int{41}, "visibility": "network"}},
		{"revoke_share_link", map[string]any{"id": 10}},
		{"resolve_approval_task", map[string]any{"task_id": 17, "choice": "approve"}},
		{"edit_document_metadata", map[string]any{"document_id": 41, "action": "add_tag", "value": "Rent"}},
		{"set_custom_field", map[string]any{"document_id": 41, "field": "Amount", "value": 9}},
		{"clear_custom_field", map[string]any{"document_id": 41, "field": "Amount"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, calls := connectMCPTestSession(t, nil, func(http.ResponseWriter, *http.Request) {})
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
			if err != nil || !result.IsError || !strings.Contains(mcpResultText(t, result), "confirmation") || len(*calls) != 0 {
				t.Fatalf("unsupported form: result=%+v err=%v calls=%v", result, err, *calls)
			}
		})
	}
}

func TestMCPShareConfirmationIsSingleUse(t *testing.T) {
	opts := acceptMCPForm(t)
	opts.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}
	session, requests := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/documents/":
			_, _ = io.WriteString(w, `{"results":[{"id":41,"title":"April"}]}`)
		case "POST /api/share_links/":
			_, _ = io.WriteString(w, `{"id":10}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
	})
	call := &mcp.CallToolParams{Name: "create_share_link", Arguments: map[string]any{
		"visibility": "network", "doc_ids": []int{41},
	}}
	answer := &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": true}}
	call.InputResponses = mcp.InputResponseMap{"unsolicited": answer}
	if result, err := session.CallTool(t.Context(), call); err != nil || !result.IsError || len(*requests) != 0 {
		t.Fatalf("accepted unsolicited answer: %+v, %v", result, err)
	}
	call.InputResponses = nil
	form, err := session.CallTool(t.Context(), call)
	if err != nil || len(form.InputRequests) != 1 {
		t.Fatalf("expected one share confirmation: %+v, %v", form, err)
	}
	for id := range form.InputRequests {
		call.InputResponses = mcp.InputResponseMap{id: answer}
	}
	call.RequestState = form.RequestState
	if result, err := session.CallTool(t.Context(), call); err != nil || result.IsError {
		t.Fatalf("share creation failed: %+v, %v", result, err)
	}
	if result, err := session.CallTool(t.Context(), call); err != nil || !result.IsError {
		t.Fatalf("accepted replay: %+v, %v", result, err)
	}
	if len(*requests) != 2 || (*requests)[0].method != "GET" || (*requests)[1].method != "POST" {
		t.Fatalf("expected one review and one share: %+v", *requests)
	}
}

func TestMCPShareConsentAndRevocation(t *testing.T) {
	var prompts []string
	opts := &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		prompts = append(prompts, r.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"save": len(prompts) > 1}}, nil
	}}
	session, requests := connectMCPTestSession(t, opts, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/documents/":
			if r.URL.Query().Get("document_ids") != "41,42" {
				t.Errorf("wrong share targets: %v", r.URL)
			}
			_, _ = io.WriteString(w, `{"results":[{"id":42,"title":"May"},{"id":41,"title":"April"}]}`)
		case "POST /api/share_links/":
			_, _ = io.WriteString(w, `{"id":10,"public_url":"https://share.example/s/recipient-secret"}`)
		case "GET /api/share_links/":
			q := r.URL.Query()
			if q.Get("status") != "active" || (q.Get("link_id") != "10" && (q.Get("doc_id") != "41" || q.Get("page") != "2")) {
				t.Errorf("wrong share lookup: %v", r.URL)
			}
			_, _ = io.WriteString(w, `{"count":11,"results":[{"id":11,"label":"Other link","doc_ids":[50]},{"id":10,"label":"Rent receipts","visibility":"public","doc_ids":[41,42],"has_password":true,"token":"private-token","public_url":"https://share.example/s/recipient-secret"}]}`)
		case "DELETE /api/share_links/10":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected share operation %s %v", r.Method, r.URL)
		}
	})
	share := &mcp.CallToolParams{Name: "create_share_link", Arguments: map[string]any{
		"visibility": "public", "label": "Rent receipts", "expires_in_sec": 3600, "password": "private-password", "doc_ids": []int{41, 42},
	}}
	declined, err := session.CallTool(t.Context(), share)
	if err != nil || !declined.IsError || len(*requests) != 1 || (*requests)[0].method != "GET" {
		t.Fatalf("unchecked form changed shares: %+v err=%v", declined, err)
	}
	created, err := session.CallTool(t.Context(), share)
	if err != nil || created.IsError || !strings.Contains(mcpResultText(t, created), "recipient-secret") || len(*requests) != 3 {
		t.Fatalf("creation: %+v err=%v", created, err)
	}
	var saved createShareArgs
	if err := json.Unmarshal([]byte((*requests)[2].body), &saved); err != nil || saved.Password != "private-password" || saved.Visibility != "public" || saved.ExpiresInSec != 3600 {
		t.Fatal("wrong confirmed share")
	}
	history, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_share_links", Arguments: map[string]any{"doc_id": 41, "status": "active", "page": 2}})
	if err != nil || history.IsError {
		t.Fatalf("history: %+v err=%v", history, err)
	}
	text := mcpResultText(t, history)
	if !strings.Contains(text, `"id":10`) || strings.Contains(text, "recipient-secret") || strings.Contains(text, "private-token") {
		t.Fatalf("unsafe history: %s", text)
	}
	revoked, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "revoke_share_link", Arguments: map[string]int{"id": 10}})
	if err != nil || revoked.IsError || len(prompts) != 3 || !strings.Contains(mcpResultText(t, revoked), "revoked") || (*requests)[len(*requests)-1].method != "DELETE" {
		t.Fatalf("revocation: %+v err=%v", revoked, err)
	}
	for _, prompt := range prompts {
		for _, part := range []string{"Rent receipts", "public", "April", "May"} {
			if !strings.Contains(prompt, part) {
				t.Errorf("confirmation missing %q", part)
			}
		}
		if strings.Contains(prompt, "private-") || strings.Contains(prompt, "recipient-secret") {
			t.Error("confirmation leaked a secret")
		}
	}
	if !strings.Contains(prompts[0], "1h") || !strings.Contains(prompts[2], "#10") {
		t.Fatal("missing expiry or share ID")
	}
}
