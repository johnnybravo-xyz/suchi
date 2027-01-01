// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

func TestSavedViewCoverage(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	if _, err := s.DB.Write.Exec(`
		INSERT INTO saved_views(id,system_id,owner_id,name,filter_json,display,position,shared,created_at,updated_at) VALUES
		(1,1,6,'Shared','{"q":"invoice","sensitivity":"public"}','list',0,1,0,0),
		(2,1,6,'Private','{}','list',0,0,0,0),
		(3,1,5,'Snapshot','{"document_ids":[101,102,104,201]}','list',0,0,0,0),
		(4,1,5,'Filtered','{"q":"invoice","sensitivity":"internal"}','list',0,0,0,0),
		(5,1,5,'Other','{"q":"unmatched"}','list',0,0,0,0);
		UPDATE documents SET created_at=unixepoch('2026-04-01'), added_at=unixepoch('2026-04-01');
		UPDATE documents SET created_at=unixepoch('2026-03-31 23:59:59') WHERE id=101;
	`); err != nil {
		t.Fatal(err)
	}
	// Hidden, trashed, and foreign documents deliberately overlap March.
	for _, id := range []int64{101, 102, 104, 201} {
		seedDateIntelligence(t, s, id, "accepted", "2026-03-01")
	}
	seedDateIntelligence(t, s, 101, "accepted", "2026-03-31")
	seedDateIntelligence(t, s, 101, "accepted", "2026-04-05")
	seedDateIntelligence(t, s, 103, "accepted", "2026-01-01")
	seedDateIntelligence(t, s, 103, "pending", "2026-05-01")
	seedDateIntelligence(t, s, 103, "rejected", "2026-06-01")
	if _, err := s.DB.Write.Exec(`
		UPDATE document_intelligence SET role='service';
		UPDATE document_intelligence SET role='issued' WHERE sort_value='2026-04-05';
		UPDATE document_intelligence SET value_json=json_set(value_json,'$.precision','year') WHERE sort_value='2026-01-01';
		UPDATE document_intelligence SET value_json=json_set(value_json,'$.precision','month') WHERE sort_value='2026-03-01';
	`); err != nil {
		t.Fatal(err)
	}
	get := func(path string, status int, result any) {
		t.Helper()
		w := systemsBoundaryRequest(mux, "GET", "/api/saved_views/"+path, "", memberPrincipal(5))
		if w.Code != status {
			t.Fatalf("%s: status %d: %s", path, w.Code, w.Body.String())
		}
		if result != nil {
			if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
				t.Fatal(err)
			}
		}
	}
	for path, want := range map[string]viewCoverage{
		"1/coverage?year=2026&basis=any":               {Months: [12]int{2: 1, 3: 1}, Unknown: 1},
		"1/coverage?year=2025&basis=any&start_month=4": {StartMonth: 4, Months: [12]int{11: 1}, Unknown: 1},
		"1/coverage?year=2026&basis=any&start_month=4": {StartMonth: 4, Months: [12]int{0: 1}, Unknown: 1},
		"1/coverage?year=2025&basis=any&start_month=7": {StartMonth: 7, Months: [12]int{8: 1, 9: 1}, Unknown: 1},
		"1/coverage?year=2026&basis=issued":            {Months: [12]int{3: 1}, Unknown: 1},
		"1/coverage?year=2026&basis=service":           {Months: [12]int{2: 1}, Unknown: 1},
		"1/coverage?year=2026&basis=document":          {Months: [12]int{2: 1}, Unknown: 1},
		"1/coverage?year=2025&basis=any":               {Unknown: 1},
		"1/coverage?year=2026&basis=start&page_size=1": {Unknown: 2},
		"3/coverage?year=2026&basis=any":               {Months: [12]int{2: 1, 3: 1}},
		"4/coverage?year=2026&basis=any":               {},
		"5/coverage?year=2026&basis=any":               {},
	} {
		if want.StartMonth == 0 {
			want.StartMonth = 1
		}
		var got viewCoverage
		get(path, http.StatusOK, &got)
		if got != want {
			t.Errorf("%s: got %+v, want %+v", path, got, want)
		}
	}
	for query, id := range map[string]int64{
		"basis=any&month=3&page_size=1":                101,
		"basis=document&month=3":                       101,
		"basis=document&month=unknown":                 103,
		"basis=service&month=unknown":                  103,
		"basis=start&month=unknown&page_size=1&page=2": 101,
	} {
		var page struct {
			Results []coverageDocument `json:"results"`
			HasMore bool               `json:"has_more"`
		}
		get("1/coverage?year=2026&"+query, http.StatusOK, &page)
		if len(page.Results) != 1 || page.Results[0].ID != id || page.HasMore {
			t.Errorf("%s: unexpected drill-down %+v", query, page)
		}
	}
	get("2/coverage?year=2026&basis=any", http.StatusNotFound, nil)
	get("1/coverage?year=2026&basis=any&system=S02", http.StatusNotFound, nil)
	get("1/coverage?year=2026&basis=added", http.StatusBadRequest, nil)
	get("1/coverage?year=2026&basis=any&month=13", http.StatusBadRequest, nil)
	get("1/coverage?year=0&basis=any", http.StatusBadRequest, nil)
	get("1/coverage?year=2026&basis=any&start_month=0", http.StatusBadRequest, nil)
	var march struct {
		StartMonth int `json:"start_month"`
		Results    []coverageDocument
	}
	get("1/coverage?year=2025&basis=any&start_month=4&month=3", http.StatusOK, &march)
	if march.StartMonth != 4 || len(march.Results) != 1 || march.Results[0].ID != 101 {
		t.Fatalf("March of following year: %+v", march)
	}
	get("1/coverage?year=2026&basis=any&q=invoice", http.StatusBadRequest, nil)

	// Check the same archive without a View. Hidden, trashed and foreign
	// invoices must stay out of the counts and of the unknown-date bucket.
	path := "/api/documents/coverage?year=2026&basis=service&q="
	w := systemsBoundaryRequest(mux, "GET", path+"invoice", "", memberPrincipal(5))
	var summary viewCoverage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &summary) != nil || summary != (viewCoverage{StartMonth: 1, Months: [12]int{2: 1}, Unknown: 1}) {
		t.Fatalf("one-time coverage: %d %s", w.Code, w.Body)
	}
	for _, query := range []string{"+", "corr:foo"} {
		w := systemsBoundaryRequest(mux, "GET", path+query, "", memberPrincipal(5))
		if w.Code != http.StatusBadRequest {
			t.Errorf("invalid query %q: %d %s", query, w.Code, w.Body)
		}
	}
}

func TestCoverageBySenderAndDocumentType(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	if _, err := s.DB.Write.Exec(`
		UPDATE correspondents SET name='Northwind' WHERE id=101;
		UPDATE tags SET name='type:invoice' WHERE id=101;
		INSERT INTO document_tags(document_id,tag_id) VALUES(101,101),(103,101);
		INSERT INTO document_correspondents(document_id,correspondent_id,role) VALUES(101,101,'sender'),(103,101,'recipient');
	`); err != nil {
		t.Fatal(err)
	}
	seedDateIntelligence(t, s, 101, "accepted", "2025-12-31")
	seedDateIntelligence(t, s, 103, "accepted", "2026-01-01")
	id := seedSavedView(t, s.DB, 5, "Invoices", false)
	for _, test := range []struct {
		query string
		want  int
	}{
		{`sender:Northwind`, 0},
		{`from:Northwind`, 1},
		{`-sender:Northwind`, 1},
	} {
		query := `tag:"type:invoice" ` + test.query
		if _, err := s.DB.Write.Exec(`UPDATE saved_views SET filter_json=json_object('q',?) WHERE id=?`, query, id); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{
			"/api/saved_views/" + itoa(id) + "/coverage?year=2026&basis=any",
			"/api/documents/coverage?year=2026&basis=any&q=" + url.QueryEscape(query),
		} {
			w := systemsBoundaryRequest(mux, "GET", path, "", memberPrincipal(5))
			var summary viewCoverage
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &summary) != nil || summary.Months[0] != test.want {
				t.Fatalf("%s: %d %s, want January count %d", path, w.Code, w.Body, test.want)
			}
		}
	}
}

func TestSavedViewCoverageAcrossPages(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	id := seedSavedView(t, s.DB, 5, "Everything", false)
	if _, err := s.DB.Write.Exec(`
		WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<201)
		INSERT INTO documents(system_id, owner_id, jd_category_id, title, original_blob, original_size, created_at, added_at, updated_at)
		SELECT 1, 5, 101, 'Bill ' || i, printf('%064x', i), 10, unixepoch('2024-02-29'), unixepoch('2024-04-03'), 0 FROM seq
	`); err != nil {
		t.Fatal(err)
	}
	path := "/api/saved_views/" + itoa(id) + "/coverage?year=2024&basis=document"
	w := systemsBoundaryRequest(mux, "GET", path, "", memberPrincipal(5))
	var summary viewCoverage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &summary) != nil || summary.Months[1] != 201 || summary.Unknown != 2 {
		t.Fatalf("unexpected summary: %d %s", w.Code, w.Body.String())
	}
	w = systemsBoundaryRequest(mux, "GET", path+"&month=2&page=3&page_size=100", "", memberPrincipal(5))
	var page struct {
		Results []coverageDocument `json:"results"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Results) != 1 || page.Results[0].Title != "Bill 1" {
		t.Fatalf("unexpected final page: %d %s", w.Code, w.Body.String())
	}
}
