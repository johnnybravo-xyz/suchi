// SPDX-License-Identifier: AGPL-3.0-or-later

package ui

// Root-redirect regression guard. The SPA is the default UI —
// GET / must land the caller at /app/ (with query string preserved).
// Retiring the server-rendered List page moved this from a real
// render into a bare redirect, and we want a test to pin it because
// silently breaking "hit the homepage → see the archive" is the
// worst possible UX regression.

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func spaEntryAssetPath(t *testing.T) string {
	t.Helper()
	assets, err := spaFileSystem()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.Glob(assets, "assets/index-*.js")
	if err != nil || len(entries) != 1 {
		t.Fatalf("hashed SPA entry assets = %v, err = %v", entries, err)
	}
	return "/app/" + entries[0]
}

func TestRootRedirectsToSPA(t *testing.T) {
	s := newUISrv(t)
	mux := http.NewServeMux()
	s.Register(mux)

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	mux.ServeHTTP(rec, r)

	if rec.Code != http.StatusFound {
		t.Fatalf("GET /: status=%d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/app/" {
		t.Errorf("Location = %q, want /app/", got)
	}
}

func TestRootRedirectPreservesQueryString(t *testing.T) {
	s := newUISrv(t)
	mux := http.NewServeMux()
	s.Register(mux)

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/?jd_category_id=42&q=insurance", nil)
	mux.ServeHTTP(rec, r)

	if rec.Code != http.StatusFound {
		t.Fatalf("status=%d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/app/?jd_category_id=42&q=insurance" {
		t.Errorf("Location = %q, want /app/?jd_category_id=42&q=insurance", got)
	}
}

func TestSPACachePolicy(t *testing.T) {
	s := newUISrv(t)
	mux := http.NewServeMux()
	s.RegisterSPA(mux)

	for _, path := range []string{"/app/", "/app/index.html", "/app/manifest.webmanifest"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s Cache-Control = %q, want no-cache", path, got)
		}
	}

	path := spaEntryAssetPath(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("%s Cache-Control = %q", path, got)
	}
}

func TestSPAAssetNegotiation(t *testing.T) {
	mux := http.NewServeMux()
	newUISrv(t).RegisterSPA(mux)
	get := func(asset, encoding, byteRange string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, asset, nil)
		r.Header.Set("Accept-Encoding", encoding)
		r.Header.Set("Range", byteRange)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}

	assets, err := spaFileSystem()
	if err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{"js", "css"} {
		names, err := fs.Glob(assets, "assets/*."+ext)
		if err != nil || len(names) == 0 {
			t.Fatalf("no %s assets: %v", ext, err)
		}
		for _, name := range names {
			asset := "/app/" + name
			plain := get(asset, "", "")
			encoded := get(asset, "br, GZip, deflate", "")
			for _, rec := range []*httptest.ResponseRecorder{plain, encoded} {
				if rec.Code != 200 || rec.Header().Get("Vary") != "Accept-Encoding" ||
					!strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
					t.Fatalf("%s: status %d, headers %v", asset, rec.Code, rec.Header())
				}
			}
			if encoded.Header().Get("Content-Encoding") != "gzip" ||
				encoded.Header().Get("Content-Type") != plain.Header().Get("Content-Type") {
				t.Fatalf("%s: gzip headers %v, plain headers %v", asset, encoded.Header(), plain.Header())
			}
			z, err := gzip.NewReader(encoded.Body)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(z)
			z.Close()
			if err != nil || !bytes.Equal(got, plain.Body.Bytes()) {
				t.Fatalf("%s: gzip does not decode to original asset: %v", asset, err)
			}
		}
	}

	entry := spaEntryAssetPath(t)
	original := get(entry, "", "").Body.Bytes()
	for _, disabled := range []string{"gzip;q=0, *", "xgzip", "br"} {
		rec := get(entry, disabled, "")
		if rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), original) {
			t.Fatalf("expected original bytes for %q", disabled)
		}
	}
	rec := get(entry, "gzip", "bytes=0-2")
	if rec.Code != 206 || rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), original[:3]) {
		t.Fatalf("wrong range response: status %d, headers %v", rec.Code, rec.Header())
	}
}

func TestExternalLoginOwnsBrowserEntryPoints(t *testing.T) {
	s := newUISrv(t)
	s.LoginPath = "/oidc/login"
	mux := http.NewServeMux()
	s.Register(mux)
	s.RegisterSPA(mux)

	for _, path := range []string{"/", "/login", "/bootstrap", "/app/"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusFound {
			t.Errorf("GET %s: status=%d, want 302", path, rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/oidc/login" {
			t.Errorf("GET %s: Location=%q, want /oidc/login", path, got)
		}
	}

	assetPath := spaEntryAssetPath(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, assetPath, nil))
	if rec.Code != http.StatusOK {
		t.Errorf("GET %s: status=%d, want 200", assetPath, rec.Code)
	}

	rec = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/app/", nil)
	r = r.WithContext(auth.WithPrincipal(r.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Email: "admin@example.test", Role: "admin",
	}))
	mux.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("authenticated GET /app/: status=%d, want 200", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, `<meta name="suchi-login-path" content="/oidc/login" />`) {
		t.Errorf("authenticated GET /app/: shell missing OIDC login path")
	}
}
