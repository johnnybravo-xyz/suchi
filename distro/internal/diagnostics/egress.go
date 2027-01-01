// SPDX-License-Identifier: AGPL-3.0-or-later

package diagnostics

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"

	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/emailaccounts"
	"github.com/johnnybravo-xyz/suchi/core/ingest/emailwatch/oauth"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	llmclassifier "github.com/johnnybravo-xyz/suchi/plugins/llm-classifier"
)

// EnumerateEgress is shared by the boot log and doctor so both report the
// same effective, redacted surface, including integrations saved in SQLite.
// Configured integrations can run automatically. On-demand destinations
// require an explicit action. Neither label records a network request.
func EnumerateEgress(ctx context.Context, d *db.DB, cfg *config.Config, llmEndpointURL string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(value string) {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	if cfg.OIDCIssuerURL != "" {
		add("configured oidc.discovery " + redactURL(cfg.OIDCIssuerURL, true))
	}
	microsoft := "on-demand oauth.microsoft "
	var queryErrs []error
	accounts, err := emailaccounts.ListEnabled(ctx, d)
	if err != nil {
		queryErrs = append(queryErrs, fmt.Errorf("mailboxes: %w", err))
	} else {
		for _, account := range accounts {
			add(fmt.Sprintf("configured imap %s (%s)", net.JoinHostPort(account.Host, fmt.Sprint(account.Port)), account.Name))
			if account.AuthMethod == emailaccounts.AuthXOAuth2 {
				// An enabled mailbox may refresh its token while polling.
				microsoft = "configured oauth.microsoft "
			}
		}
	}
	if oauth.UsableClientID(cfg.IngestIMAPOAuthClientIDMicrosoft) || oauth.UsableClientID(oauth.DefaultClientID) {
		add(microsoft + oauth.Authority)
	}
	add("on-demand chatgpt.login " + redactURL(llmclassifier.ChatGPTAuthURL, false))
	add("on-demand chatgpt.models " + redactURL(llmclassifier.ChatGPTEndpoint, false))
	if llmEndpointURL != "" {
		add("configured llm-classifier " + redactURL(llmEndpointURL, false))
	}
	if slices.Contains(cfg.OCREngines, "http") && cfg.OCRHTTPURL != "" {
		add("configured ocr-http " + redactURL(cfg.OCRHTTPURL, false))
	}
	visionURL := cfg.VisionOCRURL
	if visionURL == "" {
		if saved, err := settings.LoadVisionOCR(ctx, d, nil); err != nil {
			queryErrs = append(queryErrs, err)
		} else {
			visionURL = saved.EndpointURL
		}
	}
	if visionURL != "" {
		add("on-demand vision-ocr " + redactURL(visionURL, false))
	}
	sort.Strings(out)
	return out, errors.Join(queryErrs...)
}

// redactURL removes credentials, query strings, and fragments. keepPath is
// useful for tenant-scoped OIDC issuers; integration destinations only need
// their origin in logs and diagnostics.
func redactURL(raw string, keepPath bool) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "<invalid-url>"
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	if !keepPath {
		u.Path = ""
		u.RawPath = ""
	}
	return u.String()
}
