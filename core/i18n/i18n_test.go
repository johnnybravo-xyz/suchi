// SPDX-License-Identifier: AGPL-3.0-or-later

package i18n

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/fstest"
)

func TestPartialCatalog(t *testing.T) {
	registry, err := newRegistry(fstest.MapFS{
		"en.yaml":    {Data: []byte("meta.direction: ltr\ntitle: Sign in\ncount: '%d files'")},
		"fr.yaml":    {Data: []byte("meta.direction: ltr\ntitle: Connexion")},
		"pt-BR.yaml": {Data: []byte("meta.direction: ltr\ntitle: Entrar")},
	}, "*.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "pt-BR, en;q=0.8")
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "fr-CA"})
	catalog := registry.ForRequest(req)
	if catalog.Locale != "fr" || catalog.Msg("title") != "Connexion" || catalog.Msgf("count", 3) != "3 files" {
		t.Fatalf("expected French title and English count, got %q, %q", catalog.Msg("title"), catalog.Msgf("count", 3))
	}
	if got := registry.Preferred("pt_br"); got == nil || got.Locale != "pt-BR" {
		t.Fatalf("regional preference = %v", got)
	}
	if got := registry.Resolve("de-DE").Locale; got != "en" {
		t.Fatalf("unsupported browser language resolved to %q", got)
	}
}

func TestRejectsInvalidTranslations(t *testing.T) {
	for _, invalid := range []string{"unknown: Bonjour", "title: '  '", "title: '%s'", "title: Bonjour"} {
		_, err := newRegistry(fstest.MapFS{
			"en.yaml": {Data: []byte("meta.direction: ltr\ntitle: 'Document %d'")},
			"fr.yaml": {Data: []byte("meta.direction: ltr\n" + invalid)},
		}, "*.yaml", nil)
		if err == nil {
			t.Errorf("accepted invalid translation %q", invalid)
		}
	}
}

func TestRegistryDiscoversGermanFixture(t *testing.T) {
	english, err := fs.ReadFile(catalogFS, "strings/en.yaml")
	if err != nil {
		t.Fatal(err)
	}
	german, err := fs.ReadFile(os.DirFS("."), "testdata/strings/de.yaml")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := newRegistry(fstest.MapFS{
		"catalogs/en.yaml": {Data: english},
		"catalogs/de.yaml": {Data: german},
	}, "catalogs/*.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := registry.Available(); len(got) != 2 || got[0] != "en" || got[1] != "de" {
		t.Fatalf("Available() = %v, want [en de]", got)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Language", "de-DE,de;q=0.9,en;q=0.8")
	catalog := registry.ForRequest(req)
	if catalog.Locale != "de" || catalog.Direction != "ltr" || catalog.Msg("auth.login.title") != "Anmelden" {
		t.Fatalf("German request catalog = locale=%q dir=%q title=%q", catalog.Locale, catalog.Direction, catalog.Msg("auth.login.title"))
	}
}

func TestLookupAndMissingMarker(t *testing.T) {
	registry, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog := registry.Resolve("en")
	if got, ok := catalog.Lookup("auth.login.title"); !ok || got != "Sign in" {
		t.Fatalf("Lookup(auth.login.title) = %q, %v", got, ok)
	}
	if got := catalog.Msg("missing.key"); got != "!missing.key!" {
		t.Fatalf("Msg(missing.key) = %q", got)
	}
}
