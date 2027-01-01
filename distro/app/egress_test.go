// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"bytes"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/core/db"
	migrations "github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	"github.com/johnnybravo-xyz/suchi/distro/internal/diagnostics"
	llmclassifier "github.com/johnnybravo-xyz/suchi/plugins/llm-classifier"
)

func openEgressDB(t *testing.T) *db.DB {
	t.Helper()
	ctx := t.Context()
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
	return d
}

func egressLog(t *testing.T, d *db.DB, endpoint string) string {
	t.Helper()
	inventory, err := diagnostics.EnumerateEgress(t.Context(), d, &config.Config{}, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	logEgressSurface(slog.New(slog.NewTextHandler(&output, nil)), inventory)
	return output.String()
}

func TestVisionOCREgressRedactsProviderPath(t *testing.T) {
	cfg := &config.Config{VisionOCRURL: "https://vision.example/private-tenant/v1/chat/completions"}
	destinations, err := diagnostics.EnumerateEgress(t.Context(), openEgressDB(t), cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	output := strings.Join(destinations, "\n")
	if !strings.Contains(output, "on-demand vision-ocr https://vision.example") || strings.Contains(output, "private-tenant") {
		t.Fatalf("unexpected vision destination: %s", output)
	}
}

func TestSubscriptionEgressLog(t *testing.T) {
	d := openEgressDB(t)
	subscriptions := llmclassifier.NewSubscriptions(d, nil)
	for _, enabled := range []bool{true, false} {
		endpoint := resolveLLMEgressEndpoint(settings.LLMConfig{SubscriptionProvider: llmclassifier.OpenAIChatGPT}, enabled, subscriptions)
		output := egressLog(t, d, endpoint)
		if strings.Contains(output, "configured llm-classifier https://chatgpt.com") != enabled ||
			!strings.Contains(output, "on-demand chatgpt.login https://auth.openai.com") ||
			!strings.Contains(output, "on-demand chatgpt.models https://chatgpt.com") ||
			strings.Contains(output, "/backend-api") {
			t.Fatalf("enabled=%v: %s", enabled, output)
		}
	}
}

func TestEgressLogDistinguishesMicrosoftSignInFromMailboxRefresh(t *testing.T) {
	d := openEgressDB(t)
	if output := egressLog(t, d, ""); !strings.Contains(output, "on-demand oauth.microsoft ") || strings.Contains(output, "configured ") {
		t.Fatalf("stock install reported an automatic integration: %s", output)
	}
	if _, err := d.ExecWrite(t.Context(), `
		INSERT INTO users(id, email, display_name, role, created_at, updated_at)
		VALUES (1, 'admin@example.test', 'Admin', 'admin', 0, 0);
		INSERT INTO email_accounts(
			system_id, name, owner_id, provider, host, port, auth_method, username,
			sealed_secret, enabled, created_at, updated_at
		) VALUES (1, 'Bills', 1, 'microsoft', 'mail.example.test', 993, 'xoauth2',
			'private-user', X'01', 1, 0, 0);
	`); err != nil {
		t.Fatal(err)
	}
	output := egressLog(t, d, "")
	if !strings.Contains(output, "configured oauth.microsoft ") || !strings.Contains(output, "configured imap mail.example.test:993") ||
		strings.Contains(output, "on-demand oauth.microsoft ") || strings.Contains(output, "private-user") {
		t.Fatalf("missing or unredacted mailbox integration: %s", output)
	}
	if _, err := d.ExecWrite(t.Context(), `UPDATE email_accounts SET enabled=0`); err != nil {
		t.Fatal(err)
	}
	if output := egressLog(t, d, ""); !strings.Contains(output, "on-demand oauth.microsoft ") || strings.Contains(output, "configured ") {
		t.Fatalf("disabled mailbox reported as active: %s", output)
	}
}
