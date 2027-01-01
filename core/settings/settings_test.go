// SPDX-License-Identifier: AGPL-3.0-or-later

package settings_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/db"
	compatibility "github.com/johnnybravo-xyz/suchi/core/db/compatibility"
	migrations "github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/settings"
)

type testSecretBox struct{}

func (testSecretBox) Seal(plaintext []byte) ([]byte, error) {
	return append([]byte("sealed:"), plaintext...), nil
}

func (testSecretBox) Open(ciphertext []byte) ([]byte, error) {
	if !bytes.HasPrefix(ciphertext, []byte("sealed:")) {
		return nil, errors.New("bad ciphertext")
	}
	return bytes.TrimPrefix(ciphertext, []byte("sealed:")), nil
}

func setupDB(t *testing.T) *db.DB {
	t.Helper()
	clearRuntimeConfigEnv(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	migs, err := db.LoadMigrations(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := db.Migrate(ctx, d, migs, log); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAutomaticPolicyMigrationPreservesExplicitOptOut(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "upgrade.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	migs, err := db.LoadMigrations(compatibility.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := db.Migrate(ctx, d, migs[:2], log); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetMany(ctx, d, map[string]any{
		"llm.date_auto_apply":                   false,
		"classification.archive_auto_threshold": 0.85,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, d, migs, log); err != nil {
		t.Fatal(err)
	}
	enabled, err := settings.ResolveAutoApply(ctx, d.Read)
	if err != nil || enabled {
		t.Fatalf("upgrade lost opt-out: enabled=%t err=%v", enabled, err)
	}
	if cfg := settings.ResolveArchiveClassifierConfig(ctx, d); cfg.AutoThreshold != 0.85 {
		t.Fatalf("upgrade lost automatic threshold: %+v", cfg)
	}
}

func TestAutomaticPolicyDoesNotTreatInvalidSettingsAsDefault(t *testing.T) {
	d := setupDB(t)
	for _, value := range []any{nil, "true"} {
		if err := settings.Set(t.Context(), d, settings.KeyClassificationAutoApply, value); err != nil {
			t.Fatal(err)
		}
		enabled, err := settings.ResolveAutoApply(t.Context(), d.Read)
		if err == nil || enabled {
			t.Fatalf("invalid policy %v enabled automation: enabled=%t err=%v", value, enabled, err)
		}
	}
}

func clearRuntimeConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"LLM_ENDPOINT_URL", "LLM_MODEL", "LLM_API_KEY", "LLM_API_KEY_FILE",
		"LLM_EGRESS_ACK", "LLM_CONFIDENCE_THRESHOLD",
		"INGEST_FS_DIR", "INGEST_FS_OWNER_EMAIL", "INGEST_FS_SYSTEM",
		"BACKUP_INTERVAL", "OCR_LANGUAGES",
	} {
		value, present := os.LookupEnv(key)
		_ = os.Unsetenv(key)
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func TestGet_MissingReturnsErrNotFound(t *testing.T) {
	d := setupDB(t)
	var out string
	err := settings.Get(context.Background(), d, "nonexistent.key", &out)
	if !errors.Is(err, settings.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestSet_RoundTripString(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if err := settings.Set(ctx, d, "test.key", "hello"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := settings.Get(ctx, d, "test.key", &got); err != nil {
		t.Fatal(err)
	}
	if got != "hello" {
		t.Errorf("got %q, want %q", got, "hello")
	}
}

func TestSet_Overwrite(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	_ = settings.Set(ctx, d, "k", "v1")
	if err := settings.Set(ctx, d, "k", "v2"); err != nil {
		t.Fatal(err)
	}
	var got string
	_ = settings.Get(ctx, d, "k", &got)
	if got != "v2" {
		t.Errorf("overwrite failed: got %q", got)
	}
}

func TestSetMany_RollsBackOnError(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if _, err := d.Write.ExecContext(ctx, `
		CREATE TRIGGER reject_bad_setting
		BEFORE INSERT ON settings WHEN NEW.key = 'bad'
		BEGIN SELECT RAISE(ABORT, 'rejected'); END
	`); err != nil {
		t.Fatal(err)
	}

	err := settings.SetMany(ctx, d, map[string]any{"good": "saved", "bad": "rejected"})
	if err == nil {
		t.Fatal("expected batch failure")
	}
	var got string
	if err := settings.Get(ctx, d, "good", &got); !errors.Is(err, settings.ErrNotFound) {
		t.Fatalf("batch partially committed: value=%q err=%v", got, err)
	}
}

func TestRestoreManyIfCurrentPreservesConcurrentSave(t *testing.T) {
	d := setupDB(t)
	ctx := t.Context()
	if err := settings.Set(ctx, d, "watch.dir", "before"); err != nil {
		t.Fatal(err)
	}
	keys := []string{"watch.dir", "watch.owner"}
	var previous, written map[string]settings.RawValue
	if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		previous, err = settings.SnapshotInTx(ctx, tx, keys)
		if err != nil {
			return err
		}
		written, err = settings.SetManyInTx(ctx, tx, map[string]any{
			"watch.dir":   "failed reload",
			"watch.owner": int64(1),
		}, 2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := settings.SetMany(ctx, d, map[string]any{
		"watch.dir":   "concurrent save",
		"watch.owner": int64(2),
	}); err != nil {
		t.Fatal(err)
	}
	restored, err := settings.RestoreManyIfCurrent(ctx, d, written, previous)
	if err != nil {
		t.Fatal(err)
	}
	if restored {
		t.Fatal("stale failed reload overwrote a concurrent save")
	}
	var dir string
	var owner int64
	if err := settings.Get(ctx, d, "watch.dir", &dir); err != nil {
		t.Fatal(err)
	}
	if err := settings.Get(ctx, d, "watch.owner", &owner); err != nil {
		t.Fatal(err)
	}
	if dir != "concurrent save" || owner != 2 {
		t.Fatalf("settings after stale rollback = (%q,%d)", dir, owner)
	}
}

func TestRestoreManyIfCurrentRestoresExactPriorRows(t *testing.T) {
	d := setupDB(t)
	ctx := t.Context()
	if _, err := d.ExecWrite(ctx, `
		INSERT INTO settings(key,value_json,updated_at)
		VALUES('watch.dir','"before"',7)`); err != nil {
		t.Fatal(err)
	}
	keys := []string{"watch.dir", "watch.owner"}
	var previous, written map[string]settings.RawValue
	if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		previous, err = settings.SnapshotInTx(ctx, tx, keys)
		if err != nil {
			return err
		}
		written, err = settings.SetManyInTx(ctx, tx, map[string]any{
			"watch.dir":   "failed reload",
			"watch.owner": int64(1),
		}, 8)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	restored, err := settings.RestoreManyIfCurrent(ctx, d, written, previous)
	if err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("unchanged failed write was not restored")
	}
	assertRawSetting(t, d, "watch.dir", `"before"`, 7)
	var owner int64
	if err := settings.Get(ctx, d, "watch.owner", &owner); !errors.Is(err, settings.ErrNotFound) {
		t.Fatalf("previously absent owner survived rollback: owner=%d err=%v", owner, err)
	}
}

func assertRawSetting(t *testing.T, d *db.DB, key, valueJSON string, updatedAt int64) {
	t.Helper()
	var gotJSON string
	var gotUpdatedAt int64
	if err := d.Read.QueryRow(`
		SELECT value_json,updated_at FROM settings WHERE key=?`, key,
	).Scan(&gotJSON, &gotUpdatedAt); err != nil {
		t.Fatal(err)
	}
	if gotJSON != valueJSON || gotUpdatedAt != updatedAt {
		t.Fatalf("%s=(%q,%d), want (%q,%d)", key, gotJSON, gotUpdatedAt, valueJSON, updatedAt)
	}
}

func TestSet_RoundTripStruct(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	type T struct{ A, B string }
	if err := settings.Set(ctx, d, "s", T{A: "x", B: "y"}); err != nil {
		t.Fatal(err)
	}
	var got T
	_ = settings.Get(ctx, d, "s", &got)
	if got.A != "x" || got.B != "y" {
		t.Errorf("struct mismatch: %+v", got)
	}
}

func TestDelete(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	_ = settings.Set(ctx, d, "kill.me", "yes")
	if err := settings.Delete(ctx, d, "kill.me"); err != nil {
		t.Fatal(err)
	}
	var got string
	err := settings.Get(ctx, d, "kill.me", &got)
	if !errors.Is(err, settings.ErrNotFound) {
		t.Errorf("delete didn't clear key: err=%v", err)
	}
}

func TestSetupState_Empty(t *testing.T) {
	d := setupDB(t)
	s, err := settings.LoadSetupState(context.Background(), d, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.StartedAt != nil {
		t.Error("setup without an admin should not have started_at")
	}
	if s.FilingTreeChosen {
		t.Error("fresh setup should not have a filing-tree choice")
	}
}

func TestSetupState_StartsWithFirstAdmin(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if _, err := d.Write.ExecContext(ctx, `
		INSERT INTO users(email, display_name, role, created_at, updated_at)
		VALUES ('member@example.test', 'Member', 'member', 50, 50),
		       ('later@example.test', 'Later admin', 'admin', 200, 200),
		       ('first@example.test', 'First admin', 'admin', 100, 100)
	`); err != nil {
		t.Fatal(err)
	}
	s, err := settings.LoadSetupState(ctx, d, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.StartedAt == nil || *s.StartedAt != 100 {
		t.Fatalf("started_at = %v, want 100", s.StartedAt)
	}
}

func TestSetupState_LoadsCurrentPreset(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if _, err := d.Write.ExecContext(ctx, `UPDATE jd_systems SET preset_id = 'household' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	s, err := settings.LoadSetupState(ctx, d, 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.CurrentPreset != "household" {
		t.Fatalf("setup state = %#v", s)
	}
	if !s.FilingTreeChosen {
		t.Error("an applied preset should count as a filing-tree choice")
	}
}

func TestSetupState_ImportedTaxonomyCountsAsChoice(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if _, err := d.Write.ExecContext(ctx, `UPDATE jd_systems SET preset_id = 'custom-archive' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	s, err := settings.LoadSetupState(ctx, d, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !s.FilingTreeChosen {
		t.Error("an imported taxonomy should count as a filing-tree choice")
	}
}

func TestResolveLLMConfig_Precedence(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	envFB := settings.LLMConfig{
		EndpointURL:         "http://env.example/v1",
		Model:               "env-model",
		APIKey:              "env-key",
		EgressAck:           false,
		ConfidenceThreshold: 0.7,
	}
	// No settings written yet: use the boot fallback.
	got, err := settings.ResolveLLMConfig(ctx, d, envFB, testSecretBox{})
	if err != nil {
		t.Fatal(err)
	}
	if got != envFB {
		t.Errorf("empty settings should pass env through, got %+v", got)
	}
	// Database settings fill fields that were not explicitly configured.
	_ = settings.Set(ctx, d, settings.KeyLLMEndpointURL, "http://override.local/v1")
	_ = settings.Set(ctx, d, settings.KeyLLMEgressAck, true)
	got, err = settings.ResolveLLMConfig(ctx, d, envFB, testSecretBox{})
	if err != nil {
		t.Fatal(err)
	}
	if got.EndpointURL != "http://override.local/v1" {
		t.Errorf("settings should override endpoint, got %q", got.EndpointURL)
	}
	if got.Model != "env-model" {
		t.Errorf("unset settings should stay env, got model=%q", got.Model)
	}
	if !got.EgressAck {
		t.Errorf("egress_ack should follow settings, got false")
	}

	// An explicit environment/file value wins over the stored value.
	t.Setenv("LLM_ENDPOINT_URL", "http://env.example/v1")
	t.Setenv("LLM_EGRESS_ACK", "false")
	got, err = settings.ResolveLLMConfig(ctx, d, envFB, testSecretBox{})
	if err != nil {
		t.Fatal(err)
	}
	if got.EndpointURL != envFB.EndpointURL || got.EgressAck {
		t.Errorf("boot configuration should win, got %+v", got)
	}
}

func TestResolveLLMConfig_StoredDisabledWhenUnpinned(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	envFB := settings.LLMConfig{
		EndpointURL: "https://api.example.com/v1",
		Model:       "env-model",
		APIKey:      "env-key",
		EgressAck:   true,
	}
	if err := settings.SaveLLMConfig(ctx, d, settings.LLMConfig{
		EndpointURL: envFB.EndpointURL,
		Model:       envFB.Model,
		EgressAck:   true,
		Disabled:    true,
	}, testSecretBox{}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := settings.ResolveLLMConfig(ctx, d, envFB, testSecretBox{})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Disabled {
		t.Fatal("stored disabled state was not applied to an unpinned endpoint")
	}
	if got.EndpointURL != envFB.EndpointURL || got.Model != envFB.Model {
		t.Fatalf("disabled config should retain its connection fields: %#v", got)
	}
}

func TestLLMAPIKey_SealedAndResolved(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	box := testSecretBox{}
	apiKey := "secret-key"
	if err := settings.SaveLLMConfig(ctx, d, settings.LLMConfig{}, box, &apiKey); err != nil {
		t.Fatal(err)
	}

	var stored map[string]any
	if err := settings.Get(ctx, d, settings.KeyLLMAPIKeySealed, &stored); err != nil {
		t.Fatal(err)
	}
	if stored["ciphertext"] == "secret-key" {
		t.Fatal("API key stored in plaintext")
	}

	got, err := settings.ResolveLLMConfig(ctx, d, settings.LLMConfig{}, box)
	if err != nil {
		t.Fatal(err)
	}
	if got.APIKey != "secret-key" {
		t.Fatalf("APIKey = %q", got.APIKey)
	}
}

func TestVisionOCRSealedSnapshot(t *testing.T) {
	ctx, d, box := t.Context(), setupDB(t), testSecretBox{}
	if got, err := settings.LoadVisionOCR(ctx, d, box); err != nil || got != (settings.VisionOCRConfig{Mode: "off"}) {
		t.Fatalf("unset vision OCR: %+v, %v", got, err)
	}
	cfg := settings.VisionOCRConfig{
		Mode: "custom", EndpointURL: "https://vision.example.test/v1/chat/completions",
		Model: "vision", EgressAck: true, APIKey: "private-vision-key",
	}
	if err := settings.SaveVisionOCR(ctx, d, cfg, box); err != nil {
		t.Fatal(err)
	}
	var stored json.RawMessage
	if err := settings.Get(ctx, d, settings.KeyVisionOCR, &stored); err != nil {
		t.Fatal(err)
	}
	public, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(cfg.APIKey)) || bytes.Contains(public, []byte(cfg.APIKey)) {
		t.Fatal("vision API key exposed in storage or public JSON")
	}
	wantPublic := cfg
	wantPublic.APIKey = ""
	if got, err := settings.LoadVisionOCR(ctx, d, nil); err != nil || got != wantPublic {
		t.Fatalf("public vision OCR settings: %+v, %v", got, err)
	}

	replacement := cfg
	replacement.EndpointURL = "https://other.example.test/v1/chat/completions"
	replacement.APIKey = "other-key"
	if err := settings.SaveVisionOCR(ctx, d, replacement, nil); err == nil {
		t.Fatal("accepted a key without secret storage")
	}
	if got, err := settings.LoadVisionOCR(ctx, d, box); err != nil || got != cfg {
		t.Fatalf("failed replacement changed endpoint or key: %v", err)
	}
}

func TestVisionOCRClearsCustomKey(t *testing.T) {
	ctx, d, box := t.Context(), setupDB(t), testSecretBox{}
	cfg := settings.VisionOCRConfig{
		Mode: "custom", EndpointURL: "https://vision.example.test/v1/chat/completions",
		Model: "vision", EgressAck: true, APIKey: "private-vision-key",
	}
	for _, mode := range []string{"custom", "classifier", "off"} {
		if err := settings.SaveVisionOCR(ctx, d, cfg, box); err != nil {
			t.Fatal(err)
		}
		next := cfg
		next.Mode = mode
		if mode == "custom" {
			next.APIKey = ""
		}
		if err := settings.SaveVisionOCR(ctx, d, next, nil); err != nil {
			t.Fatal(err)
		}
		next.APIKey = ""
		if mode == "off" {
			next = settings.VisionOCRConfig{Mode: "off"}
		}
		if got, err := settings.LoadVisionOCR(ctx, d, box); err != nil || got != next {
			t.Fatalf("%s retained a custom key or returned incorrect settings: %v", mode, err)
		}
	}
}

func TestResearchContextModeDefaultsValidatesAndPersists(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if got := settings.ResolveResearchContextMode(ctx, d); got != settings.ResearchContextBalanced {
		t.Fatalf("missing mode = %q, want balanced", got)
	}
	if err := settings.Set(ctx, d, settings.KeyResearchContext, "future-mode"); err != nil {
		t.Fatal(err)
	}
	if got := settings.ResolveResearchContextMode(ctx, d); got != settings.ResearchContextBalanced {
		t.Fatalf("invalid stored mode = %q, want balanced", got)
	}
	if err := settings.SaveResearchContextMode(ctx, d, settings.ResearchContextDetailed); err != nil {
		t.Fatal(err)
	}
	if got := settings.ResolveResearchContextMode(ctx, d); got != settings.ResearchContextDetailed {
		t.Fatalf("stored mode = %q, want detailed", got)
	}
	if err := settings.SaveResearchContextMode(ctx, d, "unbounded"); err == nil {
		t.Fatal("invalid mode was saved")
	}
}

func TestSaveLLMConfig_ExplicitEmptyKeyOverridesUnpinnedFallback(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	empty := ""
	if err := settings.SaveLLMConfig(ctx, d, settings.LLMConfig{
		EndpointURL: "http://127.0.0.1:11434/v1", Model: "local",
	}, testSecretBox{}, &empty); err != nil {
		t.Fatal(err)
	}
	got, err := settings.ResolveLLMConfig(ctx, d, settings.LLMConfig{APIKey: "environment-key"}, testSecretBox{})
	if err != nil {
		t.Fatal(err)
	}
	if got.APIKey != "" {
		t.Fatalf("API key = %q, want explicit empty stored value", got.APIKey)
	}
}

func TestResolveScanConfigPrecedence(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if err := settings.SetMany(ctx, d, map[string]any{
		settings.KeyScanASNMode:   "split",
		settings.KeyScanASNPrefix: "BOX-",
		settings.KeyScanSplitDPI:  300,
	}); err != nil {
		t.Fatal(err)
	}
	fallback := settings.ScanConfig{ASNMode: "off", ASNPrefix: "ASN", SplitDPI: 150}
	if got := settings.ResolveScanConfig(ctx, d, fallback); got != (settings.ScanConfig{
		ASNMode: "split", ASNPrefix: "BOX-", SplitDPI: 300,
	}) {
		t.Fatalf("stored scan config = %+v", got)
	}

	t.Setenv("SCAN_ASN_MODE", "assign")
	t.Setenv("SCAN_ASN_PREFIX", "ENV")
	t.Setenv("SCAN_SPLIT_DPI", "450")
	pinned := settings.ScanConfig{ASNMode: "assign", ASNPrefix: "ENV", SplitDPI: 450}
	if got := settings.ResolveScanConfig(ctx, d, pinned); got != pinned {
		t.Fatalf("pinned scan config = %+v, want %+v", got, pinned)
	}

	if got := settings.ResolveScanConfig(ctx, d, fallback); got != pinned {
		t.Fatalf("environment scan config = %+v, want %+v", got, pinned)
	}
	pins := settings.PinnedScanKeys()
	if !pins.Mode || !pins.Prefix || !pins.DPI || !pins.Any() {
		t.Fatalf("pinned scan keys = %+v, want all pinned", pins)
	}
}

func TestResolveFSWatchConfig_Precedence(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	envFB := settings.FSWatchConfig{Dir: "/env/dir", OwnerEmail: "env@e.com"}
	_ = settings.Set(ctx, d, settings.KeyFSWatchDir, "/settings/dir")
	got := settings.ResolveFSWatchConfig(ctx, d, envFB)
	if got.Dir != "/settings/dir" {
		t.Errorf("settings dir should win, got %q", got.Dir)
	}
	if got.OwnerEmail != "env@e.com" {
		t.Errorf("unset owner should stay env, got %q", got.OwnerEmail)
	}
	if err := settings.Set(ctx, d, settings.KeyFSWatchOwnerID, int64(42)); err != nil {
		t.Fatal(err)
	}
	got = settings.ResolveFSWatchConfig(ctx, d, envFB)
	if got.OwnerID != 42 || got.OwnerEmail != "" {
		t.Fatalf("database owner should resolve by id: %+v", got)
	}
	t.Setenv("INGEST_FS_OWNER_EMAIL", envFB.OwnerEmail)
	got = settings.ResolveFSWatchConfig(ctx, d, envFB)
	if got.OwnerID != 0 || got.OwnerEmail != envFB.OwnerEmail {
		t.Fatalf("configured owner email should remain a boundary value: %+v", got)
	}
	t.Setenv("INGEST_FS_DIR", envFB.Dir)
	got = settings.ResolveFSWatchConfig(ctx, d, envFB)
	if got.Dir != envFB.Dir {
		t.Errorf("configured dir should win, got %q", got.Dir)
	}
}

func TestResolveRuntimePreferences_Precedence(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	if err := settings.SetMany(ctx, d, map[string]any{
		settings.KeyBackupIntervalHours: 0,
		settings.KeyOCRLanguages:        []string{"deu", "eng"},
	}); err != nil {
		t.Fatal(err)
	}
	got := settings.ResolveRuntimePreferences(ctx, d, settings.RuntimePreferences{
		BackupInterval: 24 * time.Hour,
		OCRLanguages:   []string{"fra"},
	})
	if got.BackupInterval != 0 {
		t.Fatalf("backup interval = %s, want disabled", got.BackupInterval)
	}
	if len(got.OCRLanguages) != 2 || got.OCRLanguages[0] != "deu" || got.OCRLanguages[1] != "eng" {
		t.Fatalf("OCR languages = %#v", got.OCRLanguages)
	}
	t.Setenv("BACKUP_INTERVAL", "12h")
	t.Setenv("OCR_LANGUAGES", "fra")
	got = settings.ResolveRuntimePreferences(ctx, d, settings.RuntimePreferences{
		BackupInterval: 12 * time.Hour,
		OCRLanguages:   []string{"fra"},
	})
	if got.BackupInterval != 12*time.Hour || len(got.OCRLanguages) != 1 || got.OCRLanguages[0] != "fra" {
		t.Fatalf("boot preferences should win: %#v", got)
	}
}

func TestSubscriptionConfigPersistsAndEndpointOverrideWins(t *testing.T) {
	d := setupDB(t)
	ctx := context.Background()
	cfg := settings.LLMConfig{SubscriptionProvider: "example", Model: "account-model", EgressAck: true, ConfidenceThreshold: .7}
	if err := settings.SaveLLMConfig(ctx, d, cfg, nil, nil); err != nil {
		t.Fatal(err)
	}
	resolved, err := settings.ResolveLLMConfig(ctx, d, settings.LLMConfig{}, nil)
	if err != nil || resolved != cfg {
		t.Fatalf("subscription roundtrip: %+v %v", resolved, err)
	}
	t.Setenv("LLM_ENDPOINT_URL", "http://localhost:11434/v1")
	resolved, err = settings.ResolveLLMConfig(ctx, d, settings.LLMConfig{EndpointURL: "http://localhost:11434/v1"}, nil)
	if err != nil || resolved.SubscriptionProvider != "" || resolved.EndpointURL != "http://localhost:11434/v1" {
		t.Fatalf("boot override: %+v %v", resolved, err)
	}
}
