// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
)

func TestAutomationDescriptionMatchesSavedActionOrder(t *testing.T) {
	_, mux := newSystemsBoundaryServer(t)
	p := adminPrincipal(1)
	const body = `{
		"name":"Review order",
		"triggers":[{"type":2}],
		"actions":[
			{"type":"assign_title","order":5,"params":{"template":"Last"}},
			{"type":"discard"},
			{"type":"remove_correspondents","order":0,"params":{"correspondent_ids":[]}},
			{"type":"remove_storage_path","order":1}
		]
	}`
	w := systemsBoundaryRequest(mux, http.MethodPost, "/api/automations/describe", body, p)
	var result struct{ Description string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	const want = `1. Move to Trash
2. Use the default folder layout
3. Remove all correspondents
4. Set title to "Last"`
	if !strings.HasSuffix(result.Description, want) {
		t.Fatalf("unexpected action order: %s", result.Description)
	}
	w = systemsBoundaryRequest(mux, http.MethodPost, "/api/automations/", body, p)
	var saved struct {
		Actions []struct{ Type string }
	}
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &saved) != nil || len(saved.Actions) != 4 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	for i, kind := range []string{"discard", "remove_storage_path", "remove_correspondents", "assign_title"} {
		if saved.Actions[i].Type != kind {
			t.Fatalf("saved action %d = %q, want %q", i, saved.Actions[i].Type, kind)
		}
	}
}

func TestAutomationDescriptionRejectsEmptyTagLists(t *testing.T) {
	_, mux := newSystemsBoundaryServer(t)
	for _, kind := range []string{"assign_tags", "remove_tags"} {
		body := `{"triggers":[{"type":2}],"actions":[{"type":"` + kind + `","params":{"tag_ids":[]}}]}`
		w := systemsBoundaryRequest(mux, http.MethodPost, "/api/automations/describe", body, adminPrincipal(1))
		var problem errBody
		if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &problem) != nil ||
			problem.Code != "invalid_action" || !strings.Contains(problem.Error, "tag_ids") {
			t.Fatalf("%s: status=%d body=%s", kind, w.Code, w.Body)
		}
	}
}

func TestAutomationDescriptionUsesOnlyBoundMetadata(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	p := adminPrincipal(1)
	p.Kind, p.TokenSystemID, p.Scopes = "token", 2, []string{auth.ScopeAutomationsDraft}
	const path = "/api/automations/describe"
	const body = `{
		"name":"Statements",
		"triggers":[{"type":2,"filter_has_correspondent":201,"filter_content_matching":"statement period"}],
		"ask":{"question":"Is this a statement?","answer":{"type":"yes_no"}},
		"actions":[
			{"type":"assign_tags","when":"yes","params":{"tag_ids":[201]}},
			{"type":"assign_jd_category","when":"yes","params":{"jd_category_id":201}},
			{"type":"assign_custom_field","when":"no","params":{"field_id":201,"value":"check\nme"}}
		]
	}`
	w := systemsBoundaryRequest(mux, http.MethodPost, path, body, p)
	var result struct{ Description string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	for _, want := range []string{`sender is "Needle foreign correspondent"`, `text matches "statement period"`,
		`Is this a statement?`, `1. If "yes": Add tags "Needle foreign tag"`, `2. If "yes": File in "13 Foreign filing"`,
		`3. If "no": Set "Foreign field" to "check\nme"`} {
		if !strings.Contains(result.Description, want) {
			t.Errorf("missing %s in %s", want, result.Description)
		}
	}
	for _, invalid := range []string{
		strings.Replace(body, `"filter_has_correspondent":201`, `"filter_has_correspondent":101`, 1),
		strings.Replace(body, `[201]`, `[101]`, 1),
		strings.Replace(body, `[201]`, `[`+strings.Repeat("201,", 100)+`201]`, 1),
	} {
		w := systemsBoundaryRequest(mux, http.MethodPost, path, invalid, p)
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "Needle") {
			t.Fatalf("unexpected description: %d %s", w.Code, w.Body)
		}
	}
	if w := systemsBoundaryRequest(mux, http.MethodPost, path+"?system=S01", body, p); w.Code != http.StatusNotFound {
		t.Fatalf("switched system: %d %s", w.Code, w.Body)
	}
	var count int
	if err := s.DB.Read.QueryRow("SELECT count(*) FROM automations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("describing a proposal must not create it: count=%d err=%v", count, err)
	}
}
