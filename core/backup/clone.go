// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/settings"
)

// Include provider-specific credentials as well as the endpoint API key.
const cloneConnectionSettings = `key GLOB 'llm.*_sealed' OR key GLOB 'ingest.fs_watch_*' OR key IN (?, ?, ?)`

// IsolateClone strips copied access and integration credentials from a staged,
// offline database. Keep mailbox IDs for document provenance, and keep the
// archive key for local two-factor authentication and PDF recovery.
func IsolateClone(ctx context.Context, d *db.DB) error {
	return d.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			PRAGMA secure_delete = ON;
			DELETE FROM sessions;
			DELETE FROM mobile_pairings;
			DELETE FROM api_tokens;
			DELETE FROM share_links;
			UPDATE email_accounts SET enabled = 0, sealed_secret = X'',
				oauth_account_id = NULL, tls_ca_file = NULL, updated_at = unixepoch();
			DELETE FROM settings WHERE `+cloneConnectionSettings,
			settings.KeyLLMEndpointURL, settings.KeyLLMSubscriptionProvider, settings.KeyVisionOCR); err != nil {
			return fmt.Errorf("isolate clone: %w", err)
		}
		_, err := settings.SetManyInTx(ctx, tx, map[string]any{
			settings.KeyLLMDisabled:  true,
			settings.KeyLLMEgressAck: false,
		}, time.Now().Unix())
		return err
	})
}

// CheckClone checks the pre-start database only. Environment and configuration
// file overrides can enable integrations independently of these settings.
func CheckClone(ctx context.Context, d *db.DB) error {
	var issue string
	err := d.Read.QueryRowContext(ctx, `
		SELECT CASE
			WHEN EXISTS (SELECT 1 FROM sessions) THEN 'browser sessions'
			WHEN EXISTS (SELECT 1 FROM mobile_pairings) THEN 'pending pairings'
			WHEN EXISTS (SELECT 1 FROM api_tokens) THEN 'API tokens'
			WHEN EXISTS (SELECT 1 FROM share_links) THEN 'share links'
			WHEN EXISTS (SELECT 1 FROM email_accounts WHERE enabled <> 0 OR sealed_secret <> X''
				OR oauth_account_id IS NOT NULL OR tls_ca_file IS NOT NULL) THEN 'mailbox access'
			WHEN EXISTS (SELECT 1 FROM settings WHERE `+cloneConnectionSettings+`) THEN 'integration settings'
			WHEN NOT EXISTS (SELECT 1 FROM settings WHERE key = ? AND value_json = 'true') THEN 'LLM not disabled'
			WHEN NOT EXISTS (SELECT 1 FROM settings WHERE key = ? AND value_json = 'false') THEN 'LLM consent not cleared'
			ELSE ''
		END`, settings.KeyLLMEndpointURL, settings.KeyLLMSubscriptionProvider, settings.KeyVisionOCR,
		settings.KeyLLMDisabled, settings.KeyLLMEgressAck).Scan(&issue)
	if err != nil {
		return fmt.Errorf("check clone isolation: %w", err)
	}
	if issue != "" {
		return fmt.Errorf("clone not isolated: %s", issue)
	}
	return nil
}
