// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
)

func TestDocumentFolders(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	if _, err := s.DB.Write.Exec(`UPDATE documents SET jd_category_id=111 WHERE id IN (102,104)`); err != nil {
		t.Fatal(err)
	}
	check := func(system string, status int, want map[int64]int) {
		t.Helper()
		w := systemsBoundaryRequest(mux, "GET", "/api/documents/folders?system="+system, "", memberPrincipal(5))
		var got map[int64]int
		if w.Code != status || (want != nil && (json.Unmarshal(w.Body.Bytes(), &got) != nil || !maps.Equal(got, want))) {
			t.Fatalf("%s: got %d %s, want %d %v", system, w.Code, w.Body, status, want)
		}
	}
	w := systemsBoundaryRequest(mux, "GET", "/api/documents/folders?system=S01", "", adminPrincipal(1))
	if w.Code != http.StatusOK {
		t.Fatalf("admin folders: %d %s", w.Code, w.Body)
	}
	check("S01", http.StatusOK, map[int64]int{101: 2})
	check("S02", http.StatusNotFound, nil)
	if _, err := s.DB.Write.Exec(`UPDATE documents SET version_family_key='v:22222222222222222222222222222222' WHERE id IN (101,103)`); err != nil {
		t.Fatal(err)
	}
	check("S01", http.StatusOK, map[int64]int{101: 1})
	if _, err := s.DB.Write.Exec(`UPDATE users SET capabilities='[]' WHERE id=5`); err != nil {
		t.Fatal(err)
	}
	check("S01", http.StatusOK, map[int64]int{101: 1})
}
