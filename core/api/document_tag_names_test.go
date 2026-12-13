// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
)

func TestDocumentTagNamesListAndDetail(t *testing.T) {
	s := newListServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	id := seedStatsDoc(t, s.DB, 1, "sha_bill", "Bill", inbox, false, 200)
	other := seedStatsDoc(t, s.DB, 1, "sha_note", "Note", inbox, false, 100)
	if _, err := s.DB.Write.Exec(`
		INSERT INTO tags(system_id, id, name, slug, created_at, updated_at) VALUES
			(1, 1, 'बिजली बिल', 'tag-42', 0, 0),
			(1, 2, 'Café Santé', 'cafe-sante', 0, 0),
			(1, 3, 'paid', 'paid', 0, 0);
		INSERT INTO document_tags(document_id, tag_id) VALUES
			(?, 1), (?, 2), (?, 3), (?, 3)
	`, id, id, id, other); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/documents/", s.ListDocuments)
	mux.HandleFunc("GET /api/documents/{id}", s.GetDocument)
	get := func(path string, dst any) {
		t.Helper()
		w := systemsBoundaryRequest(mux, http.MethodGet, path, "", adminPrincipal(1))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
	type record struct {
		ID       int64             `json:"id"`
		Tags     []string          `json:"tags"`
		TagNames map[string]string `json:"tag_names"`
	}
	var page Envelope[record]
	get("/api/documents/?ordering=-created_at", &page)
	if len(page.Results) != 2 || page.Results[0].ID != id || page.Results[1].ID != other {
		t.Fatalf("unexpected rows: %+v", page.Results)
	}
	if row := page.Results[1]; !slices.Equal(row.Tags, []string{"paid"}) || row.TagNames != nil {
		t.Errorf("slug-only row: %+v", row)
	}
	var detail record
	get(fmt.Sprintf("/api/documents/%d", id), &detail)
	wantTags := []string{"cafe-sante", "paid", "tag-42"}
	wantNames := map[string]string{"cafe-sante": "Café Santé", "tag-42": "बिजली बिल"}
	for source, row := range map[string]record{"list": page.Results[0], "detail": detail} {
		if !slices.Equal(row.Tags, wantTags) || !maps.Equal(row.TagNames, wantNames) {
			t.Errorf("%s: tags=%v tag_names=%v", source, row.Tags, row.TagNames)
		}
	}
}
