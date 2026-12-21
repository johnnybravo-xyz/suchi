// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"net/http"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/httpx"
)

// tokenRouteScopes is the complete allowlist for API-token credentials.
// Routes absent from this map are session-only. Keeping the policy at the
// binary assembly boundary prevents a newly registered handler from silently
// inheriting an admin user's authority through a narrowly scoped token.
func tokenRouteScopes() map[string]string {
	return map[string]string{
		"GET /api/handshake": "",
		// Compatibility, credential exchange, identity inspection, and current
		// credential logout are deliberately available without a content scope.
		"POST /api/login":                   "",
		"POST /api/token/":                  "",
		"POST /api/mobile/pairing/exchange": "",
		"POST /api/logout":                  "",
		"GET /api/demo/mode":                "",
		"POST /api/demo/session":            "",
		"POST /api/demo/session/upgrade":    "",
		"GET /api/whoami":                   "",
		// Metrics still requires the administrator role in its handler.
		"GET /metrics":                     "",
		"GET /healthz":                     "",
		"GET /readyz":                      "",
		"GET /s/{token}":                   "",
		"POST /s/{token}":                  "",
		"GET /s/{token}/{doc_id}/download": "",

		// Document reads and the shared vocabularies needed to render them.
		"GET /api/documents/":                     auth.ScopeDocumentsRead,
		"GET /api/documents/folders":              auth.ScopeDocumentsRead,
		"GET /api/documents/coverage":             auth.ScopeDocumentsRead,
		"GET /api/documents/{id}":                 auth.ScopeDocumentsRead,
		"GET /api/documents/{id}/thumb":           auth.ScopeDocumentsRead,
		"GET /api/documents/{id}/similar":         auth.ScopeDocumentsRead,
		"GET /api/documents/{id}/correspondents/": auth.ScopeDocumentsRead,
		"GET /api/documents/{id}/versions/":       auth.ScopeDocumentsRead,
		"GET /api/documents/{id}/preview":         auth.ScopeDocumentsRead,
		"GET /api/documents/{id}/download":        auth.ScopeDocumentsRead,
		"GET /preview/{id}":                       auth.ScopeDocumentsRead,
		"GET /download/{id}":                      auth.ScopeDocumentsRead,
		"GET /api/tasks/":                         auth.ScopeDocumentsRead,
		"GET /api/tags/":                          auth.ScopeDocumentsRead,
		"GET /api/correspondents/":                auth.ScopeDocumentsRead,
		"GET /api/custom_fields/":                 auth.ScopeDocumentsRead,
		"GET /api/search/":                        auth.ScopeDocumentsRead,
		"GET /api/autocomplete/":                  auth.ScopeDocumentsRead,
		"GET /api/chat/status":                    auth.ScopeDocumentsRead,
		"POST /api/chat":                          auth.ScopeDocumentsRead,
		"GET /api/intelligence/schema":            auth.ScopeDocumentsRead,
		"GET /api/intelligence/":                  auth.ScopeDocumentsRead,
		"GET /api/languages/":                     auth.ScopeDocumentsRead,
		"GET /api/saved_views/":                   auth.ScopeDocumentsRead,
		"GET /api/saved_views/{id}/coverage":      auth.ScopeDocumentsRead,
		"GET /api/trash/":                         auth.ScopeDocumentsRead,
		"GET /api/share_links/":                   auth.ScopeDocumentsRead,
		"GET /api/approvals/definitions/{slug}":   auth.ScopeDocumentsRead,
		"GET /api/approvals/runs/{id}":            auth.ScopeDocumentsRead,
		"GET /api/jd/categories/":                 auth.ScopeDocumentsRead,
		"GET /api/jd/systems":                     auth.ScopeDocumentsRead,
		"GET /api/jd/resolve":                     auth.ScopeDocumentsRead,
		"GET /api/stats/":                         auth.ScopeDocumentsRead,
		"GET /api/stats/intake":                   auth.ScopeDocumentsRead,

		// Document mutations. Global administration, account/profile management,
		// credential vaults, and profiling endpoints remain
		// session-only even when the token belongs to an administrator.
		"POST /api/documents/":                                   auth.ScopeDocumentsWrite,
		"PATCH /api/documents/{id}":                              auth.ScopeDocumentsWrite,
		"DELETE /api/documents/{id}":                             auth.ScopeDocumentsWrite,
		"POST /api/documents/{id}/restore":                       auth.ScopeDocumentsWrite,
		"POST /api/documents/bulk_edit":                          auth.ScopeDocumentsWrite,
		"POST /api/documents/hash-lookup":                        auth.ScopeDocumentsRead,
		"PUT /api/device-folders":                                auth.ScopeDocumentsWrite,
		"POST /api/documents/{id}/correspondents/":               auth.ScopeDocumentsWrite,
		"DELETE /api/documents/{id}/correspondents/{cid}/{role}": auth.ScopeDocumentsWrite,
		"POST /api/documents/{id}/versions/":                     auth.ScopeDocumentsWrite,
		"PUT /api/documents/{id}/custom_fields/{field}":          auth.ScopeDocumentsWrite,
		"DELETE /api/documents/{id}/custom_fields/{field}":       auth.ScopeDocumentsWrite,
		"POST /api/documents/{id}/notes/":                        auth.ScopeDocumentsWrite,
		"PATCH /api/documents/{id}/notes/{note}":                 auth.ScopeDocumentsWrite,
		"DELETE /api/documents/{id}/notes/{note}":                auth.ScopeDocumentsWrite,
		"GET /api/documents/rescan-languages":                    auth.ScopeDocumentsRead,
		"GET /api/documents/pending-decryption":                  auth.ScopeDocumentsWrite,
		"POST /api/documents/{id}/decrypt":                       auth.ScopeDocumentsWrite,
		"POST /api/documents/decrypt-batch":                      auth.ScopeDocumentsWrite,
		"POST /api/intelligence/extract":                         auth.ScopeDocumentsWrite,
		"POST /api/intelligence/resolve":                         auth.ScopeDocumentsWrite,
		"DELETE /api/trash/{id}":                                 auth.ScopeDocumentsWrite,
		"DELETE /api/trash/":                                     auth.ScopeDocumentsWrite,
		"POST /api/saved_views/":                                 auth.ScopeDocumentsWrite,
		"PATCH /api/saved_views/{id}":                            auth.ScopeDocumentsWrite,
		"DELETE /api/saved_views/{id}":                           auth.ScopeDocumentsWrite,
		"POST /api/share_links/":                                 auth.ScopeDocumentsWrite,
		"DELETE /api/share_links/{id}":                           auth.ScopeDocumentsWrite,
		"POST /api/approvals/definitions/{slug}/start":           auth.ScopeDocumentsWrite,
		"POST /api/approvals/tasks/{task_id}/resolve":            auth.ScopeDocumentsWrite,
		"POST /api/approvals/definitions":                        auth.ScopeDocumentsWrite,
		"POST /api/approvals/runs/{id}/cancel":                   auth.ScopeDocumentsWrite,

		// Activation, edits and deletion stay session-only.
		"GET /api/automations/":          auth.ScopeAutomationsDraft,
		"GET /api/automations/schema":    auth.ScopeAutomationsDraft,
		"POST /api/automations/describe": auth.ScopeAutomationsDraft,
		"POST /api/automations/":         auth.ScopeAutomationsDraft,
		// Testing also requires documents:read in the handler.
		"POST /api/automations/test": auth.ScopeAutomationsDraft,
		"GET /api/events/":           auth.ScopeEventsRead,
	}

}

func tokenScopeResolver(mux *http.ServeMux) httpx.TokenScopeResolver {
	scopes := tokenRouteScopes()
	return func(r *http.Request) (string, bool) {
		// Scratch cookies need the same public shell/assets as anonymous visitors,
		// without acquiring ordinary member access to session-only APIs.
		if p := auth.FromContext(r.Context()); p != nil && p.Kind == "demo-scratch" {
			_, pattern := mux.Handler(r)
			switch pattern {
			case "GET /app/", "GET /app", "GET /{$}", "GET /login":
				return "", true
			}
		}
		pattern := tokenRequestPattern(mux, scopes, r)
		scope, allowed := scopes[pattern]
		if !allowed {
			return "", false
		}
		// Draft authors need metadata IDs, not access to document contents.
		if pattern == "GET /api/autocomplete/" {
			p := auth.FromContext(r.Context())
			if p != nil && p.Role == "admin" && auth.HasScope(p, auth.ScopeAutomationsDraft) {
				return auth.ScopeAutomationsDraft, true
			}
		}
		// Untouched originals are an audit/operator surface. A document-read
		// token may download the normal archive, but raw=1 remains session-only.
		if (pattern == "GET /api/documents/{id}/download" || pattern == "GET /download/{id}") &&
			r.URL.Query().Get("raw") == "1" {
			return "", false
		}
		return scope, true
	}
}

// tokenRequestPattern resolves the same optional API trailing slash accepted
// by NormalizeAPITrailingSlash. Collection patterns are depth-checked because
// net/http's trailing-slash patterns otherwise act as subtree catch-alls.
func tokenRequestPattern(mux *http.ServeMux, scopes map[string]string, r *http.Request) string {
	if pattern := exactTokenPattern(mux, scopes, r); pattern != "" {
		return pattern
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return ""
	}
	r2 := r.Clone(r.Context())
	if strings.HasSuffix(r.URL.Path, "/") {
		r2.URL.Path = strings.TrimSuffix(r.URL.Path, "/")
	} else {
		r2.URL.Path = r.URL.Path + "/"
	}
	r2.URL.RawPath = ""
	return exactTokenPattern(mux, scopes, r2)
}

func exactTokenPattern(mux *http.ServeMux, scopes map[string]string, r *http.Request) string {
	_, pattern := mux.Handler(r)
	if _, allowed := scopes[pattern]; !allowed {
		return ""
	}
	path := pattern
	if i := strings.LastIndexByte(path, ' '); i >= 0 {
		path = path[i+1:]
	}
	if strings.HasSuffix(path, "/") && tokenPathDepth(path) != tokenPathDepth(r.URL.Path) {
		return ""
	}
	return pattern
}

func tokenPathDepth(path string) int {
	path = strings.Trim(path, "/")
	if path == "" {
		return 0
	}
	return strings.Count(path, "/") + 1
}
