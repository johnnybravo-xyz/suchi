// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/visionocr"
)

func TestVisionOCRSettings(t *testing.T) {
	s := newBulkServer(t)
	model := visionocr.Options{Endpoint: "https://host.example/v1/chat/completions", Model: "reader", APIKey: "secret-key"}
	subscription := false
	s.ActiveVisionModel = func() (visionocr.Options, bool) { return model, subscription }
	mux := http.NewServeMux()
	s.Register(mux)
	p := memberPrincipal(1)
	call := func(body string, want int) visionStatus {
		t.Helper()
		method := "PATCH"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, "/api/admin/settings/vision-ocr", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		if w.Code != want || strings.Contains(w.Body.String(), "secret-") || strings.Contains(w.Body.String(), "host.example") {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
		var out visionStatus
		if want == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	check := func(want visionocr.Options) {
		t.Helper()
		if got, err := s.ResolveVisionOCR(t.Context()); err != nil || got != want {
			t.Fatalf("unexpected provider or credential: model=%q empty=%v err=%v", got.Model, got.AutoEmpty, err)
		}
	}
	off := visionocr.Options{}
	call("", 403)
	call(`{"enabled":false}`, 403)
	p = adminPrincipal(1)
	check(off)
	status := call("", 200)
	if status != (visionStatus{Target: model.Target(), Model: model.Model, Hosted: true}) {
		t.Fatalf("unexpected initial model: %+v", status)
	}
	call(`{"enabled":true}`, 400)
	enable := `{"enabled":true,"target":"` + status.Target + `","auto_empty":true}`
	if got := call(enable, 200); !got.Enabled || !got.AutoEmpty || got != call("", 200) {
		t.Fatalf("consent not saved: %+v", got)
	}
	model.APIKey = "secret-rotated"
	want := model
	want.AutoEmpty = true
	check(want)
	model.Model = "other"
	check(off)
	call(enable, 400)
	model.Model = "reader"
	model.Endpoint = "http://192.168.1.10:11434/v1"
	if got := call("", 200); got.Hosted || got.Target == "" {
		t.Fatalf("unexpected local model: %+v", got)
	}
	check(off)
	call(enable, 400)
	model.Endpoint = want.Endpoint
	subscription = true
	check(off)
	if got := call("", 200); !got.Subscription || got.Target != "" || got.Enabled || got.AutoEmpty {
		t.Fatalf("subscription offered Vision: %+v", got)
	}
	call(`{"enabled":true,"target":""}`, 400)
	subscription = false
	call(`{"enabled":false,"target":"`+status.Target+`"}`, 200)
	check(off)
	call(enable, 200)
	s.SetDemo(DemoConfig{Enabled: true})
	check(off)
	call("", 403)
	call(enable, 403)
}
