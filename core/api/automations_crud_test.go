// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
)

func TestListAutomationsReturnsAllRulesWithoutPageLinks(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	if _, err := s.DB.Write.Exec(`
		WITH RECURSIVE rules(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM rules WHERE n < 101)
		INSERT INTO automations(system_id, name, order_index, enabled, created_at, updated_at)
		SELECT 1, 'Rule ' || n, n, 0, 0, 0 FROM rules
	`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "?page=2&page_size=10"} {
		w := systemsBoundaryRequest(mux, http.MethodGet, "/api/automations/"+query, "", adminPrincipal(1))
		var page Envelope[struct{ Name string }]
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
		if page.Count != 101 || len(page.Results) != 101 || page.Next != "" || page.Previous != "" {
			t.Fatalf("%s: count=%d results=%d next=%q previous=%q", query, page.Count, len(page.Results), page.Next, page.Previous)
		}
		for i, rule := range page.Results {
			if rule.Name != fmt.Sprintf("Rule %d", i+1) {
				t.Fatalf("%s: result %d = %q", query, i, rule.Name)
			}
		}
	}
}

func TestCreateAutomationAcceptsJSONNumberActionIDs(t *testing.T) {
	s := newBulkServer(t)
	seedUser(t, s.DB, 1)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		INSERT INTO correspondents(id, system_id, name, slug, created_at, updated_at)
		VALUES (1, 1, 'Existing correspondent', 'existing-correspondent', 0, 0);
		INSERT INTO tags(id, system_id, name, slug, created_at, updated_at)
		VALUES (1, 1, 'Existing tag', 'existing-tag', 0, 0)
	`); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name   string
		action string
	}{
		{name: "scalar id", action: `{"type":"assign_correspondent","params":{"correspondent_id":1}}`},
		{name: "id array", action: `{"type":"assign_tags","params":{"tag_ids":[1]}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{
				"name":%q,
				"enabled":true,
				"triggers":[{"type":2}],
				"actions":[%s]
			}`, test.name, test.action))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/automations/", bytes.NewReader(body))
			req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))

			s.CreateAutomation(rec, req)
			if rec.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}
