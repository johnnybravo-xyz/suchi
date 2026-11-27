// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

const (
	phoneFolderID   = "11111111-1111-4111-8111-111111111111"
	tabletFolderID  = "22222222-2222-4222-8222-222222222222"
	strangerFolder  = "33333333-3333-4333-8333-333333333333"
	watchedRootPath = "/srv/scans"
)

func listWatchedFolders(t *testing.T, s *Server, principal *pluginapi.Principal) WatchedFoldersResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/watched-folders", nil)
	req = req.WithContext(auth.WithPrincipal(context.Background(), principal))
	w := httptest.NewRecorder()
	s.ListWatchedFolders(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got WatchedFoldersResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func putDeviceFolders(t *testing.T, s *Server, principal *pluginapi.Principal, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/device-folders", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(context.Background(), principal))
	w := httptest.NewRecorder()
	s.PutDeviceFolders(w, req)
	return w
}

func tokenPrincipal(user *pluginapi.Principal, tokenID int64) *pluginapi.Principal {
	p := *user
	p.Kind = "token"
	p.TokenID = tokenID
	p.TokenSystemID = 1
	p.Scopes = []string{"documents:read", "documents:write"}
	return &p
}

func TestWatchedFoldersFollowPairedTokens(t *testing.T) {
	s, d, owner := newUploadMetadataServer(t)
	seedUser(t, d, 2)
	if _, err := d.ExecWrite(t.Context(), `
		INSERT INTO api_tokens(id,system_id,user_id,name,token_hash,scopes,source,created_at) VALUES
		(10,1,1,'Pixel','hash-10','documents:read,documents:write','mobile_pairing',1),
		(11,1,1,'iPad','hash-11','documents:read,documents:write','mobile_pairing',2),
		(12,1,2,'Stranger','hash-12','documents:read,documents:write','mobile_pairing',3)
	`); err != nil {
		t.Fatal(err)
	}
	status := FSWatchSettingsStatus{Dir: watchedRootPath, OwnerEmail: "OWNER@example.test", Recursive: true}
	s.FSWatchSettingsReader = func(context.Context) (FSWatchSettingsStatus, error) { return status, nil }

	for tokenID, body := range map[int64]string{
		10: `{"folders":[{"id":"` + phoneFolderID + `","name":"Invoices","last_scan_at":1770000000}]}`,
		11: `{"folders":[{"id":"` + tabletFolderID + `","name":"Receipts","last_scan_at":null}]}`,
	} {
		if w := putDeviceFolders(t, s, tokenPrincipal(owner, tokenID), body); w.Code != http.StatusNoContent {
			t.Fatalf("put token %d status=%d body=%s", tokenID, w.Code, w.Body.String())
		}
	}
	stranger := &pluginapi.Principal{Kind: "user", UserID: 2, Email: "u2@t.local", Role: "member"}
	if w := putDeviceFolders(t, s, tokenPrincipal(stranger, 12),
		`{"folders":[{"id":"`+strangerFolder+`","name":"Private","last_scan_at":1}]}`); w.Code != http.StatusNoContent {
		t.Fatalf("stranger put status=%d body=%s", w.Code, w.Body.String())
	}

	got := listWatchedFolders(t, s, owner)
	if len(got.Server) != 1 || got.Server[0] != (ServerWatchedFolder{Path: watchedRootPath, Recursive: true}) {
		t.Fatalf("server folders = %+v", got.Server)
	}
	if len(got.Devices) != 2 || got.Devices[0].Name != "Pixel" || got.Devices[1].Name != "iPad" ||
		got.Devices[0].Folders[0].Name != "Invoices" || *got.Devices[0].Folders[0].LastScanAt != 1770000000 ||
		got.Devices[1].Folders[0].LastScanAt != nil {
		t.Fatalf("devices = %+v", got.Devices)
	}

	// Replacing with an empty list clears the app's folders.
	if w := putDeviceFolders(t, s, tokenPrincipal(owner, 11), `{"folders":[]}`); w.Code != http.StatusNoContent {
		t.Fatalf("clear status=%d body=%s", w.Code, w.Body.String())
	}
	// Signing out in the app revokes its token and hides its folders.
	if _, err := d.ExecWrite(t.Context(), `UPDATE api_tokens SET revoked_at = 5 WHERE id = 10`); err != nil {
		t.Fatal(err)
	}
	if got := listWatchedFolders(t, s, owner); len(got.Devices) != 0 {
		t.Fatalf("devices after clear and revoke = %+v", got.Devices)
	}
	// A revoked token can no longer report folders.
	if w := putDeviceFolders(t, s, tokenPrincipal(owner, 10), `{"folders":[]}`); w.Code != http.StatusNotFound {
		t.Fatalf("revoked put status=%d body=%s", w.Code, w.Body.String())
	}
	// Disconnecting the app on the web deletes its token and its folders.
	if _, err := d.ExecWrite(t.Context(), `DELETE FROM api_tokens WHERE id = 10`); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := d.Read.QueryRowContext(t.Context(), `SELECT count(*) FROM device_folders WHERE token_id = 10`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("folders after token delete = %d", remaining)
	}

	// Another user sees only their own app and not the owner's server folder.
	strangerView := listWatchedFolders(t, s, stranger)
	if len(strangerView.Server) != 0 || len(strangerView.Devices) != 1 || strangerView.Devices[0].Folders[0].ID != strangerFolder {
		t.Fatalf("stranger view = %+v", strangerView)
	}
	// The server folder is hidden when it files into another system.
	status.System = "S02"
	if got := listWatchedFolders(t, s, owner); len(got.Server) != 0 {
		t.Fatalf("other system server folders = %+v", got.Server)
	}
	// A broken server folder setting still lists the apps' folders.
	s.FSWatchSettingsReader = func(context.Context) (FSWatchSettingsStatus, error) {
		return FSWatchSettingsStatus{}, errors.New("fswatch owner: disabled")
	}
	if got := listWatchedFolders(t, s, stranger); len(got.Server) != 0 || len(got.Devices) != 1 {
		t.Fatalf("view with broken server folder = %+v", got)
	}
}

func TestPutDeviceFoldersRejectsSessionsAndBadInput(t *testing.T) {
	s, d, owner := newUploadMetadataServer(t)
	if _, err := d.ExecWrite(t.Context(), `
		INSERT INTO api_tokens(id,system_id,user_id,name,token_hash,scopes,source,created_at)
		VALUES (10,1,1,'Pixel','hash-10','documents:read,documents:write','mobile_pairing',1)
	`); err != nil {
		t.Fatal(err)
	}
	if w := putDeviceFolders(t, s, owner, `{"folders":[]}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "token_required") {
		t.Fatalf("session put status=%d body=%s", w.Code, w.Body.String())
	}
	for name, body := range map[string]string{
		"missing list": `{}`,
		"bad id":       `{"folders":[{"id":"x","name":"A","last_scan_at":1}]}`,
		"duplicate":    `{"folders":[{"id":"` + phoneFolderID + `","name":"A"},{"id":"` + phoneFolderID + `","name":"B"}]}`,
		"blank name":   `{"folders":[{"id":"` + phoneFolderID + `","name":" "}]}`,
		"bad time":     `{"folders":[{"id":"` + phoneFolderID + `","name":"A","last_scan_at":0}]}`,
	} {
		if w := putDeviceFolders(t, s, tokenPrincipal(owner, 10), body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s", name, w.Code, w.Body.String())
		}
	}
}
