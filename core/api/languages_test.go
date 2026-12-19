// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
)

func TestDocumentLanguageFilterAliases(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	if _, err := s.DB.Write.Exec(`
		UPDATE documents SET languages=',hin,' WHERE id IN (101,102,104,201);
		UPDATE documents SET languages=',hi,kok,' WHERE id=103;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		count int
	}{
		{"search/?lang=hi", 2},
		{"search/?lang=HIN&page_size=1", 2},
		{"search/?q=lang:hin", 2},
		{"search/?q=needle&lang=hi", 2},
		{"search/?q=-lang:hi", 0},
		{"search/?q=lang:ko", 0},
		{"search/?q=lang:kok", 1},
		{"search/?q=", 0},
		{"documents/?lang=hin", 2},
		{"documents/?q=-lang:kok", 1},
	} {
		rec := systemsBoundaryRequest(mux, http.MethodGet, "/api/"+tc.query+"&system=S01", "", memberPrincipal(5))
		var result searchResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Count != tc.count {
			t.Fatalf("%s: want %d, got %d %s", tc.query, tc.count, rec.Code, rec.Body)
		}
	}
}

func TestPatchDocumentLanguagesPreservesLocks(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	for _, tc := range []struct {
		input  string
		status int
		want   string
	}{
		{`["hi","HIN","kok"]`, 200, ",hi,kok,"},
		{`"Hindi"`, 400, ",hi,kok,"},
		{`["en","bad code"]`, 400, ",hi,kok,"},
		{`[null]`, 400, ",hi,kok,"},
		{`""`, 200, ""},
		{`"deu,en"`, 200, ",de,en,"},
		{`[]`, 200, ""},
	} {
		rec := systemsBoundaryRequest(mux, http.MethodPatch, "/api/documents/101?system=S01",
			`{"languages":`+tc.input+`}`, adminPrincipal(1))
		var stored string
		var locked bool
		if err := s.DB.Read.QueryRow(`SELECT languages,languages_locked FROM documents WHERE id=101`).Scan(&stored, &locked); err != nil {
			t.Fatal(err)
		}
		if rec.Code != tc.status || stored != tc.want || locked != (tc.want != "") {
			t.Fatalf("PATCH %s: %d %s, stored=%q locked=%t", tc.input, rec.Code, rec.Body, stored, locked)
		}
	}
}

func TestListLanguagesCountsOnlyVisibleDocuments(t *testing.T) {
	s := newStatsServer(t)
	category := seedStatsJDInbox(t, s.DB)
	now := int64(1)
	hidden := seedStatsDoc(t, s.DB, 1, "hidden-language", "hidden", category, false, now)
	owned := seedStatsDoc(t, s.DB, 2, "owned-language", "owned", category, false, now)
	granted := seedStatsDoc(t, s.DB, 3, "granted-language", "granted", category, false, now)
	older := seedStatsDoc(t, s.DB, 2, "old-language", "older", category, false, now)
	head := seedStatsDoc(t, s.DB, 2, "new-language", "newest", category, false, now)
	if _, err := s.DB.Write.Exec(`UPDATE documents SET version_family_key='v:22222222222222222222222222222222' WHERE id IN (?,?)`, older, head); err != nil {
		t.Fatal(err)
	}
	for id, languages := range map[int64]string{
		hidden:  ",de,",
		older:   ",hi,",
		head:    ",en,fra,",
		owned:   ",eng,en,",
		granted: ",en,fra,",
	} {
		if _, err := s.DB.ExecWrite(context.Background(),
			`UPDATE documents SET languages = ? WHERE id = ?`, languages, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.ExecWrite(context.Background(), `
		INSERT INTO object_acls(
			object_kind, object_id, principal_kind, principal_id,
			perm_bits, created_at, created_by
		) VALUES ('document', ?, 'user', 2, ?, 1, 1)
	`, granted, int(authz.PermView)); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/languages/", nil)
	request = request.WithContext(auth.WithPrincipal(request.Context(), memberPrincipal(2)))
	s.ListLanguages(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var response LanguagesResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	want := []LanguageCount{{Code: "en", Count: 3}, {Code: "fr", Count: 2}}
	if !reflect.DeepEqual(response.Languages, want) {
		t.Fatalf("languages=%v, want %v", response.Languages, want)
	}
}
