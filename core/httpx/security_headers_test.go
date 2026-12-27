// SPDX-License-Identifier: AGPL-3.0-or-later

package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeadersAllowsOIDCAuthorizationOriginOnlyForSPA(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handler := SecurityHeaders("https://id.example.test:8443/oauth2/authorize?tenant=suchi")(next)

	spa := httptest.NewRecorder()
	handler.ServeHTTP(spa, httptest.NewRequest(http.MethodGet, "/app/", nil))
	spaPolicy := spa.Header().Get("Content-Security-Policy")
	if !strings.Contains(spaPolicy, "form-action 'self' https://id.example.test:8443") {
		t.Fatalf("SPA CSP does not allow the discovered OIDC origin: %q", spaPolicy)
	}
	if strings.Contains(spaPolicy, "/oauth2/authorize") || strings.Contains(spaPolicy, "tenant=suchi") {
		t.Fatalf("SPA CSP exposes more than the authorization origin: %q", spaPolicy)
	}

	api := httptest.NewRecorder()
	handler.ServeHTTP(api, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	apiPolicy := api.Header().Get("Content-Security-Policy")
	if strings.Contains(apiPolicy, "id.example.test") || !strings.Contains(apiPolicy, "form-action 'self'") {
		t.Fatalf("non-SPA CSP was relaxed: %q", apiPolicy)
	}
}

func TestSecurityHeadersPreserveOriginOnSignInPages(t *testing.T) {
	handler := SecurityHeaders("")(http.NotFoundHandler())
	for path, want := range map[string]string{
		"/bootstrap": "same-origin",
		"/login":     "same-origin",
		"/app/":      "same-origin",
		"/s/token":   "no-referrer",
		"/preview/1": "no-referrer",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://10.10.10.9:8000"+path, nil))
		if got := rec.Header().Get("Referrer-Policy"); got != want {
			t.Errorf("%s: Referrer-Policy %q, want %q", path, got, want)
		}
	}
}

func TestSecurityHeadersProtectAPIWithoutDisablingAssetCaching(t *testing.T) {
	handler := SecurityHeaders("")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/documents/1/thumb":
			w.Header().Set("Cache-Control", "private, no-cache")
		case "/api/tokens":
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	for path, want := range map[string]string{
		"/api/documents/1":       "no-store",
		"/api/tokens":            "no-store",
		"/api/documents/1/thumb": "private, no-cache",
		"/app/assets/index.js":   "",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: Cache-Control %q, want %q", path, got, want)
		}
	}
}

func TestSecurityHeadersRejectsUnsafeFormActionURL(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	for _, raw := range []string{
		"javascript:alert(1)",
		"https://user:password@id.example.test/authorize",
		"https://id.example.test/authorize\nform-action *",
	} {
		recorder := httptest.NewRecorder()
		SecurityHeaders(raw)(next).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/app/", nil))
		policy := recorder.Header().Get("Content-Security-Policy")
		if !strings.HasSuffix(policy, "form-action 'self'") {
			t.Fatalf("unsafe form action %q relaxed CSP: %q", raw, policy)
		}
	}
}
