// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	suchicrypto "github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/visionocr"
)

func TestVisionOCRSettings(t *testing.T) {
	s := newBulkServer(t)
	key, err := suchicrypto.LoadOrCreateKey(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	s.LLMAEAD = key
	classifier := visionocr.Options{Endpoint: "https://host.example/v1/chat/completions", Model: "reader", APIKey: "secret-classifier"}
	s.VisionClassifier = func() visionocr.Options { return classifier }
	mux := http.NewServeMux()
	s.Register(mux)
	call := func(body string, want int) {
		t.Helper()
		method := "PATCH"
		if body == "" {
			method = "GET"
		}
		p := adminPrincipal(1)
		if want == 403 {
			p = memberPrincipal(1)
		}
		r := httptest.NewRequest(method, "/api/admin/settings/vision-ocr", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		if w.Code != want || strings.Contains(w.Body.String(), "secret-") {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
	}
	check := func(model, key string) {
		t.Helper()
		o, err := s.ResolveVisionOCR(t.Context())
		if err != nil || o.Model != model || o.APIKey != key {
			t.Fatalf("unexpected provider or credential: model=%q err=%v", o.Model, err)
		}
	}
	call("", 403)
	call(`{"mode":"off"}`, 403)
	check("", "")
	const reuse = `{"mode":"classifier","endpoint_url":"https://host.example/v1/chat/completions","model":"reader","egress_ack":true}`
	call(strings.Replace(reuse, "true", "false", 1), 400)
	call(reuse, 200)
	call("", 200)
	check("reader", "secret-classifier")
	classifier.APIKey = "secret-rotated"
	check("reader", "secret-rotated")
	classifier.Model = "other"
	check("", "")
	call(reuse, 400)
	classifier = visionocr.Options{}
	call(reuse, 400)
	call(`{"mode":"custom","endpoint_url":"http://public.example","model":"abc","egress_ack":true}`, 400)
	call(`{"mode":"custom","endpoint_url":"http://localhost/a","model":"abc","api_key":"secret-custom"}`, 200)
	call("", 200)
	call(`{"mode":"custom","endpoint_url":"http://localhost/a","model":"def"}`, 200)
	check("def", "secret-custom")
	call(`{"mode":"custom","endpoint_url":"http://localhost/b","model":"def"}`, 200)
	check("def", "")
	call(`{"mode":"off"}`, 200)
	check("", "")
	s.ManagedVision.Model = "managed"
	call(`{"mode":"off"}`, 409)
}
