// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/archivelock"
	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/db"
	migrations "github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	"github.com/johnnybravo-xyz/suchi/distro/internal/diagnostics"
)

func TestEnumerateEgressIncludesDatabaseRowsAndRedactsSecrets(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "suchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	migs, err := db.LoadMigrations(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, d, migs, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecWrite(ctx, `
		INSERT INTO users(id, email, display_name, role, created_at, updated_at)
		VALUES (1, 'admin@example.test', 'Admin', 'admin', 0, 0);
		INSERT INTO email_accounts(
			system_id, name, owner_id, provider, host, port, use_tls, folder,
			poll_interval_min, auth_method, username, sealed_secret,
			intake_policy, enabled, created_at, updated_at
		) VALUES (
			1, 'Bills', 1, 'custom', 'mail.example.test', 993, 1, 'INBOX',
			10, 'password', 'private-user', X'01',
			'{"rules":[{"selection":"files","content":"files_only"}]}', 1, 0, 0
		);
	`); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		OIDCIssuerURL:                    "https://id.example.test/tenant?hint=secret",
		IngestIMAPOAuthClientIDMicrosoft: "11111111-1111-1111-1111-111111111111",
		IngestIMAPOAuthScopesMicrosoft:   "offline_access",
		OCREngines:                       []string{"http", "tesseract"},
		OCRHTTPURL:                       "https://extract.example.test/private/token",
	}
	got, err := diagnostics.EnumerateEgress(ctx, d, cfg, "https://api.openai.com/v1?key=secret")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{
		"imap mail.example.test:993 (Bills)",
		"ai-model https://api.openai.com",
		"ocr-http https://extract.example.test",
		"oauth.microsoft https://login.microsoftonline.com/common",
		"oidc.discovery https://id.example.test/tenant",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("egress inventory missing %q:\n%s", want, joined)
		}
	}
	for _, secret := range []string{"private-user", "user:pass", "/private/token", "key=secret"} {
		if strings.Contains(joined, secret) {
			t.Errorf("egress inventory exposed %q:\n%s", secret, joined)
		}
	}
}

func TestResolveDoctorLLMEndpointRetainsEnvironmentFallbackForEmptySetting(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "suchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	migs, err := db.LoadMigrations(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, d, migs, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if err := settings.Set(ctx, d, settings.KeyLLMEndpointURL, ""); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{LLMEndpointURL: "http://127.0.0.1:11434/v1"}
	if got := resolveDoctorLLMEndpoint(ctx, d, cfg); got != cfg.LLMEndpointURL {
		t.Fatalf("endpoint = %q, want environment fallback %q", got, cfg.LLMEndpointURL)
	}
}

func TestDoctorOmitsBlockedRemoteHTTPModel(t *testing.T) {
	const endpoint = "http://model.example.test/v1"
	t.Setenv("LLM_ENDPOINT_URL", endpoint)
	t.Setenv("LLM_EGRESS_ACK", "true")
	cfg := &config.Config{LLMEndpointURL: endpoint, LLMEgressAck: true}
	if got := resolveDoctorLLMEndpoint(t.Context(), nil, cfg); got != "" {
		t.Fatalf("reported a blocked model endpoint: %q", got)
	}
}

func TestResolveDoctorSubscriptionEgress(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "suchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	migs, err := db.LoadMigrations(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, d, migs, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]any{settings.KeyLLMSubscriptionProvider: "openai_chatgpt", settings.KeyLLMEndpointURL: "", settings.KeyLLMEgressAck: true, settings.KeyLLMDisabled: false} {
		if err := settings.Set(ctx, d, key, value); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := resolveDoctorLLMEndpoint(ctx, d, &config.Config{})
	inventory, err := diagnostics.EnumerateEgress(ctx, d, &config.Config{}, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(inventory, "\n"), "ai-model https://chatgpt.com") {
		t.Fatalf("inventory = %v", inventory)
	}
	if got := resolveDoctorLLMEndpoint(ctx, d, &config.Config{LLMEndpointURL: "http://127.0.0.1:11434/v1"}); got != endpoint {
		t.Fatalf("config-file fallback suppressed subscription: %q", got)
	}
	t.Run("environment endpoint overrides subscription", func(t *testing.T) {
		t.Setenv("LLM_ENDPOINT_URL", "http://127.0.0.1:11434/v1")
		cfg := &config.Config{LLMEndpointURL: "http://127.0.0.1:11434/v1"}
		if got := resolveDoctorLLMEndpoint(ctx, d, cfg); got != cfg.LLMEndpointURL {
			t.Fatalf("endpoint = %q", got)
		}
	})
	t.Run("empty environment endpoint disables subscription", func(t *testing.T) {
		t.Setenv("LLM_ENDPOINT_URL", "")
		if got := resolveDoctorLLMEndpoint(ctx, d, &config.Config{}); got != "" {
			t.Fatalf("endpoint = %q", got)
		}
	})
	t.Run("environment consent overrides stored consent", func(t *testing.T) {
		t.Setenv("LLM_EGRESS_ACK", "false")
		if got := resolveDoctorLLMEndpoint(ctx, d, &config.Config{}); got != "" {
			t.Fatalf("endpoint = %q", got)
		}
	})

	for key, value := range map[string]any{settings.KeyLLMDisabled: true, settings.KeyLLMEgressAck: false} {
		if err := settings.Set(ctx, d, key, value); err != nil {
			t.Fatal(err)
		}
		if got := resolveDoctorLLMEndpoint(ctx, d, &config.Config{}); got != "" {
			t.Fatalf("endpoint with %s = %q", key, got)
		}
		if err := settings.Set(ctx, d, key, !value.(bool)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveDoctorDataDirFallsBackForUnavailableDefault(t *testing.T) {
	primaryParent := t.TempDir()
	primary := filepath.Join(primaryParent, "not-a-directory", "suchi")
	if err := os.WriteFile(filepath.Dir(primary), []byte("block mkdir"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallbackBase := t.TempDir()

	got, usedFallback, err := resolveDoctorDataDir(primary, true, func() (string, error) {
		return fallbackBase, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(fallbackBase, "suchi")
	if got != want || !usedFallback {
		t.Fatalf("resolveDoctorDataDir() = (%q, %t), want (%q, true)", got, usedFallback, want)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Fatalf("fallback directory was not created: info=%v err=%v", info, err)
	}
}

func TestResolveDoctorDataDirDoesNotReplaceExplicitPath(t *testing.T) {
	primaryParent := t.TempDir()
	primary := filepath.Join(primaryParent, "not-a-directory", "suchi")
	if err := os.WriteFile(filepath.Dir(primary), []byte("block mkdir"), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false

	got, usedFallback, err := resolveDoctorDataDir(primary, false, func() (string, error) {
		called = true
		return "", errors.New("must not be called")
	})
	if err == nil {
		t.Fatal("resolveDoctorDataDir() succeeded for an unavailable explicit path")
	}
	if got != "" || usedFallback || called {
		t.Fatalf("resolveDoctorDataDir() = (%q, %t, %v), fallback called=%t", got, usedFallback, err, called)
	}
}

func TestDoctorCredentialRecoveryAndInactiveRetention(t *testing.T) {
	if os.Getenv("SUCHI_DOCTOR_HELPER") == "1" {
		os.Exit(runDoctor(nil))
	}

	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "mounted-key")
	d, err := db.Open(ctx, filepath.Join(dir, "suchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := migrations.Prepare(ctx, d, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if err := settings.Set(ctx, d, settings.KeyBackupIntervalHours, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecWrite(ctx, `
		INSERT INTO audit_events(ts,actor_kind,action,object_kind,retained) VALUES
			(1,'server','ordinary','server',0), (1,'server','security','server',1),
			(unixepoch(),'server','recent','server',0)`); err != nil {
		t.Fatal(err)
	}

	// Exercise the real report and exit status without inheriting operator
	// config, external binaries, or a pinned BACKUP_INTERVAL.
	report := func(exit int, want ...string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestDoctorCredentialRecoveryAndInactiveRetention$")
		cmd.Env = []string{
			"SUCHI_DOCTOR_HELPER=1", "PUBLIC_URL=http://127.0.0.1:8000",
			"DATA_DIR=" + dir, "DECRYPT_KEY_FILE=" + path, "AUDIT_RETENTION_DAYS=7",
		}
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit {
			t.Fatalf("doctor: want exit %d, got %v\n%s", exit, err, out)
		}
		for _, text := range want {
			if !strings.Contains(string(out), text) {
				t.Errorf("doctor missing %q:\n%s", text, out)
			}
		}
	}
	report(0, "no sealed credentials", "AUDIT_RETENTION_DAYS=7 inactive", "BACKUP_INTERVAL=0", "non-retained audit rows past the window: 1\n")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("doctor created a key: %v", err)
	}
	key, err := crypto.LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	secret := "synthetic-credential"
	if err := settings.SaveLLMConfig(ctx, d, settings.LLMConfig{}, key, settings.LLMUpdates{APIKey: &secret}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
		report(0, "mode 0444", "readable by group or others", "0400")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	report(1, path, "restore the original key", "sealed credentials")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("doctor replaced a missing key: %v", err)
	}
	if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	report(1, path, "length 7", "restore the original key")
}

func TestOpenDoctorDBReadsBesideRunningServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "suchi.db")
	owner, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })

	d, err := openDoctorDB(t.Context(), path, false)
	if err != nil {
		t.Fatalf("openDoctorDB beside owner: %v", err)
	}
	var version int
	if err := d.Read.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := openDoctorDB(t.Context(), path, true); !errors.Is(err, archivelock.ErrArchiveInUse) {
		t.Fatalf("quarantine beside owner error = %v, want archive_in_use", err)
	}
}
