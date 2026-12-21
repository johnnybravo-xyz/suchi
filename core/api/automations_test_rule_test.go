// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/automations"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func previewRule(t *testing.T, mux *http.ServeMux, p *pluginapi.Principal, triggers string) automations.PreviewResult {
	t.Helper()
	w := systemsBoundaryRequest(mux, http.MethodPost, "/api/automations/test", `{"triggers":`+triggers+`}`, p)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	var result automations.PreviewResult
	dec := json.NewDecoder(w.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Matches == nil {
		t.Fatal("expected matches array")
	}
	return result
}

func TestAutomationPreviewPermissions(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	token := func(role string, scopes ...string) *pluginapi.Principal {
		return &pluginapi.Principal{Kind: "token", UserID: 1, TokenSystemID: 2, Role: role, Scopes: scopes}
	}
	both := token("admin", auth.ScopeAutomationsDraft, auth.ScopeDocumentsRead)
	for _, tc := range []struct {
		name, query string
		p           *pluginapi.Principal
		status      int
		code        string
	}{
		{"anonymous", "", nil, 401, "unauthenticated"},
		{"member", "", memberPrincipal(5), 403, "forbidden"},
		{"demo", "", &pluginapi.Principal{Kind: "demo-anon", Role: "admin"}, 403, "forbidden"},
		{"member token", "", token("member", auth.ScopeAutomationsDraft, auth.ScopeDocumentsRead), 403, "forbidden"},
		{"draft only", "", token("admin", auth.ScopeAutomationsDraft), 403, "insufficient_scope"},
		{"read only", "", token("admin", auth.ScopeDocumentsRead), 403, "insufficient_scope"},
		{"other system", "?system=S01", both, 404, "system_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := systemsBoundaryRequest(mux, http.MethodPost, "/api/automations/test"+tc.query, `{"triggers":[{"type":2}]}`, tc.p)
			var failure errBody
			if w.Code != tc.status || json.Unmarshal(w.Body.Bytes(), &failure) != nil || failure.Code != tc.code {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
		})
	}
	got := previewRule(t, mux, both, `[{"type":2,"filter_title_matching":"owner"}]`)
	if got.Checked != 4 || !slices.Equal(got.Matches, []automations.PreviewMatch{{ID: 201, Title: "Needle foreign owner"}}) {
		t.Fatalf("token did not stay in its bound system: %+v", got)
	}
}

func TestAutomationPreviewCurrentFiltersReadOnly(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	if _, err := s.DB.Write.Exec(`
		INSERT INTO document_tags(document_id,tag_id,classifier_owned) VALUES (101,101,0),(102,101,1),(103,101,0);
		INSERT INTO document_correspondents(document_id,correspondent_id,role)
		VALUES (101,101,'sender'),(102,101,'sender'),(103,101,'recipient');
		INSERT INTO automations(id,system_id,name,enabled,created_at,updated_at) VALUES (1,1,'Rename',1,0,0);
		INSERT INTO automation_triggers(automation_id,type,created_at) VALUES (1,'document_updated',0);
		INSERT INTO automation_actions(automation_id,order_index,kind,params_json,created_at)
		VALUES (1,0,'assign_title','{"template":"Renamed"}',0);
	`); err != nil {
		t.Fatal(err)
	}
	// Observe changes committed by any other connection, including the writer.
	observer, err := s.DB.Read.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	version := func() int {
		var n int
		if err := observer.QueryRowContext(t.Context(), "PRAGMA data_version").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := version()
	admin := adminPrincipal(1)
	got := previewRule(t, mux, admin, `[
		{"type":2,"filter_has_tag":101,"filter_has_correspondent":101},
		{"type":3,"filter_title_matching":"^needle LOCAL","filter_content_matching":"INVOICE"},
		{"type":1}
	]`)
	local := automations.PreviewMatch{ID: 101, Title: "Needle local electricity"}
	utility := automations.PreviewMatch{ID: 103, Title: "Needle local utility"}
	if got.Checked != 3 || got.Untestable != 1 || !slices.Equal(got.Matches, []automations.PreviewMatch{utility, local}) {
		t.Fatalf("mixed preview: %+v", got)
	}
	got = previewRule(t, mux, admin, `[{"type":2,"filter_has_tag":101,"filter_has_correspondent":101}]`)
	if !slices.Equal(got.Matches, []automations.PreviewMatch{local}) {
		t.Fatalf("classifier-owned tag or recipient counted: %+v", got)
	}
	got = previewRule(t, mux, admin, `[{"type":3,"filter_content_matching":"not present"}]`)
	if got.Checked != 3 || len(got.Matches) != 0 {
		t.Fatalf("content filter ignored: %+v", got)
	}
	got = previewRule(t, mux, admin, `[
		{"type":1},{"type":2,"filter_path":"*"},{"type":3,"filter_filename":"*"},
		{"type":2,"filter_mailrule":123},{"type":3,"filter_email_has_attachment":false},
		{"type":2,"filter_email_folder":"Inbox"},{"type":2,"filter_email_from":"*"},{"type":3,"filter_email_subject":"*"}
	]`)
	if got.Untestable != 8 || got.Checked != 0 || len(got.Matches) != 0 {
		t.Fatalf("source-only preview: %+v", got)
	}
	got = previewRule(t, mux, admin, `[]`)
	if got.Untestable != 0 || got.Checked != 0 || len(got.Matches) != 0 {
		t.Fatalf("empty preview: %+v", got)
	}
	if version() != before {
		t.Fatal("preview changed the database")
	}
}

func TestAutomationPreviewNewestLiveVersionsBeforeLimit(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	if _, err := s.DB.Write.Exec(`
		UPDATE documents SET created_at=1000,version_family_key='same' WHERE id IN (101,103,104);
		UPDATE documents SET created_at=2000 WHERE system_id=2;
		WITH RECURSIVE sample(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM sample WHERE n<100)
		INSERT INTO documents(id,system_id,owner_id,jd_category_id,title,original_blob,original_size,created_at,updated_at)
		SELECT 1000+n,1,1,101,'Sample '||n,'sample-'||n,0,n,n FROM sample;
	`); err != nil {
		t.Fatal(err)
	}
	got := previewRule(t, mux, adminPrincipal(1), `[{"type":2},{"type":3}]`)
	want := []automations.PreviewMatch{{ID: 103, Title: "Needle local utility"}}
	for n := 100; n >= 2; n-- {
		want = append(want, automations.PreviewMatch{ID: int64(1000 + n), Title: fmt.Sprintf("Sample %d", n)})
	}
	if got.Checked != 100 || !slices.Equal(got.Matches, want) {
		t.Fatalf("wrong sample: %+v", got)
	}
	got = previewRule(t, mux, adminPrincipal(1), `[{"type":2,"filter_title_matching":"^Sample 1$"}]`)
	if got.Checked != 100 || len(got.Matches) != 0 {
		t.Fatalf("filter applied before limit: %+v", got)
	}
}

func TestAutomationPreviewRejectsInvalidInput(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	for _, body := range []string{
		`{}`, `{"triggers":null}`, `{"triggers":[{"type":99}]}`,
		`{"triggers":[{"type":1,"filter_filename":"["}]}`,
		`{"triggers":[{"type":2,"filter_title_matching":"["}]}`,
		`{"triggers":[{"type":3,"filter_has_tag":101},{"type":2,"filter_has_tag":201}]}`,
		`{"triggers":[{"type":2,"filter_has_correspondent":201}]}`,
		`{"triggers":[{"type":2}],"actions":[]}`, `{"triggers":[{"type":2}],"ask":{}}`,
	} {
		w := systemsBoundaryRequest(mux, http.MethodPost, "/api/automations/test", body, adminPrincipal(1))
		var failure errBody
		if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &failure) != nil || failure.Code == "" || failure.Error == "" {
			t.Errorf("input=%s status=%d body=%s", body, w.Code, w.Body)
		}
	}
}
