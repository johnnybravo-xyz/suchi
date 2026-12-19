// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"

	"github.com/johnnybravo-xyz/suchi/core/auth"
)

func TestSearchRanksBeforeBuildingSnippets(t *testing.T) {
	s := newChatTestServer(t)
	query := "EXPLAIN " + searchFTSPageSQL(" WHERE d.trashed_at IS NULL", false)
	rows, err := s.DB.Read.QueryContext(context.Background(), query,
		bm25TitleWeight, bm25ContentWeight, "needle*", recencyBoost, float64(recencyHalfLifeS), 25, 0, true, "needle*")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seenReturn := false
	seenRankedRewind := false
	snippets := 0
	for rows.Next() {
		var addr, p1, p2, p3, p5 int
		var opcode string
		var p4, comment any
		if err := rows.Scan(&addr, &opcode, &p1, &p2, &p3, &p4, &p5, &comment); err != nil {
			t.Fatal(err)
		}
		if opcode == "Return" {
			seenReturn = true
		}
		if seenReturn && opcode == "Rewind" {
			seenRankedRewind = true
		}
		if opcode == "Function" && strings.Contains(fmt.Sprint(p4), "snippet(") {
			snippets++
			if !seenRankedRewind {
				t.Fatalf("snippet opcode %d precedes the bounded ranked-row loop", addr)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if snippets != 1 || !seenRankedRewind {
		t.Fatalf("unexpected query bytecode: snippets=%d ranked_rewind=%t", snippets, seenRankedRewind)
	}
}

func TestSearchFTSPaginationKeepsStableSnippets(t *testing.T) {
	s := newChatTestServer(t)
	for id := int64(1); id <= 3; id++ {
		seedChatDoc(t, s, id, 1, fmt.Sprintf("Record %d", id), "needle evidence", "public", false)
	}
	req := httptest.NewRequest(http.MethodGet,
		"/api/search/?q=needle&page=2&page_size=1&recency=off", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))
	rec := httptest.NewRecorder()
	s.Search(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out Envelope[SearchHit]
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 3 || len(out.Results) != 1 || out.Results[0].ID != 2 {
		t.Fatalf("unexpected page: %+v", out)
	}
	if !strings.Contains(out.Results[0].Snippet, "<mark>needle</mark>") {
		t.Fatalf("snippet=%q", out.Results[0].Snippet)
	}
}

func TestSearchWithoutSnippetsKeepsRankedPages(t *testing.T) {
	s := newChatTestServer(t)
	seedMultilingualDocs(t, s)
	path := "/api/search/?q=invoice&recency=off&page_size=1&include_snippets=0"
	// The word match comes first, then the substring-only match via the next link.
	for _, id := range []int64{5, 8} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))
		rec := httptest.NewRecorder()
		s.Search(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var page Envelope[SearchHit]
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Count != 2 || len(page.Results) != 1 || page.Results[0].ID != id || page.Results[0].Snippet != "" {
			t.Fatalf("unexpected page for %s: %+v", path, page)
		}
		path = page.Next
	}
}

func TestSearchTotalsCoverEveryPage(t *testing.T) {
	s := newChatTestServer(t)
	for id := int64(1); id <= 3; id++ {
		seedChatDoc(t, s, id, 1, fmt.Sprintf("Record %d", id), "needle evidence", "public", false)
	}
	for _, tc := range []struct {
		name, query string
		page, rows  int
	}{
		{"text first page", "needle", 1, 1},
		{"text past the end", "needle", 9, 0},
		{"filters only", "version:all", 2, 1},
		{"filters only past the end", "version:all", 9, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf(
				"/api/search/?q=%s&page=%d&page_size=1", url.QueryEscape(tc.query), tc.page), nil)
			req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))
			rec := httptest.NewRecorder()
			s.Search(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var out Envelope[SearchHit]
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Count != 3 || len(out.Results) != tc.rows {
				t.Fatalf("count=%d rows=%d, want 3 and %d", out.Count, len(out.Results), tc.rows)
			}
		})
	}
}

func TestListDocumentsTotalsCoverEveryPage(t *testing.T) {
	s := newChatTestServer(t)
	for id := int64(1); id <= 3; id++ {
		seedChatDoc(t, s, id, 1, fmt.Sprintf("Record %d", id), "needle evidence", "public", false)
	}
	for _, tc := range []struct {
		name, query string
		page, rows  int
	}{
		{"text first page", "needle", 1, 1},
		{"text past the end", "needle", 9, 0},
		{"plain list", "", 2, 1},
		{"plain list past the end", "", 9, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf(
				"/api/documents/?q=%s&page=%d&page_size=1", url.QueryEscape(tc.query), tc.page), nil)
			req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))
			rec := httptest.NewRecorder()
			s.ListDocuments(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var out Envelope[DocumentListRow]
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Count != 3 || len(out.Results) != tc.rows {
				t.Fatalf("count=%d rows=%d, want 3 and %d", out.Count, len(out.Results), tc.rows)
			}
		})
	}
}

func TestSearchMatchesOnlySelectedVersionRows(t *testing.T) {
	s := newChatTestServer(t)
	seedChatDoc(t, s, 40, 1, "Older", "historicalneedle", "public", false)
	seedChatDoc(t, s, 41, 1, "Current", "current content", "public", false)
	const family = "v:33333333333333333333333333333333"
	if _, err := s.DB.Write.Exec(`
		UPDATE documents
		SET version_family_key=?,
		    previous_version_id=CASE id WHEN 41 THEN 40 ELSE previous_version_id END
		WHERE id IN (40,41)
	`, family); err != nil {
		t.Fatal(err)
	}

	search := func(query string) Envelope[SearchHit] {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet,
			"/api/search/?recency=off&q="+url.QueryEscape(query), nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))
		rec := httptest.NewRecorder()
		s.Search(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("query %q status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		var out Envelope[SearchHit]
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if out := search("historicalneedle"); out.Count != 0 {
		t.Fatalf("older text appeared in latest search: %+v", out)
	}
	if out := search("version:all historicalneedle"); out.Count != 1 ||
		len(out.Results) != 1 || out.Results[0].ID != 40 {
		t.Fatalf("all-version search=%+v", out)
	}
}

func TestSearchRecencyPaginationAppliesFiltersAndACLBeforeLimit(t *testing.T) {
	s := newListServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	seedMember(t, s, 2, `[]`)
	granted := seedStatsDoc(t, s.DB, 1, "search-granted", "Needle granted", inbox, false, 100)
	owned := seedStatsDoc(t, s.DB, 2, "search-owned", "Needle owned", inbox, false, 200)
	seedStatsDoc(t, s.DB, 1, "search-hidden", "Needle hidden", inbox, false, 300)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		UPDATE documents SET sensitivity = 'internal';
		INSERT INTO object_acls(object_kind, object_id, principal_kind, principal_id, perm_bits, created_at)
		VALUES ('document', ?, 'user', 2, 1, 0)`, granted); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/search/?q=needle&sensitivity=internal&page=2&page_size=1", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), memberPrincipal(2)))
	rec := httptest.NewRecorder()
	s.Search(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out Envelope[SearchHit]
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 2 || len(out.Results) != 1 || out.Results[0].ID != granted {
		t.Fatalf("unexpected filtered page: %+v; owned=%d", out, owned)
	}
}

func TestSearchNegatedArchiveNumberIncludesUnnumberedDocuments(t *testing.T) {
	s := newListServer(t)
	numbered, unnumbered := seedRichQueryData(t, s)
	if _, err := s.DB.Write.Exec(`UPDATE documents SET archive_serial_number=42 WHERE id=?`, numbered); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"-asn:42", "-asn:>40", "annual -asn:42"} {
		code, hits, body := doSearch(t, s, query, adminPrincipal(1))
		if code != http.StatusOK || hits.Count != 1 || len(hits.Results) != 1 || hits.Results[0].ID != unnumbered {
			t.Fatalf("search %q: status=%d hits=%+v body=%v", query, code, hits, body)
		}
		code, rows, count := doList(t, s, "/api/documents/?q="+url.QueryEscape(query), adminPrincipal(1))
		if code != http.StatusOK || count != 1 || len(rows) != 1 || rows[0].ID != unnumbered {
			t.Fatalf("documents %q: status=%d count=%d rows=%+v", query, code, count, rows)
		}
	}
}

func TestSearchRecencyCapsFutureSourceDates(t *testing.T) {
	s := newChatTestServer(t)
	seedChatDoc(t, s, 1, 1, "One", "quarterly statement", "public", false)
	seedChatDoc(t, s, 2, 1, "Two", "quarterly statement", "public", false)
	if _, err := s.DB.Write.Exec(`UPDATE documents SET created_at = unixepoch() + id * 20 * 86400`); err != nil {
		t.Fatal(err)
	}
	code, hits, body := doSearch(t, s, "statement", adminPrincipal(1))
	if code != http.StatusOK || len(hits.Results) != 2 || hits.Results[0].Rank != hits.Results[1].Rank {
		t.Fatalf("future dates should receive the same boost: status=%d hits=%+v body=%v", code, hits, body)
	}
}

func TestSearchAutocompleteRespectsLimitAndNegation(t *testing.T) {
	s := newListServer(t)
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"is:", 1},
		{"date-role:", 1},
		{"-ve", 0},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/autocomplete/?limit=1&q="+url.QueryEscape(tc.query), nil)
		rec := httptest.NewRecorder()
		s.Autocomplete(rec, req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1))))
		var out struct {
			Results []AutocompleteSuggestion `json:"results"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Results) != tc.want {
			t.Fatalf("autocomplete %q: status=%d body=%s", tc.query, rec.Code, rec.Body)
		}
	}
}

func TestSearchMalformedQueryReturnsBadRequest(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{
		DB:  openTestDB(t),
		Log: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	seedUser(t, s.DB, 1)
	secrets := []string{
		"privateocrphrase", "secretfilenamepdf",
		"bearertokenvalue", "documentcontentvalue",
	}
	raw := strings.Join(secrets, " ") + ` "`
	req := httptest.NewRequest(http.MethodGet, "/api/search/?q="+url.QueryEscape(raw), nil)
	req = req.WithContext(auth.WithPrincipal(context.Background(), adminPrincipal(1)))
	rec := httptest.NewRecorder()

	s.Search(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"bad_query"`) {
		t.Fatalf("status=%d body=%s logs=%s", rec.Code, rec.Body.String(), logs.String())
	}
	for _, secret := range secrets {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("query log leaked %q: %s", secret, logs.String())
		}
	}
	if !strings.Contains(logs.String(), "query_sha256=") {
		t.Fatalf("query log omitted one-way correlation hash: %s", logs.String())
	}
}

func TestSearchSuppressesSensitiveSnippets(t *testing.T) {
	d := openTestDB(t)
	inbox := seedStatsJDInbox(t, d)
	publicID := seedStatsDoc(t, d, 1, "public-sha", "Public", inbox, false, 100)
	confidentialID := seedStatsDoc(t, d, 1, "confidential-sha", "Confidential", inbox, false, 200)
	restrictedID := seedStatsDoc(t, d, 1, "restricted-sha", "Restricted", inbox, false, 300)
	for _, item := range []struct {
		id          int64
		content     string
		sensitivity string
	}{
		{id: publicID, content: "archiveword public excerpt", sensitivity: "public"},
		{id: confidentialID, content: "archiveword confidential excerpt", sensitivity: "confidential"},
		{id: restrictedID, content: "archiveword restricted excerpt", sensitivity: "restricted"},
	} {
		if _, err := d.ExecWrite(context.Background(), `
			UPDATE documents SET content = ?, sensitivity = ? WHERE id = ?
		`, item.content, item.sensitivity, item.id); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{DB: d, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
	req := httptest.NewRequest(http.MethodGet, "/api/search/?q=archiveword&recency=off", nil)
	req = req.WithContext(auth.WithPrincipal(context.Background(), adminPrincipal(1)))
	rec := httptest.NewRecorder()
	s.Search(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Results []SearchHit `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Results) != 3 {
		t.Fatalf("results=%+v", envelope.Results)
	}
	for _, hit := range envelope.Results {
		switch hit.ID {
		case publicID:
			if hit.Sensitivity != "public" || hit.Snippet == "" ||
				!strings.Contains(hit.Snippet, "archiveword") {
				t.Fatalf("public hit=%+v", hit)
			}
		case confidentialID:
			if hit.Sensitivity != "confidential" || hit.Snippet != "" {
				t.Fatalf("confidential hit=%+v", hit)
			}
		case restrictedID:
			if hit.Sensitivity != "restricted" || hit.Snippet != "" {
				t.Fatalf("restricted hit=%+v", hit)
			}
		default:
			t.Fatalf("unexpected hit=%+v", hit)
		}
	}
}

func TestSearchRequiresDocumentsReadScope(t *testing.T) {
	s := &Server{
		DB:  openTestDB(t),
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	seedUser(t, s.DB, 1)
	request := func(scopes []string) *httptest.ResponseRecorder {
		t.Helper()
		principal := &pluginapi.Principal{Kind: "token", UserID: 1, Role: "admin", Scopes: scopes}
		req := httptest.NewRequest(http.MethodGet, "/api/search/?q=", nil)
		req = req.WithContext(auth.WithPrincipal(context.Background(), principal))
		rec := httptest.NewRecorder()
		s.Search(rec, req)
		return rec
	}

	denied := request([]string{auth.ScopeEventsRead})
	if denied.Code != http.StatusForbidden || !strings.Contains(denied.Body.String(), `"code":"insufficient_scope"`) {
		t.Fatalf("missing scope status=%d body=%s", denied.Code, denied.Body.String())
	}
	allowed := request([]string{auth.ScopeDocumentsRead})
	if allowed.Code != http.StatusOK {
		t.Fatalf("read scope status=%d body=%s", allowed.Code, allowed.Body.String())
	}
}

func TestSearchValidatesLanguageFilter(t *testing.T) {
	s := &Server{
		DB:  openTestDB(t),
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	seedUser(t, s.DB, 1)
	request := func(rawURL string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, rawURL, nil)
		req = req.WithContext(auth.WithPrincipal(context.Background(), adminPrincipal(1)))
		rec := httptest.NewRecorder()
		s.Search(rec, req)
		return rec
	}

	for _, rawURL := range []string{
		"/api/search/?q=needle&lang=en-US",
		"/api/search/?q=needle&lang=%C3%A9%C3%A9",
		"/api/search/?q=needle&lang=12",
		"/api/search/?q=needle&lang=abcd",
		"/api/search/?q=&lang=en-US",
	} {
		rec := request(rawURL)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"bad_lang"`) {
			t.Fatalf("url=%s status=%d body=%s", rawURL, rec.Code, rec.Body.String())
		}
	}

	if rec := request("/api/search/?q=&lang=%20DE%20"); rec.Code != http.StatusOK {
		t.Fatalf("normalized language status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSearchFacetIDLimits(t *testing.T) {
	s := &Server{
		DB:  openTestDB(t),
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	seedUser(t, s.DB, 1)
	request := func(field, raw string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet,
			"/api/search/?q=needle&"+field+"="+raw, nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))
		rec := httptest.NewRecorder()
		s.Search(rec, req)
		return rec
	}

	for _, test := range []struct {
		field string
		code  string
	}{
		{"tags__id__in", "bad_tags"},
		{"correspondents__id__in", "bad_correspondents"},
	} {
		for _, raw := range []string{testCSVRange(100), testRepeatedCSV(1, 100)} {
			if rec := request(test.field, raw); rec.Code != http.StatusOK {
				t.Fatalf("%s accepted boundary status=%d body=%s", test.field, rec.Code, rec.Body.String())
			}
		}
		for _, raw := range []string{testCSVRange(101), testRepeatedCSV(1, 101)} {
			rec := request(test.field, raw)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("%s oversized status=%d body=%s", test.field, rec.Code, rec.Body.String())
			}
		}
	}
}
