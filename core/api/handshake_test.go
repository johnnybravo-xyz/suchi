// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
)

func TestGetHandshake(t *testing.T) {
	s := &Server{Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	mux := http.NewServeMux()
	s.Register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/handshake", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got, want := rec.Header().Get("Content-Type"), "application/json"; got != want {
		t.Fatalf("Content-Type = %q, want %q", got, want)
	}
	var got handshakeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Product != "suchi" || got.APIVersion != 1 {
		t.Fatalf("handshake = %+v", got)
	}
	if want := []string{"suchi-companion-v1", "suchi-companion-folder-import-v1"}; !reflect.DeepEqual(got.MobileContracts, want) {
		t.Fatalf("mobile_contracts = %v, want %v", got.MobileContracts, want)
	}
	if got.UploadFormats[".pdf"] != "application/pdf" || got.UploadFormats[".docx"] == "" {
		t.Fatalf("upload_formats = %v", got.UploadFormats)
	}
}
