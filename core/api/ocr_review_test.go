// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func TestOCRReview(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedSystemsBoundary(t, s)
	exec := func(query string) {
		t.Helper()
		if _, err := s.DB.Write.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT OR IGNORE INTO jd_system_members(system_id,user_id,created_at) VALUES(1,5,0),(1,6,0);
		INSERT INTO sessions(id,user_id,created_at,expires_at,last_seen_at) VALUES('editor',5,0,unixepoch()+600,0),('viewer',6,0,unixepoch()+600,0);
		INSERT INTO object_acls(object_kind,object_id,principal_kind,principal_id,perm_bits,created_at) VALUES('document',103,'user',6,1,0);
		UPDATE documents SET content='existing text barcode:receipt-123', extraction_note='partial' WHERE id=103;
		INSERT INTO ocr_reviews(id,document_id,content) VALUES(7,103,'replacement text')`)
	editor, viewer := memberPrincipal(5), memberPrincipal(6)
	editor.SessionID, viewer.SessionID = "editor", "viewer"
	token := &pluginapi.Principal{Kind: "token", TokenID: 1, UserID: 5, Role: "member", Scopes: []string{"documents:read", "documents:write"}}
	const detail = "/api/documents/103"
	const review = detail + "/ocr-review"
	request := func(p *pluginapi.Principal, path, body string, want int) string {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		w := systemsBoundaryRequest(mux, method, path+"?system=S01", body, p)
		if w.Code != want {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	checkList := func(p *pluginapi.Principal, want int64) {
		t.Helper()
		body := request(p, "/api/documents/", "", 200)
		var page Envelope[DocumentListRow]
		if err := json.Unmarshal([]byte(body), &page); err != nil || strings.Contains(body, "replacement text") {
			t.Fatal(body)
		}
		for _, row := range page.Results {
			if row.ID == 103 {
				if row.OCRReviewID != want || (want == 0 && strings.Contains(body, "ocr_review_id")) {
					t.Fatal(body)
				}
				return
			}
		}
		t.Fatalf("missing visible document 103: %s", body)
	}
	checkList(editor, 7)
	for p, status := range map[*pluginapi.Principal]int{viewer: 404, token: 401} {
		checkList(p, 0)
		body := request(p, detail, "", 200)
		if strings.Contains(body, "ocr_review_id") || strings.Contains(body, "replacement text") {
			t.Fatal(body)
		}
		request(p, review, "", status)
		request(p, review, `{"id":7,"accept":true}`, status)
	}
	check := func(id int64, content, source, note string) {
		t.Helper()
		var d DocumentDetail
		if err := json.Unmarshal([]byte(request(editor, detail, "", 200)), &d); err != nil {
			t.Fatal(err)
		}
		if d.OCRReviewID != id || d.Content != content || d.ContentSource != source || d.ExtractionNote != note {
			t.Fatalf("detail: id=%d content=%q source=%q note=%q", d.OCRReviewID, d.Content, d.ContentSource, d.ExtractionNote)
		}
	}
	check(7, "existing text barcode:receipt-123", "", "partial")
	var candidate struct {
		ID      int64
		Content string
	}
	if err := json.Unmarshal([]byte(request(editor, review, "", 200)), &candidate); err != nil || candidate.ID != 7 || candidate.Content != "replacement text" {
		t.Fatalf("candidate: %+v, err=%v", candidate, err)
	}
	request(editor, review, `{"id":7}`, 400)
	exec(`INSERT OR REPLACE INTO ocr_reviews(document_id,content) VALUES(103,'new proposal')`)
	request(editor, review, `{"id":7,"accept":true}`, 409)
	check(8, "existing text barcode:receipt-123", "", "partial")
	for _, job := range []string{"'post-ingest','pending'", "'post-classify','running'"} {
		exec(`DELETE FROM jobs WHERE doc_id=103;
			INSERT INTO jobs(system_id,doc_id,kind,state,next_run_at,created_at,updated_at)
			VALUES(1,103,` + job + `,0,0,0)`)
		if body := request(editor, review, `{"id":8,"accept":true}`, 409); !strings.Contains(body, "document_processing") {
			t.Fatal(body)
		}
		check(8, "existing text barcode:receipt-123", "", "partial")
	}
	request(editor, review, `{"id":8,"accept":false}`, 204)
	exec(`DELETE FROM jobs WHERE doc_id=103 AND kind='post-classify'`)
	check(0, "existing text barcode:receipt-123", "", "partial")
	checkList(editor, 0)
	exec(`INSERT INTO ocr_reviews(document_id,content) VALUES(103,'final proposal')`)
	request(editor, review, `{"id":9,"accept":true}`, 204)
	check(0, "final proposal", "server", "")
	request(editor, review, "", 404)
	request(editor, review, `{"id":9,"accept":true}`, 409)
	var followups int
	if err := s.DB.Read.QueryRow(`SELECT count(*) FROM jobs j JOIN documents d ON d.id=j.doc_id
		WHERE j.kind='post-ingest' AND j.doc_id=103 AND j.system_id=d.system_id AND j.state='pending'
		AND json_extract(j.payload,'$.accepted_ocr_sha256')=?`, fmt.Sprintf("%x", sha256.Sum256([]byte("final proposal")))).Scan(&followups); err != nil || followups != 1 {
		t.Fatalf("accepted OCR follow-ups: %d, err=%v", followups, err)
	}
	var events int
	if err := s.DB.Read.QueryRow(`SELECT count(*) FROM audit_events WHERE action='document.ocr_review' AND object_id=103
		AND actor_id=5 AND coalesce(before_json,'') NOT LIKE '%text%' AND after_json NOT LIKE '%proposal%'
		AND ((json_extract(after_json,'$.review_id')=8 AND json_extract(after_json,'$.accepted')=0)
		  OR (json_extract(after_json,'$.review_id')=9 AND json_extract(after_json,'$.accepted')=1))`).Scan(&events); err != nil || events != 2 {
		t.Fatalf("audit events: %d, err=%v", events, err)
	}
}
