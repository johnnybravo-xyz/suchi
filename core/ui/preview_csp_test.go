// SPDX-License-Identifier: AGPL-3.0-or-later

package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/blob"
)

func TestPreviewCSP_SandboxHeaderSet(t *testing.T) {
	s := newUISrv(t)
	for _, path := range []string{"/preview/1", "/download/1"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.SetPathValue("id", "1")
		if strings.HasPrefix(path, "/preview/") {
			s.Preview(rec, req)
		} else {
			s.Download(rec, req)
		}
		if rec.Code != 401 {
			t.Fatalf("unauthenticated %s status = %d, want 401", path, rec.Code)
		}
	}
	ctx := auth.WithPrincipal(context.Background(),
		&pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin", Email: "admin@example.com"})

	id := seedEmailPreviewDoc(t, s, "<h1>Untrusted email</h1>")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/preview/1", nil).WithContext(ctx)
	req.SetPathValue("id", strconv.FormatInt(id, 10))
	s.Preview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview failed: %d %s", rec.Code, rec.Body.String())
	}

	csp := rec.Header().Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("Content-Security-Policy header missing on preview response")
	}
	// sandbox must be present. Also assert allow-same-origin is NOT
	// there — the whole point of the sandbox directive here is to
	// deny same-origin.
	if !strings.Contains(csp, "sandbox") {
		t.Errorf("CSP missing sandbox directive: %q", csp)
	}
	if strings.Contains(csp, "allow-same-origin") {
		t.Errorf("CSP has allow-same-origin which defeats the sandbox: %q", csp)
	}
	if !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("CSP missing frame-ancestors 'self': %q", csp)
	}
	// X-Frame-Options is the belt-and-braces backup for older browsers.
	if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Errorf("X-Frame-Options = %q, want SAMEORIGIN", got)
	}
}

func TestPreviewCSPOnlyExemptsInlinePDFs(t *testing.T) {
	s := newUISrv(t)
	id := seedEmailPreviewDoc(t, s, "")
	cas, err := blob.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.CAS = cas
	const pdf = "%PDF-1.7\npreview content"
	const html = "<html><body>not a PDF</body></html>"
	ctx := auth.WithPrincipal(t.Context(), &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"})
	for _, tc := range []struct {
		name, mime, body string
		archive, isPDF   bool
	}{
		{"original", "application/pdf", pdf, false, true},
		{"converted image", "image/jpeg", pdf, true, true},
		{"HTML", "text/html", html, false, false},
		{"SVG", "image/svg+xml", "<svg/>", false, false},
		{"mislabeled original", "application/pdf", html, false, false},
		{"invalid archive", "image/jpeg", html, true, false},
		{"non-PDF response type", "text/html", pdf, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref, err := cas.Put(strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			original, archive := ref.SHA256, ""
			if tc.archive {
				original, archive = "source-image", ref.SHA256
			}
			if _, err := s.DB.ExecWrite(ctx, `UPDATE documents SET original_blob=?, archive_blob=NULLIF(?,''), mime_type=? WHERE id=?`,
				original, archive, tc.mime, id); err != nil {
				t.Fatal(err)
			}

			request := func(header, value string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, "/preview/1", nil).WithContext(ctx)
				req.SetPathValue("id", strconv.FormatInt(id, 10))
				if header != "" {
					req.Header.Set(header, value)
				}
				rec := httptest.NewRecorder()
				s.Preview(rec, req)
				return rec
			}
			rec := request("", "")
			if rec.Code != http.StatusOK || rec.Body.String() != tc.body {
				t.Fatalf("preview = %d %q", rec.Code, rec.Body.String())
			}
			csp := rec.Header().Get("Content-Security-Policy")
			if !strings.Contains(csp, "frame-ancestors 'self'") || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
				t.Fatalf("missing frame protection: %v", rec.Header())
			}
			if !tc.isPDF {
				if !strings.Contains(csp, "sandbox") || strings.Contains(csp, "allow-") {
					t.Fatalf("preview must stay sandboxed: %q", csp)
				}
				return
			}
			if strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") ||
				!strings.Contains(csp, "style-src 'unsafe-inline'") || strings.Contains(csp, "script-src") ||
				rec.Header().Get("Content-Type") != "application/pdf" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("unexpected PDF policy: %v", rec.Header())
			}
			part := request("Range", "bytes=5-7")
			if part.Code != http.StatusPartialContent || part.Body.String() != "1.7" || part.Header().Get("Content-Security-Policy") != csp {
				t.Fatalf("PDF range = %d %q %v", part.Code, part.Body.String(), part.Header())
			}
			cached := request("If-None-Match", rec.Header().Get("ETag"))
			if cached.Code != http.StatusNotModified || cached.Header().Get("Content-Security-Policy") != csp {
				t.Fatalf("PDF revalidation = %d %v", cached.Code, cached.Header())
			}
		})
	}
}

func TestBlobHandlersRequireDocumentReadScopeForTokens(t *testing.T) {
	s := newUISrv(t)
	id := seedEmailPreviewDoc(t, s, "Scope-protected body")
	var err error
	s.CAS, err = blob.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ref, err := s.CAS.Put(strings.NewReader("Scope-protected bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecWrite(t.Context(), `UPDATE documents SET original_blob=? WHERE id=?`, ref.SHA256, id); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/preview/1", "/download/1"} {
		t.Run(path, func(t *testing.T) {
			request := func(scopes []string, etag string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.SetPathValue("id", strconv.FormatInt(id, 10))
				if etag != "" {
					req.Header.Set("If-None-Match", etag)
				}
				req = req.WithContext(auth.WithPrincipal(context.Background(), &pluginapi.Principal{
					Kind: "token", UserID: 1, Role: "admin", Scopes: scopes,
				}))
				if strings.HasPrefix(path, "/preview/") {
					s.Preview(rec, req)
				} else {
					s.Download(rec, req)
				}
				return rec
			}

			denied := request(nil, "")
			if denied.Code != http.StatusForbidden || !strings.Contains(denied.Body.String(), `"code":"insufficient_scope"`) {
				t.Fatalf("missing-scope response = %d %q", denied.Code, denied.Body.String())
			}
			allowed := request([]string{auth.ScopeDocumentsRead}, "")
			if allowed.Code != http.StatusOK || !strings.Contains(allowed.Body.String(), "Scope-protected") {
				t.Fatalf("read-scoped token did not receive its document: %d %q", allowed.Code, allowed.Body.String())
			}
			wantCacheControl := "private, no-cache"
			if strings.HasPrefix(path, "/preview/") {
				wantCacheControl = "private, max-age=0, must-revalidate"
			}
			if got := allowed.Header().Get("Cache-Control"); got != wantCacheControl {
				t.Fatalf("authenticated blob Cache-Control = %q, want %q", got, wantCacheControl)
			}
			if strings.HasPrefix(path, "/download/") {
				rangeRec := httptest.NewRecorder()
				rangeReq := httptest.NewRequest(http.MethodGet, path, nil)
				rangeReq.SetPathValue("id", strconv.FormatInt(id, 10))
				rangeReq.Header.Set("Range", "bytes=6-14")
				rangeReq = rangeReq.WithContext(auth.WithPrincipal(context.Background(), &pluginapi.Principal{
					Kind: "token", UserID: 1, Role: "admin", Scopes: []string{auth.ScopeDocumentsRead},
				}))
				s.Download(rangeRec, rangeReq)
				if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.String() != "protected" {
					t.Fatalf("range response = %d %q", rangeRec.Code, rangeRec.Body.String())
				}
				if got := rangeRec.Header().Get("Content-Range"); got != "bytes 6-14/21" {
					t.Fatalf("Content-Range = %q", got)
				}
				if got := rangeRec.Header().Get("Accept-Ranges"); got != "bytes" {
					t.Fatalf("Accept-Ranges = %q", got)
				}
			}
			if etag := allowed.Header().Get("ETag"); etag != "" {
				revoked := request(nil, etag)
				if revoked.Code != http.StatusForbidden {
					t.Fatalf("cached response bypassed current scope check: status=%d", revoked.Code)
				}
			}
		})
	}
}
