// SPDX-License-Identifier: AGPL-3.0-or-later

// SPA handler: mount the generated Svelte UI at /app/*. Kept in the same
// package as the server-rendered UI on purpose — both consume the same Server
// and auth chain, so shared state stays in one place. The two coexist during
// migration; when the SPA takes over /, retire the template routes one by one.
//
// Without OIDC, the SPA renders its own login and every data call is enforced
// by the API auth chain. When an external login path is configured, anonymous
// shell requests redirect there instead. RequireUI is not applied wholesale
// because hashed assets must remain directly cacheable.

package ui

import (
	"bytes"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/auth"
)

// spaTitleTag is the exact <title> Vite writes into the built shell.
// Rewritten server-side to add "· Demo" when SUCHI_DEMO_MODE=1 so the
// browser tab reflects the environment. Anchored on the tag so the
// rewrite is a no-op if the source title ever changes.
var spaTitleTag = []byte(`<title>suchi</title>`)
var spaTitleTagDemo = []byte(`<title>suchi · Demo</title>`)
var spaLoginPathTag = []byte(`<meta name="suchi-login-path" content="/login" />`)

// Serve only static build output compressed. Keep byte ranges on the original
// representation and use identity for weighted or unrecognized encodings.
func serveCompressedAsset(w http.ResponseWriter, r *http.Request, assets fs.FS, name string) bool {
	ext := path.Ext(name)
	if ext != ".js" && ext != ".css" {
		return false
	}
	w.Header().Add("Vary", "Accept-Encoding")
	if r.Header.Get("Range") != "" {
		return false
	}
	for _, line := range r.Header.Values("Accept-Encoding") {
		for coding := range strings.SplitSeq(line, ",") {
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}
			info, err := fs.Stat(assets, name+".gz")
			if err != nil {
				return false
			}
			w.Header().Set("Content-Type", mime.TypeByExtension(ext))
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
			http.ServeFileFS(w, r, assets, name+".gz")
			return true
		}
	}
	return false
}

// RegisterSPA mounts the Svelte app at /app. Deep links via the hash
// router work without a server-side catch-all — the URL segments
// live in the fragment identifier, which browsers never send to the
// server.
//
// Requests for real assets use the generated bundle. Everything
// else falls through to index.html for the client-side router.
func (s *Server) RegisterSPA(mux *http.ServeMux) {
	sub, err := spaFileSystem()
	if err != nil {
		panic(fmt.Sprintf("SPA bundle is missing or stale: %v; run `make ui`", err))
	}
	files := http.StripPrefix("/app/", http.FileServer(http.FS(sub)))

	// Pre-compute the shell body once. In demo mode we swap the
	// <title>. Falling back to the raw file if either the read or the
	// rewrite fails keeps the /app/ route serving even if the shape
	// drifts.
	shell, err := fs.ReadFile(sub, "index.html")
	if err == nil && s.DemoMode {
		shell = bytes.Replace(shell, spaTitleTag, spaTitleTagDemo, 1)
	}
	if err == nil && s.usesExternalLogin() {
		externalLoginTag := []byte(`<meta name="suchi-login-path" content="` + s.LoginPath + `" />`)
		shell = bytes.Replace(shell, spaLoginPathTag, externalLoginTag, 1)
	}

	mux.HandleFunc("GET /app/", func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/app/")
		if p != "" && p != "index.html" {
			// Only serve as an asset if the file actually exists —
			// otherwise fall through to the shell so client-side
			// deep links resolve.
			if _, err := fs.Stat(sub, p); err == nil {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
					if serveCompressedAsset(w, r, sub, p) {
						return
					}
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				files.ServeHTTP(w, r)
				return
			}
		}
		// When an external identity provider owns browser sign-in, do not
		// expose a dead local-password shell. Hashed assets stay public above
		// so the callback can render the SPA without an extra asset round trip.
		if s.usesExternalLogin() && auth.FromContext(r.Context()) == nil {
			http.Redirect(w, r, s.LoginPath, http.StatusFound)
			return
		}
		// Fresh-instance guard: with the setup token still unclaimed
		// there is no user to sign in as, so the SPA's login form is a
		// dead end. Match the / and /login handlers and route the
		// operator to /bootstrap first. Runs AFTER the asset short-
		// circuit so /bootstrap's own /app/assets/* still resolve.
		if s.SetupPendingFn != nil && s.SetupPendingFn() {
			http.Redirect(w, r, "/bootstrap", http.StatusFound)
			return
		}
		if shell != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(shell)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, sub, "index.html")
	})
	// Redirect `/app` (no trailing slash) so relative asset URLs in
	// index.html resolve correctly.
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/app/", http.StatusPermanentRedirect)
	})
}
