// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPListDocumentDates(t *testing.T) {
	var documentURL string
	session, requests := connectMCPTestSession(t, nil, func(w http.ResponseWriter, r *http.Request) {
		documentURL = "http://" + r.Host + "/app/#/doc/42?system=S02"
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":16,"next":"/api/intelligence/?q=private&page=3","results":[
			{"type":"date","status":"accepted","source_current":true,"document_id":42,"document_title":"Lease","role":"renewal","value":{"date":"2026-01-01","precision":"year"},"sort_value":"2026-01-01","raw_text":"private","evidence_text":"private"},
			{"type":"date","status":"accepted","source_current":true,"document_id":42,"document_title":"Lease","role":"due","value":{"date":"2026-04-01","precision":"month","note":"private"},"confidence":0.9},
			{"type":"date","status":"accepted","source_current":true,"document_id":42,"document_title":"Lease","role":"due","value":{"date":"2026-04-01","precision":"day"}},
			{"type":"date","status":"accepted","source_current":false,"document_id":42,"document_title":"Stale","role":"due","value":{"date":"2026-04-02","precision":"day"}},
			{"type":"date","status":"pending","source_current":true,"document_id":42,"document_title":"Pending","role":"due","value":{"date":"2026-04-03","precision":"day"}}
		]}`)
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_document_dates", Arguments: map[string]any{
		"from": "2026-01-01", "to": "2026-12-31", "role": "due,renewal", "page": 2, "page_size": 5,
		"query": `tag:"Lease & Rent"`, "document_id": 42,
	}})
	if err != nil || result.IsError {
		t.Fatalf("list_document_dates = %+v, %v", result, err)
	}
	want := recordedMCPRequest{method: "GET", path: "/api/intelligence/?document_ids=42&page=2&page_size=5&q=tag%3A%22Lease+%26+Rent%22&role=due%2Crenewal&sort_from=2026-01-01&sort_to=2026-12-31&status=accepted&type=date"}
	if len(*requests) != 1 || (*requests)[0] != want {
		t.Fatalf("requests = %+v", *requests)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(mcpResultText(t, result)), &got); err != nil {
		t.Fatal(err)
	}
	date := func(role, value, precision string) map[string]any {
		return map[string]any{"document_id": float64(42), "document_title": "Lease", "role": role, "date": value, "precision": precision, "url": documentURL}
	}
	if !reflect.DeepEqual(got, map[string]any{
		"page": float64(2), "page_size": float64(5), "next_page": float64(3), "skipped_stale": float64(1),
		"results": []any{date("renewal", "2026", "year"), date("due", "2026-04", "month"), date("due", "2026-04-01", "day")},
	}) {
		t.Fatalf("unexpected dates or private fields: %+v", got)
	}
}

func TestMCPDocumentDatesExactDay(t *testing.T) {
	session, requests := connectMCPTestSession(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":0,"results":[]}`)
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_document_dates", Arguments: map[string]any{
		"from": "2026-01-01", "to": "2026-01-01", "view_id": 7,
	}})
	if err != nil || result.IsError {
		t.Fatalf("list_document_dates = %+v, %v", result, err)
	}
	want := recordedMCPRequest{method: "GET", path: "/api/intelligence/?page=1&page_size=10&precision=day&sort_from=2026-01-01&sort_to=2026-01-01&status=accepted&type=date&view_id=7"}
	if len(*requests) != 1 || (*requests)[0] != want {
		t.Fatalf("exact day must exclude partial dates before pagination: %+v", *requests)
	}
}

func TestMCPDocumentDatesStalePageStillHasNext(t *testing.T) {
	session, _ := connectMCPTestSession(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":2,"next":"/api/intelligence/?page=2","results":[
			{"type":"date","status":"accepted","source_current":false,"document_id":42,"role":"due","value":{"date":"2026-04-02","precision":"day"}}
		]}`)
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "list_document_dates", Arguments: map[string]any{"page_size": 1},
	})
	if err != nil || result.IsError {
		t.Fatalf("list_document_dates = %+v, %v", result, err)
	}
	var page struct {
		NextPage     int               `json:"next_page"`
		SkippedStale int               `json:"skipped_stale"`
		Results      []json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal([]byte(mcpResultText(t, result)), &page); err != nil || page.NextPage != 2 || page.SkippedStale != 1 || page.Results == nil || len(page.Results) != 0 {
		t.Fatalf("unexpected stale-only page: %+v, err = %v", page, err)
	}
}

func TestMCPDocumentDatesRejectsInvalidFilters(t *testing.T) {
	session, requests := connectMCPTestSession(t, nil, func(http.ResponseWriter, *http.Request) {})
	for _, args := range []map[string]any{
		{"from": "2026-02-29"}, {"to": "2026-07"}, {"from": "2026-05-01", "to": "2026-04-30"},
		{"role": "due,signed"}, {"view_id": 7, "query": "tag:lease"}, {"view_id": 7, "document_id": 42},
		{"view_id": -1}, {"document_id": 0}, {"page": -1}, {"page_size": 26},
	} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_document_dates", Arguments: args})
		if err != nil || !result.IsError {
			t.Fatalf("%v: result = %+v, err = %v", args, result, err)
		}
	}
	if len(*requests) != 0 {
		t.Fatalf("invalid input reached the API: %+v", *requests)
	}
}
