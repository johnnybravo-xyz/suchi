// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func hashLookupRequest(t *testing.T, body string, principal *pluginapi.Principal) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/documents/hash-lookup", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req.WithContext(auth.WithPrincipal(context.Background(), principal))
}

func TestHashLookupReportsOnlyCallerOwnedHashesInSystem(t *testing.T) {
	s, d, principal := newUploadMetadataServer(t)
	seedUser(t, d, 2)
	live := strings.Repeat("a", 64)
	trashed := strings.Repeat("b", 64)
	otherOwner := strings.Repeat("c", 64)
	otherSystem := strings.Repeat("d", 64)
	missing := strings.Repeat("e", 64)
	if _, err := d.ExecWrite(t.Context(), `
		INSERT INTO jd_systems(id,code,name,taxonomy,created_at,updated_at) VALUES (2,'S02','Other','jd',0,0);
		INSERT INTO jd_areas(system_id,code_start,code_end,name,position) VALUES (2,10,19,'Other area',0);
		INSERT INTO jd_categories(id,system_id,area_start,code,name,system) VALUES (201,2,10,11,'Other filing',1);
		INSERT INTO documents(system_id,owner_id,original_blob,original_size,title,jd_category_id,created_at,updated_at,trashed_at) VALUES
		(1,1,?,1,'Live',1,0,0,NULL),
		(1,1,?,1,'Trashed',1,0,0,5),
		(1,2,?,1,'Someone else',1,0,0,NULL),
		(2,1,?,1,'Other system',201,0,0,NULL)
	`, live, trashed, otherOwner, otherSystem); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(HashLookupRequest{SHA256: []string{missing, trashed, live, otherOwner, otherSystem}})
	w := httptest.NewRecorder()
	s.HashLookup(w, hashLookupRequest(t, string(body), principal))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got HashLookupResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Known, ",") != live+","+trashed {
		t.Fatalf("known=%v", got.Known)
	}
}

func TestHashLookupRejectsBadInput(t *testing.T) {
	s, _, principal := newUploadMetadataServer(t)
	tooMany := make([]string, hashLookupMaxHashes+1)
	for i := range tooMany {
		tooMany[i] = strings.Repeat("a", 64)
	}
	tooManyBody, _ := json.Marshal(HashLookupRequest{SHA256: tooMany})
	for name, body := range map[string]string{
		"empty":     `{"sha256":[]}`,
		"uppercase": `{"sha256":["` + strings.Repeat("A", 64) + `"]}`,
		"short":     `{"sha256":["abc"]}`,
		"too many":  string(tooManyBody),
	} {
		w := httptest.NewRecorder()
		s.HashLookup(w, hashLookupRequest(t, body, principal))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"bad_sha256"`) {
			t.Errorf("%s: status=%d body=%s", name, w.Code, w.Body.String())
		}
	}
}

func TestHashLookupRequiresDocumentsRead(t *testing.T) {
	s, _, principal := newUploadMetadataServer(t)
	principal.Kind = "token"
	principal.Scopes = []string{"events:read"}
	w := httptest.NewRecorder()
	s.HashLookup(w, hashLookupRequest(t, `{"sha256":["`+strings.Repeat("a", 64)+`"]}`, principal))
	if w.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}
