// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
)

func newACLServer(t *testing.T) (*Server, int64) {
	t.Helper()
	d := openTestDB(t)
	s := &Server{
		DB:    d,
		Log:   slog.New(slog.NewTextHandler(os.Stderr, nil)),
		Authz: authz.ACLAuthorizer{DB: d},
	}
	seedMember(t, s, 1, `[]`)
	seedMember(t, s, 2, `[]`)
	seedUser(t, d, 3)
	inbox := seedStatsJDInbox(t, d)
	return s, seedStatsDoc(t, d, 1, "acl_test_sha", "ACL test", inbox, false, 1)
}

func aclMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/acls/{kind}/{id}", s.ListGrants)
	mux.HandleFunc("PUT /api/acls/{kind}/{id}", s.PutGrant)
	mux.HandleFunc("DELETE /api/acls/{kind}/{id}", s.DeleteGrant)
	return mux
}

func doACL(t *testing.T, s *Server, method, path, body string, p *pluginapi.Principal) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	if p != nil {
		ctx = auth.WithPrincipal(ctx, p)
	}
	var requestBody io.Reader = http.NoBody
	if body != "" {
		requestBody = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, requestBody).WithContext(ctx)
	rec := httptest.NewRecorder()
	aclMux(s).ServeHTTP(rec, req)
	return rec
}

func TestACLManagementOwnerAdminAndRecipient(t *testing.T) {
	s, docID := newACLServer(t)
	path := "/api/acls/document/" + strconv.FormatInt(docID, 10)
	body := `{"principal_kind":"user","principal_id":2,"perm_bits":7}`

	rec := doACL(t, s, http.MethodPut, path, body, memberPrincipal(1))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doACL(t, s, http.MethodGet, path, "", memberPrincipal(1))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Results    []authz.Grant           `json:"results"`
		Principals []authz.PrincipalOption `json:"principals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 1 || len(response.Principals) < 3 {
		t.Fatalf("unexpected ACL response: %+v", response)
	}

	rec = doACL(t, s, http.MethodGet, path, "", memberPrincipal(2))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("full-control recipient GET status=%d, want 403", rec.Code)
	}
	rec = doACL(t, s, http.MethodDelete, path+"?principal_kind=user&principal_id=2", "", memberPrincipal(2))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("full-control recipient DELETE status=%d, want 403", rec.Code)
	}
	rec = doACL(t, s, http.MethodDelete, path+"?principal_kind=user&principal_id=2", "", adminPrincipal(3))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin DELETE status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestACLGrantAuditTracksOnlyCommittedChanges(t *testing.T) {
	s, docID := newACLServer(t)
	path := "/api/acls/document/" + strconv.FormatInt(docID, 10)
	change := func(bits, want int) {
		t.Helper()
		method, url, body := "DELETE", path+"?principal_kind=user&principal_id=2", ""
		if bits != 0 {
			method, url = "PUT", path
			body = `{"principal_kind":"user","principal_id":2,"perm_bits":` + strconv.Itoa(bits) + `}`
		}
		w := doACL(t, s, method, url, body, memberPrincipal(1))
		if w.Code != want {
			t.Fatalf("%s bits=%d: %d %s", method, bits, w.Code, w.Body.String())
		}
	}
	change(1, http.StatusOK)
	if _, err := s.DB.Write.Exec(`CREATE TRIGGER fail_acl BEFORE INSERT ON audit_events
		BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	change(1, http.StatusOK)
	change(7, http.StatusInternalServerError)
	change(0, http.StatusInternalServerError)
	grants, err := authz.NewStore(s.DB).ListGrants(t.Context(), "document", docID)
	if err != nil || len(grants) != 1 || grants[0].PermBits != 1 {
		t.Fatalf("failed grant edit or deletion changed access: %+v err=%v", grants, err)
	}
	if _, err := s.DB.Write.Exec(`DROP TRIGGER fail_acl`); err != nil {
		t.Fatal(err)
	}
	change(3, http.StatusOK)
	change(0, http.StatusNoContent)
	change(0, http.StatusNoContent)
	var trail string
	if err := s.DB.Read.QueryRow(`
		SELECT group_concat(action || ':' || coalesce(json_extract(before_json,'$.perm_bits'),0)
			|| '>' || coalesce(json_extract(after_json,'$.perm_bits'),0), ',' ORDER BY id)
		FROM audit_events WHERE actor_id=1 AND object_kind='document' AND object_id=? AND system_id IS NULL
			AND json_extract(coalesce(after_json,before_json),'$.system_id')=1
			AND json_extract(coalesce(after_json,before_json),'$.principal_kind')='user'
			AND json_extract(coalesce(after_json,before_json),'$.principal_id')=2
	`, docID).Scan(&trail); err != nil || trail != "acl.granted:0>1,acl.updated:1>3,acl.revoked:3>0" {
		t.Fatalf("grant audit=%q err=%v", trail, err)
	}
}

func TestACLWriteValidation(t *testing.T) {
	s, docID := newACLServer(t)
	path := "/api/acls/document/" + strconv.FormatInt(docID, 10)
	for _, tc := range []struct {
		name string
		path string
		body string
		want int
	}{
		{name: "bad mask", path: path, body: `{"principal_kind":"user","principal_id":2,"perm_bits":2}`, want: http.StatusBadRequest},
		{name: "missing principal", path: path, body: `{"principal_kind":"user","principal_id":999,"perm_bits":1}`, want: http.StatusBadRequest},
		{name: "missing object", path: "/api/acls/document/999", body: `{"principal_kind":"user","principal_id":2,"perm_bits":1}`, want: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doACL(t, s, http.MethodPut, tc.path, tc.body, memberPrincipal(1))
			if rec.Code != tc.want {
				t.Fatalf("status=%d body=%s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}
