// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func TestIntakeStatsVisibleSourcesAndOutcomes(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	if _, err := s.DB.Write.Exec(`
		INSERT INTO documents(id, system_id, owner_id, jd_category_id, original_blob, original_size, created_at, updated_at)
		VALUES (105, 1, 6, 111, 'group', 1, 0, 0), (106, 1, 6, 101, 'direct', 1, 0, 0),
		       (107, 1, 5, 111, 'api', 1, 0, 0), (108, 1, 5, 101, 'legacy', 1, 0, 0),
		       (109, 1, 5, 111, 'web', 1, 0, 0), (110, 1, 5, 101, 'import', 1, 0, 0);
		INSERT INTO object_acls(object_kind, object_id, principal_kind, principal_id, perm_bits, created_at)
		VALUES ('document', 105, 'group', 51, 1, 0), ('document', 106, 'user', 5, 1, 0);
		INSERT INTO document_sources(document_id, kind, client, observed_at)
		VALUES (101, 'upload', '', 30), (101, 'api', 'companion_app', 10), (101, 'mailbox', '', 10),
		       (102, 'api', '', 1), (103, 'watched_folder', '', 1), (104, 'watched_folder', '', 2),
		       (105, 'import', '', 5), (106, 'mailbox', '', 6), (107, 'api', '', 7),
		       (109, 'upload', '', 8), (110, 'import', '', 9), (201, 'upload', '', 10);
		INSERT INTO jobs(system_id, doc_id, kind, state, next_run_at, created_at, updated_at)
		VALUES (1, 101, 'post-ingest', 'running', 0, 0, 0), (1, 101, 'post-classify', 'pending', 0, 0, 0),
		       (1, 102, 'post-ingest', 'dead', 0, 0, 0), (1, 103, 'post-classify', 'pending', 0, 0, 0),
		       (1, 103, 'post-ingest', 'dead', 0, 0, 0), (1, 104, 'post-ingest', 'pending', 0, 0, 0),
		       (1, 105, 'render', 'dead', 0, 0, 0), (1, 106, 'post-ingest', 'dead', 0, 0, 0),
		       (1, 106, 'post-ingest', 'dead', 0, 0, 0), (1, 107, 'post-ingest', 'done', 0, 0, 0),
		       (1, NULL, 'maintenance', 'dead', 0, 0, 0), (2, 201, 'post-ingest', 'running', 0, 0, 0);
	`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{102, 104, 105, 105, 106} {
		seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{Slug: "document-change", DocID: &id, Status: "claimed"})
	}
	web := int64(109)
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{Slug: "document-change", DocID: &web, Assignee: "role:admin"})
	seedApprovalTaskFixture(t, s.DB, approvalTaskSeed{Slug: "other-decision", DocID: &web})

	get := func(code string, actor *pluginapi.Principal) []intakeSource {
		t.Helper()
		w := systemsBoundaryRequest(mux, "GET", "/api/stats/intake?system="+code, "", actor)
		var response struct {
			Sources []intakeSource `json:"sources"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatalf("intake: status=%d body=%s", w.Code, w.Body.String())
		}
		return response.Sources
	}
	want := []intakeSource{
		{Source: "import", Documents: 2, Inbox: 1, WithSuggestions: 1},
		{Source: "api", Documents: 1},
		{Source: "companion_app", Documents: 1, Inbox: 1, Reading: 1, Encrypted: 1},
		{Source: "mailbox", Documents: 1, Inbox: 1, Stopped: 1, WithSuggestions: 1},
		{Source: "unknown", Documents: 1, Inbox: 1},
		{Source: "upload", Documents: 1},
		{Source: "watched_folder", Documents: 1, Inbox: 1, Classifying: 1},
	}
	if got := get("S01", memberPrincipal(5)); !reflect.DeepEqual(got, want) {
		t.Fatalf("member intake: got %+v, want %+v", got, want)
	}
	if got := get("S02", adminPrincipal(1)); !reflect.DeepEqual(got, []intakeSource{
		{Source: "unknown", Documents: 3, Inbox: 3, Encrypted: 3},
		{Source: "upload", Documents: 1, Inbox: 1, Reading: 1, Encrypted: 1},
	}) {
		t.Fatalf("second system: %+v", got)
	}
	if _, err := s.DB.Write.Exec(`UPDATE jobs SET state = 'done' WHERE doc_id = 106`); err != nil {
		t.Fatal(err)
	}
	want[3].Stopped = 0
	if got := get("S01", memberPrincipal(5)); !reflect.DeepEqual(got, want) {
		t.Fatalf("after retry: %+v", got)
	}
}

func TestIntakeStatsRejectsMissingAuthority(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	for _, tc := range []struct {
		code  string
		actor *pluginapi.Principal
		want  int
	}{
		{"S01", nil, http.StatusUnauthorized},
		{"S01", &pluginapi.Principal{Kind: "token", Role: "admin", UserID: 1, Scopes: []string{"events:read"}}, http.StatusForbidden},
		{"S02", &pluginapi.Principal{Kind: "token", Role: "admin", UserID: 1, TokenSystemID: 1, Scopes: []string{"documents:read"}}, http.StatusNotFound},
		{"S02", memberPrincipal(5), http.StatusNotFound},
	} {
		w := systemsBoundaryRequest(mux, "GET", "/api/stats/intake?system="+tc.code, "", tc.actor)
		if w.Code != tc.want {
			t.Fatalf("%s: status=%d, want %d", tc.code, w.Code, tc.want)
		}
	}
}
