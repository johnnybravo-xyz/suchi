// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ui is the small browser-side glue the SPA depends on:
// form-based cookie login, first-boot bootstrap, direct-URL blob
// serving (preview + download), and a static /assets mount for the
// login/bootstrap chrome. Everything else — the document list, the
// detail page, the admin surfaces — lives in the Svelte SPA at
// /app/ (see spa.go).
//
// Historical note: this package used to serve the entire read-only
// UI (list + detail + upload + admin pages). Those routes retired
// when the SPA reached feature parity — see the "Register" comment
// for the full list of what's kept and why.
//
// Templates are embedded into the binary (principle 8: no runtime
// fetch). The i18n Catalog's FuncMap is folded into the template
// funcs so the login page can render in the operator's language.
package ui

import (
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	stdmime "mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/i18n"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/mimeutil"
)

//go:embed templates/*.html
var tmplFS embed.FS

//go:embed assets/*
var assetFS embed.FS

// Server bundles the state UI handlers need. Constructed once at
// boot; safe for concurrent use.
type Server struct {
	DB       *db.DB
	CAS      *blob.CAS
	Catalogs *i18n.Registry
	Log      *slog.Logger
	Authz    authz.Authorizer
	Assets   http.Handler
	tmpls    map[string]map[string]*template.Template

	// LoginPath is where the RequireUI middleware sends
	// unauthenticated browsers. Baked into the server so tests can
	// override.
	LoginPath string

	// LoginSubmit is the sink for the login form POST. Set by
	// main.go so this package doesn't have to know local-auth's
	// route naming.
	LoginSubmit func(w http.ResponseWriter, r *http.Request)

	// SetupPendingFn returns true while the first-boot setup token
	// has not been consumed. Wired from main.go to localauth's
	// SetupToken() != "". When true, GET /login redirects to
	// /bootstrap so an operator hitting the app can't get stuck at
	// a form that has no users to log into.
	SetupPendingFn func() bool

	// DemoMode is the same bit as config.DemoMode. Threaded here so
	// the SPA shell + server-rendered pages can tag the browser tab
	// title with "· Demo" without importing the whole config struct.
	DemoMode bool
}

// New parses the login + bootstrap templates for every embedded locale and
// returns a ready Server. Parse errors are hard boot failures.
func New(d *db.DB, cas *blob.CAS, catalogs *i18n.Registry, log *slog.Logger) (*Server, error) {
	s := &Server{
		DB:        d,
		CAS:       cas,
		Catalogs:  catalogs,
		Log:       log.With("component", "ui"),
		Authz:     authz.ACLAuthorizer{DB: d},
		LoginPath: "/login",
	}

	locales := []string{i18n.DefaultLocale}
	if catalogs != nil {
		locales = catalogs.Available()
	}
	pages := []string{"login", "bootstrap"}
	s.tmpls = make(map[string]map[string]*template.Template, len(locales))
	for _, locale := range locales {
		funcs := template.FuncMap{
			"msg": func(key string) string { return key },
			"msgf": func(key string, args ...any) string {
				return fmt.Sprintf(key, args...)
			},
		}
		if catalogs != nil {
			maps.Copy(funcs, catalogs.Resolve(locale).FuncMap())
		}
		s.tmpls[locale] = make(map[string]*template.Template, len(pages))
		for _, name := range pages {
			t, err := template.New(name).Funcs(funcs).ParseFS(tmplFS, "templates/"+name+".html")
			if err != nil {
				return nil, fmt.Errorf("parse %s for %s: %w", name, locale, err)
			}
			s.tmpls[locale][name] = t
		}
	}

	sub, err := fs.Sub(assetFS, "assets")
	if err != nil {
		return nil, err
	}
	s.Assets = http.StripPrefix("/assets/", http.FileServer(http.FS(sub)))

	return s, nil
}

// Register attaches the browser-glue routes to a mux. Called from
// main.go after the auth chain is wired.
//
// The Svelte SPA (mounted at /app/ by RegisterSPA) is the default
// UI suchi ships. The server-rendered surface has been retired —
// every affordance lives in the SPA. This handler only owns:
//
//   - GET / → 302 /app/           — makes the SPA the landing.
//   - GET /login + POST /login    — local cookie login when enabled; GET
//     redirects to the external provider when OIDC owns sign-in.
//   - GET /bootstrap              — first-boot setup token form.
//   - GET /preview/{id}, /download/{id} — direct-URL blob serving
//     the SPA + mobile clients rely
//     on (iframe / <a download> /
//     range-request streaming).
//   - GET /assets/                — login/bootstrap chrome.
func (s *Server) Register(mux *http.ServeMux) {
	mux.Handle("GET /assets/", s.Assets)
	mux.HandleFunc("GET /login", s.LoginPage)
	mux.HandleFunc("GET /bootstrap", s.BootstrapPage)
	if s.LoginSubmit != nil {
		mux.HandleFunc("POST /login", s.LoginSubmit)
	}
	mux.Handle("GET /preview/{id}", s.RequireUI(http.HandlerFunc(s.Preview)))
	mux.Handle("GET /download/{id}", s.RequireUI(http.HandlerFunc(s.Download)))
	// {$} anchors the pattern to EXACTLY "/". Without it, Go 1.22
	// ServeMux treats "GET /" as a prefix that catches every unmatched
	// GET — so scanner probes like /.git/config, /.env, /wp-admin all
	// used to bounce through here and return 302 → /app/. With {$},
	// they fall through to the default 404 which is both quieter and
	// what enumerators expect.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if s.usesExternalLogin() && auth.FromContext(r.Context()) == nil {
			http.Redirect(w, r, s.LoginPath, http.StatusFound)
			return
		}
		// Fresh instance guard: with no users yet, the SPA's Sign-in
		// form is useless — nothing to log in as. Send the operator
		// to /bootstrap first so they can consume the setup token
		// and mint the first admin. LoginPage does the same check
		// but only fires when someone hits /login directly.
		if s.SetupPendingFn != nil && s.SetupPendingFn() {
			http.Redirect(w, r, "/bootstrap", http.StatusFound)
			return
		}
		target := "/app/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
	})
}

// RequireUI sends unauthenticated browsers to the login page.
// JSON clients get 401 — they should not be following redirects.
func (s *Server) RequireUI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.FromContext(r.Context()) == nil {
			if strings.Contains(r.Header.Get("Accept"), "application/json") {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, s.LoginPath, http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// LoginPage renders the login form. Redirects to /bootstrap when
// the first-boot setup token hasn't been consumed yet.
func (s *Server) LoginPage(w http.ResponseWriter, r *http.Request) {
	if s.usesExternalLogin() {
		http.Redirect(w, r, s.LoginPath, http.StatusFound)
		return
	}
	if s.SetupPendingFn != nil && s.SetupPendingFn() {
		http.Redirect(w, r, "/bootstrap", http.StatusFound)
		return
	}
	code := r.URL.Query().Get("error")
	errorKey := loginErrorKeys[code]
	if code != "" && errorKey == "" {
		errorKey = "auth.login.error.unknown"
	}
	s.render(w, r, "login", map[string]any{
		"ErrorKey":      errorKey,
		"ShowTwoFactor": code == "two_factor_required" || code == "two_factor_invalid",
		"DemoMode":      s.DemoMode,
	})
}

// loginErrorKeys maps the error codes LoginFormHandler redirects with to
// catalog keys, so the page never echoes query text.
var loginErrorKeys = map[string]string{
	"missing":             "auth.login.error.missing",
	"invalid_credentials": "auth.login.error.invalid_credentials",
	"two_factor_required": "auth.login.error.two_factor_required",
	"two_factor_invalid":  "auth.login.error.two_factor_invalid",
	"too_many_attempts":   "auth.login.error.too_many_attempts",
	"two_factor_locked":   "auth.login.error.two_factor_locked",
}

// BootstrapPage renders the first-boot admin-creation form.
// Redirects to /login when the setup token has already been
// consumed — the page is inert once suchi is initialized.
func (s *Server) BootstrapPage(w http.ResponseWriter, r *http.Request) {
	if s.usesExternalLogin() {
		http.Redirect(w, r, s.LoginPath, http.StatusFound)
		return
	}
	if s.SetupPendingFn == nil || !s.SetupPendingFn() {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	s.render(w, r, "bootstrap", map[string]any{"Error": r.URL.Query().Get("error")})
}

func (s *Server) usesExternalLogin() bool {
	return s.LoginPath != "" && s.LoginPath != "/login"
}

// Preview streams the archive blob (or original if no archive)
// inline. Blocks framing to same-origin so foreign sites can't
// embed the preview and screen-record it.
//
// Sensitivity gate: confidential/restricted docs don't render a
// preview inline unless the operator explicitly opts in with
// ?reveal=1. Serves a 202-with-body-guidance so the detail page
// can render a "click to reveal" placeholder without a network
// round-trip to figure out what to do.
func (s *Server) Preview(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	id, ok := s.authorizeBlob(w, r)
	if !ok {
		return
	}
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	// Keep previews in an opaque origin unless serveBlob identifies a PDF.
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' data:; frame-ancestors 'self'; base-uri 'self'; form-action 'self'; sandbox")
	// Only message previews use extracted text. Avoid copying it for every
	// PDF range request; mimeutil still decides which messages render as mail.
	var sens, mimeType, content sql.NullString
	principal := auth.FromContext(r.Context())
	err := s.DB.Read.QueryRowContext(r.Context(),
		`SELECT sensitivity, mime_type, CASE WHEN mime_type LIKE '%message/%' THEN content END
		 FROM documents WHERE id = ? AND (trashed_at IS NULL OR owner_id = ? OR ?)`,
		id, principal.UserID, principal.Role == "admin").Scan(&sens, &mimeType, &content)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if sens.Valid && isHighSensitivity(sens.String) &&
		r.URL.Query().Get("reveal") != "1" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Sensitivity", sens.String)
		// Never cache the gate response. If the operator later
		// reclassifies the doc to lower sensitivity, a cached
		// 202 would keep hiding it. Also blocks the same-etag
		// 304 path that serveBlob emits for revealed bytes.
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(
			`{"sensitivity":"` + sens.String + `",` +
				`"gated":true,"reveal_url":"?reveal=1"}`))
		return
	}
	if mimeType.Valid && mimeutil.Lookup(mimeType.String).IsEmail() {
		serveEmailPreview(w, r, content.String)
		return
	}
	s.serveBlob(w, r, true /* prefer archive */, false /* raw */, "inline")
}

const emailPreviewHead = `<meta name="viewport" content="width=device-width, initial-scale=1">
<style>
  :root { color-scheme: light; }
  html { background: #fff; }
  body { box-sizing: border-box; margin: 0; padding: 24px; overflow-wrap: anywhere; }
  img { max-width: 100%; height: auto; }
  table { max-width: 100%; }
  pre { margin: 0; white-space: pre-wrap; font: 14px/1.55 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
  @media (max-width: 640px) { body { padding: 16px; } }
</style>`

// serveEmailPreview renders the parsed body already stored in documents.content.
// It deliberately does not parse the original EML blob, which may contain large
// attachments and remote-image references. The CSP lets common email formatting
// work while blocking scripts, forms, remote images, and all network requests.
func serveEmailPreview(w http.ResponseWriter, r *http.Request, content string) {
	body := stripEmailSearchHeaders(content)
	page := renderEmailBody(body)

	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; img-src data:; style-src 'unsafe-inline'; "+
			"script-src 'none'; connect-src 'none'; font-src 'none'; media-src 'none'; "+
			"object-src 'none'; frame-src 'none'; frame-ancestors 'self'; base-uri 'none'; "+
			"form-action 'none'; sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
	sum := sha256.Sum256([]byte("email-preview-v1\x00" + page))
	etag := fmt.Sprintf(`"email-%x"`, sum)
	w.Header().Set("ETag", etag)
	if strings.Contains(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = io.WriteString(w, page)
}

func stripEmailSearchHeaders(content string) string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	parts := strings.SplitN(normalized, "\n\n", 2)
	if len(parts) != 2 {
		return content
	}
	found := false
	for _, line := range strings.Split(parts[0], "\n") {
		lower := strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(lower, "subject:") ||
			strings.HasPrefix(lower, "from:") ||
			strings.HasPrefix(lower, "to:") {
			found = true
			continue
		}
		return content
	}
	if !found {
		return content
	}
	return parts[1]
}

func renderEmailBody(body string) string {
	if !looksLikeHTML(body) {
		return "<!doctype html><html><head>" + emailPreviewHead +
			"</head><body><pre>" + template.HTMLEscapeString(body) +
			"</pre></body></html>"
	}
	if page, ok := insertAfterOpeningTag(body, "head", emailPreviewHead); ok {
		return page
	}
	if page, ok := insertAfterOpeningTag(body, "html", "<head>"+emailPreviewHead+"</head>"); ok {
		return page
	}
	if page, ok := insertAfterOpeningTag(body, "body", emailPreviewHead); ok {
		return page
	}
	return "<!doctype html><html><head>" + emailPreviewHead + "</head><body>" + body + "</body></html>"
}

func looksLikeHTML(body string) bool {
	lower := strings.ToLower(strings.TrimSpace(body))
	if strings.HasPrefix(lower, "<!doctype") || strings.HasPrefix(lower, "<?xml") ||
		strings.HasPrefix(lower, "<!--") {
		return true
	}
	if !strings.HasPrefix(lower, "<") {
		return false
	}
	end := strings.IndexByte(lower, '>')
	if end < 2 {
		return false
	}
	tag := strings.TrimSpace(strings.TrimPrefix(lower[1:end], "/"))
	if fields := strings.Fields(tag); len(fields) > 0 {
		tag = fields[0]
	}
	switch tag {
	case "html", "head", "body", "meta", "style", "table", "div", "p", "span", "section", "main":
		return true
	default:
		return false
	}
}

func insertAfterOpeningTag(doc, tag, addition string) (string, bool) {
	lower := strings.ToLower(doc)
	start := strings.Index(lower, "<"+tag)
	if start < 0 {
		return doc, false
	}
	end := strings.IndexByte(doc[start:], '>')
	if end < 0 {
		return doc, false
	}
	end += start + 1
	return doc[:end] + addition + doc[end:], true
}

// isHighSensitivity mirrors core/api.IsHighSensitivity — duplicated
// here to avoid the ui→api import cycle. Both functions must stay
// in lockstep; adding a new level goes in both.
func isHighSensitivity(s string) bool {
	return s == "confidential" || s == "restricted"
}

// Download streams the archive blob (or the decrypted working copy
// when no archive exists yet) as an attachment. The audit-facing
// `?raw=1` escape hatch returns the untouched original_blob bytes
// verbatim — always encrypted for an encrypted upload, never
// post-processed — and is admin-scoped because that's the only
// caller with a legitimate reason to see the raw archive object.
func (s *Server) Download(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	if _, ok := s.authorizeBlob(w, r); !ok {
		return
	}
	raw := r.URL.Query().Get("raw") == "1"
	if raw {
		p := auth.FromContext(r.Context())
		if p == nil || p.Role != "admin" {
			http.Error(w, "raw= requires admin", http.StatusForbidden)
			return
		}
	}
	s.serveBlob(w, r, !raw /* preferArchive */, raw, "attachment")
}

func (s *Server) authorizeBlob(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return 0, false
	}
	principal := auth.FromContext(r.Context())
	if principal == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return 0, false
	}
	var systemID int64
	if codes, present := r.URL.Query()["system"]; present {
		if len(codes) != 1 || !systems.ValidCode(codes[0]) {
			http.NotFound(w, r)
			return 0, false
		}
		system, err := systems.ByCode(r.Context(), s.DB.Read, codes[0])
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return 0, false
		}
		if err != nil {
			s.serverError(w, r, err)
			return 0, false
		}
		systemID = system.ID
	}
	tokenSystemID := principal.TokenSystemID
	if principal.Kind == "token" && tokenSystemID == 0 {
		tokenSystemID = systems.DefaultID
	}
	var groups []int64
	if principal.UserID != 0 {
		groups, err = authz.LoadGroups(r.Context(), s.DB, principal.UserID)
		if err != nil {
			s.serverError(w, r, err)
			return 0, false
		}
	}
	err = s.Authz.Can(r.Context(), authz.Principal{
		UserID:        principal.UserID,
		Role:          principal.Role,
		Kind:          principal.Kind,
		Groups:        groups,
		SystemID:      systemID,
		TokenSystemID: tokenSystemID,
	}, authz.KindDocument, id, authz.PermView)
	if err == nil {
		return id, true
	}
	var denied *authz.ErrDenied
	if errors.As(err, &denied) {
		http.NotFound(w, r)
		return 0, false
	}
	s.serverError(w, r, err)
	return 0, false
}

func (s *Server) serveBlob(w http.ResponseWriter, r *http.Request, preferArchive, raw bool, disposition string) {
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Originals are preserved verbatim in the CAS — even when the
	// upload was an encrypted PDF, original_blob is the untouched
	// encrypted bytes. Once postingest decrypts, it writes a working
	// copy to decrypted_blob and flips encryption_state='decrypted'.
	// The serving order prefers the decrypted working copy so
	// browser PDF viewers don't keep prompting for the password.
	// The admin-only `raw` branch returns original_blob directly,
	// bypassing both archive and decrypted, for audit fetches that
	// need the untouched bytes.
	var (
		origBlob, archBlob, decBlob sql.NullString
		title, mime                 sql.NullString
	)
	// Trash bytes follow the owner/admin Trash scope, not grants to other readers.
	// The caller already checked ordinary document-view permission.
	principal := auth.FromContext(r.Context())
	err = s.DB.Read.QueryRowContext(r.Context(), `
		SELECT original_blob, archive_blob, decrypted_blob, title, mime_type
		FROM documents WHERE id = ? AND (trashed_at IS NULL OR owner_id = ? OR ?)
	`, id, principal.UserID, principal.Role == "admin").Scan(&origBlob, &archBlob, &decBlob, &title, &mime)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var (
		pick           string
		servingArchive bool
	)
	switch {
	case raw && origBlob.Valid:
		pick = origBlob.String
	case preferArchive && archBlob.Valid && archBlob.String != "":
		pick = archBlob.String
		servingArchive = true
	case decBlob.Valid && decBlob.String != "":
		pick = decBlob.String
	case origBlob.Valid:
		pick = origBlob.String
	}
	if pick == "" {
		http.NotFound(w, r)
		return
	}
	rc, err := s.CAS.Get(pick)
	if err != nil {
		if errors.Is(err, blob.ErrNotFound) {
			s.Log.Warn("ui.serveBlob.missing", "doc_id", id, "sha256", pick)
			http.NotFound(w, r)
			return
		}
		s.serverError(w, r, err)
		return
	}
	defer rc.Close()
	content, ok := rc.(io.ReadSeeker)
	if !ok {
		s.serverError(w, r, errors.New("CAS blob is not seekable"))
		return
	}

	contentType := mime.String
	if servingArchive {
		// Post-ingest can wrap a non-PDF original (e.g. JPEG) in a PDF.
		contentType = mimeutil.ApplicationPDF
	} else if contentType == "" {
		contentType = mimeutil.ApplicationOctetStream
	}
	// Safari cannot render PDFs under CSP sandbox. Require both the selected
	// type and the blob signature, not just a sender-supplied MIME label.
	if disposition == "inline" && mimeutil.Lookup(contentType).IsPDF() && hasPDFHeader(content) {
		contentType = mimeutil.ApplicationPDF
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// WebKit sizes its built-in PDF viewer with inline styles.
		w.Header().Set("Content-Security-Policy",
			"default-src 'none'; style-src 'unsafe-inline'; object-src 'self'; "+
				"frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
	}
	w.Header().Set("Content-Type", contentType)
	// ETag = content SHA-256 — blobs are content-addressed and immutable by
	// construction, so the strong validator is safe. Authenticated bytes must
	// revalidate on every use so logout, account changes and ACL revocation take
	// effect before a browser reuses its private cache.
	// Sensitivity-gated 202 responses take a different branch above
	// and stay Cache-Control: no-store so a later reveal isn't
	// masked by a stale cached gate.
	etag := `"` + pick + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	// Filename extension must match the bytes we're actually sending:
	// archive_blob is always a PDF (post-ingest guarantee); original_blob
	// keeps the doc's stored MIME. Hard-coding ".pdf" for both used to
	// send docx/xlsx/png with `filename="foo.pdf"` — Firefox reads the
	// filename hint, sees a non-PDF body, and drops into a "Save as PDF"
	// dialog. Deriving from MIME lets the browser render the original
	// inline where it can.
	ext := ".pdf"
	if !servingArchive && mime.Valid {
		ext = mimeutil.Extension(mime.String)
	}
	fname := safeFilename(title.String, ext)
	w.Header().Set("Content-Disposition", stdmime.FormatMediaType(disposition, map[string]string{
		"filename": fname,
	}))
	http.ServeContent(w, r, fname, time.Time{}, content)
}

func hasPDFHeader(content io.ReadSeeker) bool {
	reader, ok := content.(io.ReaderAt)
	if !ok {
		return false
	}
	var head [mimeutil.SniffBytes]byte
	n, err := reader.ReadAt(head[:], 0)
	return (err == nil || err == io.EOF) && mimeutil.DetectContentType(head[:n]) == mimeutil.ApplicationPDF
}

// ---------- render + helpers ----------

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	locale, direction := i18n.DefaultLocale, "ltr"
	if s.Catalogs != nil {
		catalog := s.Catalogs.ForRequest(r)
		locale, direction = catalog.Locale, catalog.Direction
	}
	t, ok := s.tmpls[locale][name]
	if !ok {
		s.serverError(w, r, fmt.Errorf("unknown template %q for locale %q", name, locale))
		return
	}
	values, ok := data.(map[string]any)
	if !ok {
		values = map[string]any{"Data": data}
	} else {
		values = maps.Clone(values)
	}
	values["Locale"] = locale
	values["Direction"] = direction
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Language", locale)
	if err := t.ExecuteTemplate(w, name, values); err != nil {
		s.Log.Error("ui.render", "template", name, "locale", locale, "err", err.Error())
	}
}

func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	if r == nil {
		s.Log.Error("ui.error.nil_request", "err", err.Error())
		return
	}
	s.Log.Error("ui.error", "path", r.URL.Path, "err", err.Error())
	http.Error(w, "server error", http.StatusInternalServerError)
}

func parsePathID(r *http.Request, key string) (int64, error) {
	v := r.PathValue(key)
	if v == "" {
		return 0, errors.New("missing path value")
	}
	return strconv.ParseInt(v, 10, 64)
}

// safeFilename strips path separators and control bytes; keeps
// unicode filename chars. Extension is enforced so a title-less
// doc doesn't download as an extension-less blob.
func safeFilename(title, ext string) string {
	if title == "" {
		title = "document"
	}
	out := make([]rune, 0, len(title))
	for _, r := range title {
		switch {
		case r == '/', r == '\\', r == 0:
			out = append(out, '_')
		case r < 0x20:
			// skip control bytes
		default:
			out = append(out, r)
		}
	}
	s := string(out)
	if ext != "" && !strings.HasSuffix(strings.ToLower(s), ext) {
		s += ext
	}
	return s
}
