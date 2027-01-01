// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"os"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/settings"
)

func TestIsolateClone(t *testing.T) {
	ctx := t.Context()
	d := newDB(t)
	if _, err := d.ExecWrite(ctx, `
		INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
			VALUES(1,'admin@example.test','Admin','admin','local-hash',1,1);
		INSERT INTO local_auth_totp(user_id,secret_ciphertext,last_used_step,enabled_at) VALUES(1,X'01',42,1);
		INSERT INTO local_auth_recovery_codes(user_id,code_digest,created_at) VALUES(1,X'02',1);
		INSERT INTO decryption_passwords(owner_id,ciphertext,created_at,system_id) VALUES(1,X'03',1,1);
		INSERT INTO sessions(id,user_id,created_at,expires_at,last_seen_at) VALUES('session',1,1,9999999999,1);
		INSERT INTO mobile_pairings(user_id,code_hash,name,expires_at,system_id)
			VALUES(1,printf('%064d',1),'phone',9999999999,1);
		INSERT INTO api_tokens(id,user_id,name,token_hash,scopes,created_at,source,system_id)
			VALUES(1,1,'phone','hash','documents:read',1,'mobile_pairing',1);
		INSERT INTO device_folders(token_id,folder_id,name,updated_at) VALUES(1,'folder','Scans',1);
		INSERT INTO jd_areas(system_id,code_start,code_end,name,position) VALUES(1,10,19,'Finance',1);
		INSERT INTO jd_categories(id,system_id,area_start,code,name) VALUES(1,1,10,11,'Invoices');
		INSERT INTO documents(id,system_id,owner_id,original_blob,original_size,jd_category_id,created_at,updated_at)
			VALUES(1,1,1,'original',10,1,1,1);
		INSERT INTO share_links(system_id,token,doc_ids_json,created_by,visibility,created_at)
			VALUES(1,'share','[1]',1,'public',1);
		INSERT INTO email_accounts(id,system_id,name,owner_id,provider,host,port,auth_method,username,
			sealed_secret,oauth_account_id,created_at,updated_at)
			VALUES(1,1,'Mail',1,'outlook','mail.example.test',993,'xoauth2','user',X'04','account',1,1);
		INSERT INTO document_sources(document_id,kind,observed_at,email_account_id) VALUES(1,'mailbox',1,1);
		INSERT INTO settings(key,value_json,updated_at) VALUES
			('llm.endpoint_url','"https://model.example.test"',1), ('llm.api_key_sealed','{}',1),
			('llm.subscription_provider','"openai_chatgpt"',1), ('llm.chatgpt_sealed','{}',1),
			('llm.disabled','false',1), ('llm.egress_ack','true',1),
			('ingest.fs_watch_dir','"/incoming"',1), ('ingest.fs_watch_owner_id','1',1),
			('ingest.fs_watch_system','"A01"',1);
	`); err != nil {
		t.Fatal(err)
	}
	vision := settings.VisionOCRConfig{
		Mode: "classifier", EndpointURL: "https://model.example.test/v1/chat/completions",
		Model: "vision", EgressAck: true,
	}
	if err := settings.SaveVisionOCR(ctx, d, vision, nil); err != nil {
		t.Fatal(err)
	}
	if err := IsolateClone(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := CheckClone(ctx, d); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err := d.Read.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM users WHERE id=1 AND password_hash='local-hash' AND disabled=0)
			AND EXISTS (SELECT 1 FROM local_auth_totp WHERE secret_ciphertext=X'01' AND last_used_step=42)
			AND EXISTS (SELECT 1 FROM local_auth_recovery_codes WHERE code_digest=X'02')
			AND EXISTS (SELECT 1 FROM decryption_passwords WHERE ciphertext=X'03')
			AND EXISTS (SELECT 1 FROM documents d JOIN document_sources s ON s.document_id=d.id
				JOIN email_accounts a ON a.id=s.email_account_id
				WHERE d.original_blob='original' AND a.enabled=0 AND length(a.sealed_secret)=0)
			AND NOT EXISTS (SELECT 1 FROM device_folders)
	`).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("local access, recovery, provenance or device cleanup: ok=%t err=%v", preserved, err)
	}

	// Check effective settings without config-file or environment overrides.
	for _, k := range []string{"LLM_ENDPOINT_URL", "LLM_API_KEY", "LLM_API_KEY_FILE", "LLM_EGRESS_ACK",
		"INGEST_FS_DIR", "INGEST_FS_OWNER_EMAIL", "INGEST_FS_SYSTEM"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	llm, err := settings.ResolveLLMConfig(ctx, d, settings.LLMConfig{}, nil)
	if err != nil || !llm.Disabled || llm.EgressAck || llm.EndpointURL != "" || llm.SubscriptionProvider != "" {
		t.Fatalf("model integration still configured or unreadable: %v", err)
	}
	if watch := settings.ResolveFSWatchConfig(ctx, d, settings.FSWatchConfig{}); watch != (settings.FSWatchConfig{}) {
		t.Fatal("watcher still configured")
	}
	if got, err := settings.LoadVisionOCR(ctx, d, nil); err != nil || got != (settings.VisionOCRConfig{Mode: "off"}) {
		t.Fatalf("vision OCR still configured or unreadable: %v", err)
	}
	if err := settings.SaveVisionOCR(ctx, d, vision, nil); err != nil {
		t.Fatal(err)
	}
	if err := CheckClone(ctx, d); err == nil {
		t.Fatal("accepted copied vision OCR consent even though inference is disabled")
	}
	if err := settings.Delete(ctx, d, settings.KeyVisionOCR); err != nil {
		t.Fatal(err)
	}
	if err := settings.Set(ctx, d, "llm.chatgpt_sealed", "copied"); err != nil {
		t.Fatal(err)
	}
	if err := CheckClone(ctx, d); err == nil {
		t.Fatal("accepted copied subscription credentials even though inference is disabled")
	}
}
