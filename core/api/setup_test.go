// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Archive configuration validation tests. Focused on boundary checks that keep
// bad inputs out of SQL / shell / settings — not the happy-path
// integration flow (that's exercised by hack/local-ingest-test.sh +
// deploy/mail-mbsync/smoke-test.sh).

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	suchicrypto "github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/jd"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

func TestEmailNormalization(t *testing.T) {
	good := map[string]string{
		"a@b.co":                           "a@b.co",
		" USER@Example.COM ":               "user@example.com",
		"u+tag@e.io":                       "u+tag@e.io",
		"first.last@sub.domain.tld":        "first.last@sub.domain.tld",
		strings.Repeat("a", 249) + "@b.co": strings.Repeat("a", 249) + "@b.co",
	}
	bad := []string{
		"", "no-at-sign", "@nope.com", "user@", "user@host",
		"has space@e.com", "\"quoted\"@e.com", "back\\slash@e.com",
		"<inline>@e.com", "user;drop@e.com", auth.ReservedDevEmail,
		auth.ReservedDemoCorpusEmail, strings.Repeat("a", 250) + "@b.co",
	}
	for input, want := range good {
		if got, err := auth.NormalizeEmail(input); err != nil || got != want {
			t.Errorf("NormalizeEmail(%q)=(%q,%v), want (%q,nil)", input, got, err, want)
		}
	}
	for _, input := range bad {
		if got, err := auth.NormalizeEmail(input); err == nil {
			t.Errorf("NormalizeEmail(%q)=(%q,nil), want error", input, got)
		}
	}
}

func TestModelSafe(t *testing.T) {
	good := []string{
		"gpt-4o-mini", "llama3.1:8b", "claude-3-5-sonnet-20241022",
		"microsoft/DialoGPT", "mistral/mistral-large",
	}
	badKnown := []string{
		"", "has space", "has;semi", "has$dollar",
		"has|pipe", "has`tick", "has'quote",
	}
	for _, m := range good {
		if !modelSafe.MatchString(m) {
			t.Errorf("expected valid: %q", m)
		}
	}
	for _, m := range badKnown {
		if modelSafe.MatchString(m) {
			t.Errorf("expected invalid: %q", m)
		}
	}
}

func TestArchiveOverviewCountsRespectVisibility(t *testing.T) {
	s, mux := newSystemsBoundaryServer(t)
	seedMember(t, s, 7, `[]`)
	if _, err := s.DB.Write.ExecContext(t.Context(), `
		UPDATE users SET disabled=1 WHERE id=6;
		UPDATE jd_systems SET code='S01' WHERE id=1;
		INSERT INTO jd_systems(id, code, name, taxonomy, created_at, updated_at)
		VALUES (2, 'S02', 'Second', 'jd', 0, 0);
		INSERT OR IGNORE INTO jd_system_members(system_id, user_id, created_at) VALUES (1, 5, 0), (1, 7, 0);
		INSERT INTO automations(system_id, name, enabled, suspended, created_at, updated_at)
		VALUES (1, 'on', 1, 0, 0, 0), (1, 'off', 0, 0, 0, 0), (1, 'paused', 1, 1, 0, 0), (2, 'other', 1, 0, 0, 0);
		INSERT INTO email_accounts(system_id, name, owner_id, provider, host, port, auth_method, username,
			sealed_secret, enabled, created_at, updated_at)
		VALUES (1, 'mine', 5, 'custom', 'mail', 993, 'password', 'a', x'01', 1, 0, 0),
		       (1, 'off', 5, 'custom', 'mail', 993, 'password', 'b', x'01', 0, 0, 0),
		       (1, 'admin', 1, 'custom', 'mail', 993, 'password', 'c', x'01', 1, 0, 0),
		       (2, 'other', 1, 'custom', 'mail', 993, 'password', 'd', x'01', 1, 0, 0)
	`); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path   string
		actor  *pluginapi.Principal
		status int
		want   map[string]int
	}{
		{"/api/admin/users?counts=1", adminPrincipal(1), 200, map[string]int{"count": 4}},
		{"/api/admin/users?counts=1", memberPrincipal(5), 403, nil},
		{"/api/automations/?counts=1&system=S01", memberPrincipal(5), 200, map[string]int{"enabled_count": 2}},
		{"/api/automations/?counts=1&system=S02", memberPrincipal(5), 404, nil},
		{"/api/email-accounts?counts=1&system=S01", adminPrincipal(1), 200, map[string]int{"count": 3, "enabled_count": 2}},
		{"/api/email-accounts?counts=1&system=S01", memberPrincipal(5), 200, map[string]int{"count": 2, "enabled_count": 1}},
		{"/api/email-accounts?counts=1&system=S01", memberPrincipal(7), 403, nil},
		{"/api/email-accounts?counts=1&system=S02", memberPrincipal(5), 404, nil},
	} {
		w := systemsBoundaryRequest(mux, http.MethodGet, tc.path, "", tc.actor)
		if w.Code != tc.status {
			t.Fatalf("%s user %d: status=%d, want %d: %s", tc.path, tc.actor.UserID, w.Code, tc.status, w.Body.String())
		}
		if tc.want != nil {
			var got map[string]int
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !maps.Equal(got, tc.want) {
				t.Fatalf("%s user %d: got %s, want %v: %v", tc.path, tc.actor.UserID, w.Body.String(), tc.want, err)
			}
		}
	}
}

func TestSetupStateReturnsOnlyFilingTreeReminderState(t *testing.T) {
	d := openTestDB(t)
	seedUser(t, d, 1)
	if _, err := d.Write.Exec(`
		UPDATE users SET created_at=100 WHERE id=1;
		UPDATE jd_systems SET preset_id='blank' WHERE id=1
	`); err != nil {
		t.Fatal(err)
	}
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	req := httptest.NewRequest(http.MethodGet, "/api/admin/setup/state", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()

	s.SetupState(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"started_at":         float64(100),
		"current_preset":     "blank",
		"filing_tree_chosen": true,
	}
	if !maps.Equal(state, want) {
		t.Fatalf("state=%#v want=%#v", state, want)
	}
}

func TestSetupStateDistinguishesBuiltInFromCustomImportWithSameID(t *testing.T) {
	d := openTestDB(t)
	seedUser(t, d, 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := jd.ApplyPreset(t.Context(), d, log, "solo", jd.ApplyPresetOpts{SystemID: 1, ActorID: 1}); err != nil {
		t.Fatal(err)
	}
	s := &Server{Actions: testActions(t), DB: d, Log: log}
	readState := func() struct {
		CurrentPreset        string `json:"current_preset"`
		CurrentPresetBuiltIn bool   `json:"current_preset_builtin"`
	} {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/admin/setup/state", nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
			Kind: "user", UserID: 1, Role: "admin",
		}))
		rec := httptest.NewRecorder()
		s.SetupState(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var state struct {
			CurrentPreset        string `json:"current_preset"`
			CurrentPresetBuiltIn bool   `json:"current_preset_builtin"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}

	if state := readState(); state.CurrentPreset != "solo" || !state.CurrentPresetBuiltIn {
		t.Fatalf("ready-made state = %+v", state)
	}
	if _, err := d.Write.Exec(`UPDATE jd_systems SET preset_sha256='custom-file-hash' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if state := readState(); state.CurrentPreset != "solo" || state.CurrentPresetBuiltIn {
		t.Fatalf("custom import state = %+v", state)
	}
}

func TestSaveLLMSettings_SealsKeyAndActivatesLive(t *testing.T) {
	d := openTestDB(t)
	key, err := suchicrypto.LoadOrCreateKey(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	active := false
	s := &Server{Actions: testActions(t),
		DB:      d,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		LLMAEAD: key,
		LLMReloader: func(context.Context) error {
			active = true
			return nil
		},
		LLMStatusReader: func(ctx context.Context) (LLMSettingsStatus, error) {
			cfg, err := settings.ResolveLLMConfig(ctx, d, settings.LLMConfig{}, key)
			if err != nil {
				return LLMSettingsStatus{}, err
			}
			return LLMSettingsStatus{
				Enabled:             !cfg.Disabled && cfg.EndpointURL != "",
				Active:              active,
				EndpointURL:         cfg.EndpointURL,
				Model:               cfg.Model,
				EgressAck:           cfg.EgressAck,
				HasAPIKey:           cfg.APIKey != "",
				ConfidenceThreshold: cfg.ConfidenceThreshold,
			}, nil
		},
	}
	body := `{"endpoint_url":"http://127.0.0.1:11434/v1","model":"qwen2.5:7b","api_key":"top-secret","confidence_threshold":0.8,"archive_enabled":false,"archive_review_threshold":0.6}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()

	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Active bool `json:"active"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.Active || !active {
		t.Fatal("first-time activation did not apply to the running classifier")
	}
	var responseFields map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &responseFields); err != nil {
		t.Fatal(err)
	}
	if _, ok := responseFields["restart_required"]; ok {
		t.Fatal("live settings response still exposes restart_required")
	}

	var stored map[string]any
	if err := settings.Get(req.Context(), d, settings.KeyLLMAPIKeySealed, &stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.Body.String(), "top-secret") {
		t.Fatal("response exposed API key")
	}
	resolved, err := settings.ResolveLLMConfig(req.Context(), d, settings.LLMConfig{}, key)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.APIKey != "top-secret" || resolved.Model != "qwen2.5:7b" {
		t.Fatalf("resolved config = %#v", resolved)
	}
	if resolved.ConfidenceThreshold != 0.8 {
		t.Fatalf("model score threshold = %v", resolved.ConfidenceThreshold)
	}
	archive := settings.ResolveArchiveClassifierConfig(req.Context(), d)
	if archive.Enabled || archive.ReviewThreshold != 0.6 {
		t.Fatalf("archive config = %#v", archive)
	}
	if _, ok := stored["ciphertext"]; !ok {
		t.Fatalf("stored key is not a sealed envelope: %#v", stored)
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/api/admin/settings/llm", nil)
	statusReq = statusReq.WithContext(auth.WithPrincipal(statusReq.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	statusRec := httptest.NewRecorder()
	s.GetLLMSettings(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status endpoint=%d body=%s", statusRec.Code, statusRec.Body.String())
	}
	if strings.Contains(statusRec.Body.String(), "top-secret") {
		t.Fatal("status response exposed API key")
	}
	var status LLMSettingsStatus
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.HasAPIKey || !status.Enabled || !status.Active {
		t.Fatalf("unexpected masked status: %#v", status)
	}
	if status.ArchiveEnabled || status.ArchiveReview != 0.6 {
		t.Fatalf("archive status = %#v", status)
	}

	clearBody := `{"endpoint_url":"http://127.0.0.1:11434/v1","model":"qwen2.5:7b","clear_api_key":true}`
	clearReq := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(clearBody))
	clearReq = clearReq.WithContext(auth.WithPrincipal(clearReq.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	clearRec := httptest.NewRecorder()
	s.SaveLLMSettings(clearRec, clearReq)
	if clearRec.Code != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", clearRec.Code, clearRec.Body.String())
	}
	cleared, err := settings.ResolveLLMConfig(clearReq.Context(), d,
		settings.LLMConfig{APIKey: "environment-key"}, key)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.APIKey != "" {
		t.Fatalf("cleared API key resolved to %q", cleared.APIKey)
	}
	clearedStatus, err := s.loadLLMSettingsStatus(clearReq.Context())
	if err != nil {
		t.Fatal(err)
	}
	if clearedStatus.HasAPIKey {
		t.Fatal("masked status still reports an API key after explicit clear")
	}
}

func TestResearchContextSettingsAreAdminOwnedAndIndependent(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if err := settings.SetMany(ctx, d, map[string]any{
		settings.KeyLLMEndpointURL: "https://models.example.test/v1",
		settings.KeyLLMModel:       "archive-model",
		settings.KeyLLMEgressAck:   true,
	}); err != nil {
		t.Fatal(err)
	}
	reloads := 0
	s := &Server{Actions: testActions(t),
		DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		LLMReloader: func(context.Context) error { reloads++; return nil },
	}
	request := func(method, body string, principal *pluginapi.Principal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/admin/settings/llm", strings.NewReader(body))
		if principal != nil {
			req = req.WithContext(auth.WithPrincipal(req.Context(), principal))
		}
		rec := httptest.NewRecorder()
		if method == http.MethodGet {
			s.GetLLMSettings(rec, req)
		} else {
			s.PatchLLMSettings(rec, req)
		}
		return rec
	}
	admin := &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"}
	member := &pluginapi.Principal{Kind: "user", UserID: 2, Role: "member"}

	if rec := request(http.MethodGet, "", admin); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"research_context_mode":"balanced"`) {
		t.Fatalf("default GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPatch, `{"research_context_mode":"detailed"}`, member); rec.Code != http.StatusForbidden {
		t.Fatalf("member PATCH status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPatch, `{"research_context_mode":"unbounded"}`, admin); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "bad_research_context_mode") {
		t.Fatalf("invalid PATCH status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPatch, `{"research_context_mode":"focused","enabled":true}`, admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("extra field PATCH status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPatch, `{"research_context_mode":"detailed"}`, admin); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"research_context_mode":"detailed"`) {
		t.Fatalf("valid PATCH status=%d body=%s", rec.Code, rec.Body.String())
	}
	if reloads != 0 {
		t.Fatalf("standalone context save reloaded provider %d times", reloads)
	}
	var endpoint, model string
	var egress bool
	if err := settings.Get(ctx, d, settings.KeyLLMEndpointURL, &endpoint); err != nil {
		t.Fatal(err)
	}
	if err := settings.Get(ctx, d, settings.KeyLLMModel, &model); err != nil {
		t.Fatal(err)
	}
	if err := settings.Get(ctx, d, settings.KeyLLMEgressAck, &egress); err != nil {
		t.Fatal(err)
	}
	if endpoint != "https://models.example.test/v1" || model != "archive-model" || !egress {
		t.Fatalf("unrelated LLM settings changed: endpoint=%q model=%q egress=%t",
			endpoint, model, egress)
	}
}

func TestSaveLLMSettingsPreservesPendingDates(t *testing.T) {
	s := newChatTestServer(t)
	seedChatDoc(t, s, 17, 1, "Boarding pass", "Date 06 Aug 2026", "", false)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		INSERT INTO document_intelligence(
			document_id, intelligence_type, role, value_json, sort_value,
			raw_text, evidence_text, confidence, status, extractor,
			source_blob, extraction_version, created_at, updated_at
		) VALUES
			(17, 'date', 'service', '{"date":"2026-08-06","precision":"day"}',
			 '2026-08-06', '06 Aug 2026', 'Date 06 Aug 2026', 0.95, 'pending',
			 'llm-classifier', 'chat-17', 2, 0, 0),
			(17, 'date', 'issued', '{"date":"2026-07-01","precision":"day"}',
			 '2026-07-01', '01 Jul 2026', 'Issued 01 Jul 2026', 0.65, 'pending',
			 'llm-classifier', 'chat-17', 2, 0, 0)
	`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(
		`{"endpoint_url":"http://127.0.0.1:11434/v1","model":"qwen2.5:7b","confidence_threshold":0.7}`,
	)).WithContext(auth.WithPrincipal(context.Background(), adminPrincipal(1)))
	rec := httptest.NewRecorder()
	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	for value, want := range map[string]string{"2026-08-06": "pending", "2026-07-01": "pending"} {
		var status string
		if err := s.DB.Read.QueryRowContext(context.Background(), `
			SELECT status FROM document_intelligence
			WHERE document_id = 17 AND sort_value = ?
		`, value).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != want {
			t.Fatalf("date %s status=%q want=%q", value, status, want)
		}
	}
}

func TestApplicationModeIsIndependentAndNeverAcceptsPendingDates(t *testing.T) {
	s := newChatTestServer(t)
	ctx := context.Background()
	seedChatDoc(t, s, 17, 1, "Boarding pass", "Date 2026-08-06", "", false)
	dateID := seedDateIntelligence(t, s, 17, "pending", "2026-08-06")
	if err := settings.SetMany(ctx, s.DB, map[string]any{
		settings.KeyLLMEndpointURL: "https://models.example.test/v1",
		settings.KeyLLMModel:       "saved-model", settings.KeyLLMEgressAck: true,
		settings.KeyLLMDisabled: true, settings.KeyResearchContext: settings.ResearchContextDetailed,
		settings.KeyArchiveAuto: 0.85,
	}); err != nil {
		t.Fatal(err)
	}
	s.LLMReloader = func(context.Context) error {
		t.Fatal("application-mode save reloaded the provider")
		return nil
	}
	patch := func(body string, actor *pluginapi.Principal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/admin/settings/llm", strings.NewReader(body)).
			WithContext(auth.WithPrincipal(ctx, actor))
		rec := httptest.NewRecorder()
		s.PatchLLMSettings(rec, req)
		return rec
	}
	member := &pluginapi.Principal{Kind: "user", UserID: 2, Role: "member"}
	if rec := patch(`{"auto_apply":false}`, member); rec.Code != http.StatusForbidden {
		t.Fatalf("member changed application mode: %d %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{`{}`, `{"auto_apply":null}`, `{"auto_apply":"false"}`,
		`{"suggestions_enabled":null}`, `{"suggestions_enabled":"false"}`, `{"suggestions_enabled":false,"auto_apply":true}`,
		`{"auto_apply":false,"research_context_mode":"focused"}`,
		`{"auto_apply":false,"research_context_mode":null}`, `{"auto_apply":false,"enabled":true}`} {
		if rec := patch(body, adminPrincipal(1)); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid policy patch %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	for _, enabled := range []bool{false, true} {
		before, err := s.loadLLMSettingsStatus(ctx)
		if err != nil || before.SuggestionsEnabled != enabled {
			t.Fatalf("unexpected initial suggestions policy: %+v %v", before, err)
		}
		if rec := patch(fmt.Sprintf(`{"suggestions_enabled":%t}`, !enabled), adminPrincipal(1)); rec.Code != http.StatusOK {
			t.Fatalf("suggestions patch failed: %d %s", rec.Code, rec.Body.String())
		}
		after, err := s.loadLLMSettingsStatus(ctx)
		if err != nil || after.SuggestionsEnabled == enabled || after.AutoApply != before.AutoApply || after.Enabled {
			t.Fatalf("suggestions patch changed model or application policy: %+v %v", after, err)
		}
		body := fmt.Sprintf(`{"auto_apply":%t}`, enabled)
		if rec := patch(body, adminPrincipal(1)); rec.Code != http.StatusOK {
			t.Fatalf("policy patch failed: %d %s", rec.Code, rec.Body.String())
		}
		status, err := s.loadLLMSettingsStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if status.AutoApply != enabled || status.Enabled || status.EndpointURL != "https://models.example.test/v1" ||
			status.Model != "saved-model" || !status.EgressAck || status.ArchiveAuto != 0.85 ||
			status.ResearchContextMode != "detailed" {
			t.Fatalf("policy patch changed unrelated state: %+v", status)
		}
		var statusDate string
		var reviewed sql.NullInt64
		if err := s.DB.Read.QueryRowContext(ctx, `SELECT status,reviewed_at FROM document_intelligence WHERE id=?`, dateID).Scan(&statusDate, &reviewed); err != nil {
			t.Fatal(err)
		}
		if statusDate != "pending" || reviewed.Valid {
			t.Fatalf("settings accepted pending date: %s %+v", statusDate, reviewed)
		}
	}
}

func TestModelSettingsCannotChangeApplicationMode(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if err := settings.Set(ctx, d, settings.KeyClassificationAutoApply, false); err != nil {
		t.Fatal(err)
	}
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm",
		strings.NewReader(`{"enabled":false,"auto_apply":true}`)).
		WithContext(auth.WithPrincipal(ctx, adminPrincipal(1)))
	rec := httptest.NewRecorder()
	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("model save accepted policy change: status=%d body=%s", rec.Code, rec.Body.String())
	}
	enabled, err := settings.ResolveAutoApply(ctx, d.Read)
	if err != nil || enabled {
		t.Fatalf("model save changed policy: enabled=%t err=%v", enabled, err)
	}
}

func TestSaveLLMSettings_Disables(t *testing.T) {
	d := openTestDB(t)
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	body := `{"enabled":false,"endpoint_url":"http://127.0.0.1:11434/v1","model":"qwen2.5:7b"}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()
	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if _, ok := response["restart_required"]; ok {
		t.Fatal("disable response still exposes restart_required")
	}
	resolved, err := settings.ResolveLLMConfig(req.Context(), d, settings.LLMConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Disabled {
		t.Fatal("disabled state was not persisted")
	}
}

func TestSaveLLMSettings_RejectsEndpointQuery(t *testing.T) {
	d := openTestDB(t)
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	body := `{"endpoint_url":"http://127.0.0.1:11434/v1?key=secret","model":"qwen2.5:7b"}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()
	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad_url") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLLMSettingsRequireHTTPSAndConsentForRemoteEndpoints(t *testing.T) {
	s := &Server{DB: openTestDB(t), LLMTester: func(context.Context, LLMTestConfig) (LLMTestResult, error) {
		t.Fatal("blocked endpoint reached the connection test")
		return LLMTestResult{}, nil
	}}
	for _, tc := range []struct {
		body string
		code string
	}{
		{`{"endpoint_url":"http://models.example.test/private","model":"test","egress_ack":true}`, "bad_url"},
		{`{"endpoint_url":"https://models.example.test/private","model":"test"}`, "egress_ack_required"},
	} {
		for _, handler := range []http.HandlerFunc{s.SaveLLMSettings, s.TestLLMSettings} {
			req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(tc.body))
			req = req.WithContext(auth.WithPrincipal(req.Context(), adminPrincipal(1)))
			rec := httptest.NewRecorder()
			handler(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) || strings.Contains(rec.Body.String(), "/private") {
				t.Fatalf("%s: status=%d body=%s", tc.body, rec.Code, rec.Body.String())
			}
		}
	}
	var endpoint string
	if err := settings.Get(t.Context(), s.DB, settings.KeyLLMEndpointURL, &endpoint); !errors.Is(err, settings.ErrNotFound) {
		t.Fatalf("blocked endpoint was saved: %q, err=%v", endpoint, err)
	}
}

func TestLLMSettingsTest_UsesCandidateWithoutSaving(t *testing.T) {
	d := openTestDB(t)
	called := false
	s := &Server{Actions: testActions(t),
		DB:  d,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		LLMTester: func(_ context.Context, cfg LLMTestConfig) (LLMTestResult, error) {
			called = true
			if cfg.EndpointURL != "http://127.0.0.1:11434/v1" || cfg.Model != "qwen2.5:7b" || cfg.APIKey != "candidate" {
				t.Fatalf("unexpected candidate: %#v", cfg)
			}
			return LLMTestResult{Title: "Connection test", Confidence: 0.91, ElapsedMS: 12}, nil
		},
	}
	body := `{"endpoint_url":"http://127.0.0.1:11434/v1","model":"qwen2.5:7b","api_key":"candidate"}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm/test", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()
	s.TestLLMSettings(rec, req)
	if rec.Code != http.StatusOK || !called {
		t.Fatalf("status=%d called=%v body=%s", rec.Code, called, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"title":"Connection test"`) ||
		!strings.Contains(rec.Body.String(), `"elapsed_ms":12`) {
		t.Fatalf("sanitized test result missing: %s", rec.Body.String())
	}
	var endpoint string
	if err := settings.Get(req.Context(), d, settings.KeyLLMEndpointURL, &endpoint); !errors.Is(err, settings.ErrNotFound) {
		t.Fatalf("test endpoint persisted candidate config: endpoint=%q err=%v", endpoint, err)
	}
}

type testUpstreamError struct{ status int }

func (e testUpstreamError) Error() string           { return "private provider error" }
func (e testUpstreamError) UpstreamStatusCode() int { return e.status }

func TestLLMSettingsTest_ExplainsMissingModelWithoutProviderDetails(t *testing.T) {
	d := openTestDB(t)
	var logs bytes.Buffer
	s := &Server{Actions: testActions(t),
		DB:  d,
		Log: slog.New(slog.NewTextHandler(&logs, nil)),
		LLMTester: func(context.Context, LLMTestConfig) (LLMTestResult, error) {
			return LLMTestResult{}, testUpstreamError{status: http.StatusNotFound}
		},
	}
	body := `{"endpoint_url":"http://127.0.0.1:11434/v1","model":"missing"}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm/test", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()
	s.TestLLMSettings(rec, req)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "could not find this model") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "private provider error") || strings.Contains(logs.String(), "private provider error") {
		t.Fatalf("provider details leaked: %s %s", rec.Body.String(), logs.String())
	}
}

func TestSaveLLMSettings_RejectsConfidenceOutsideWebBounds(t *testing.T) {
	d := openTestDB(t)
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	body := `{"endpoint_url":"http://127.0.0.1:11434/v1","model":"qwen2.5:7b","confidence_threshold":0.2}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()
	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad_confidence_threshold") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSaveLLMSettingsRejectsInvalidArchiveThresholds(t *testing.T) {
	d := openTestDB(t)
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	body := `{"enabled":false,"archive_review_threshold":0.95}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()
	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad_archive_thresholds") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLegacyReviewCeilingDoesNotBlockUnrelatedModelSave(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if err := settings.Set(ctx, d, settings.KeyArchiveReview, 0.9); err != nil {
		t.Fatal(err)
	}
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(`{"enabled":false,"archive_enabled":true}`))
	req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{
		Kind: "user", UserID: 1, Role: "admin",
	}))
	rec := httptest.NewRecorder()
	s.SaveLLMSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("existing review ceiling blocked model save: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var review, automatic float64
	if err := settings.Get(ctx, d, settings.KeyArchiveReview, &review); err != nil {
		t.Fatal(err)
	}
	if err := settings.Get(ctx, d, settings.KeyArchiveAuto, &automatic); err != nil {
		t.Fatal(err)
	}
	if review != 0.9 || automatic <= review || automatic > 0.95 {
		t.Fatalf("legacy review threshold not preserved with valid automatic range: review=%v automatic=%v", review, automatic)
	}
}

func TestSetupRuntimeSettingsApplyLiveAndReadBack(t *testing.T) {
	d := openTestDB(t)
	seedUser(t, d, 1)
	preferenceReloads, scanReloads, fsReloads := 0, 0, 0
	s := &Server{Actions: testActions(t),
		DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RuntimePreferencesReloader: func(context.Context) error {
			preferenceReloads++
			return nil
		},
		ScanSettingsReloader: func(context.Context) error {
			scanReloads++
			return nil
		},
		FSWatchReloader: func(context.Context) error {
			fsReloads++
			return nil
		},
	}
	admin := &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"}

	prefReq := httptest.NewRequest(http.MethodPost, "/api/admin/settings/preferences",
		strings.NewReader(`{"backup_interval_hours":12,"ocr_languages":["deu","eng"]}`))
	prefReq = prefReq.WithContext(auth.WithPrincipal(prefReq.Context(), admin))
	prefRec := httptest.NewRecorder()
	s.SavePreferences(prefRec, prefReq)
	if prefRec.Code != http.StatusNoContent || preferenceReloads != 1 {
		t.Fatalf("preferences status=%d reloads=%d body=%s", prefRec.Code, preferenceReloads, prefRec.Body.String())
	}
	prefGet := httptest.NewRequest(http.MethodGet, "/api/admin/settings/preferences", nil)
	prefGet = prefGet.WithContext(auth.WithPrincipal(prefGet.Context(), admin))
	prefGetRec := httptest.NewRecorder()
	s.GetPreferences(prefGetRec, prefGet)
	if prefGetRec.Code != http.StatusOK || !strings.Contains(prefGetRec.Body.String(), `"deu"`) ||
		!strings.Contains(prefGetRec.Body.String(), `"backup_interval_hours":12`) {
		t.Fatalf("preferences readback status=%d body=%s", prefGetRec.Code, prefGetRec.Body.String())
	}

	scanReq := httptest.NewRequest(http.MethodPost, "/api/admin/settings/scan",
		strings.NewReader(`{"scan_asn_mode":"split","scan_asn_prefix":"BOX-","scan_split_dpi":300}`))
	scanReq = scanReq.WithContext(auth.WithPrincipal(scanReq.Context(), admin))
	scanRec := httptest.NewRecorder()
	s.SaveScanSettings(scanRec, scanReq)
	if scanRec.Code != http.StatusNoContent || scanReloads != 1 {
		t.Fatalf("scan status=%d reloads=%d body=%s", scanRec.Code, scanReloads, scanRec.Body.String())
	}
	scanGet := httptest.NewRequest(http.MethodGet, "/api/admin/settings/scan", nil)
	scanGet = scanGet.WithContext(auth.WithPrincipal(scanGet.Context(), admin))
	scanGetRec := httptest.NewRecorder()
	s.GetScanSettings(scanGetRec, scanGet)
	if scanGetRec.Code != http.StatusOK ||
		!strings.Contains(scanGetRec.Body.String(), `"scan_asn_mode":"split"`) ||
		!strings.Contains(scanGetRec.Body.String(), `"scan_asn_prefix":"BOX-"`) ||
		!strings.Contains(scanGetRec.Body.String(), `"scan_split_dpi":300`) {
		t.Fatalf("scan readback status=%d body=%s", scanGetRec.Code, scanGetRec.Body.String())
	}

	inbox := t.TempDir()
	fsReq := httptest.NewRequest(http.MethodPost, "/api/admin/settings/ingest",
		strings.NewReader(`{"fs_watch_dir":"`+inbox+`","fs_watch_owner_email":"u1@t.local"}`))
	fsReq = fsReq.WithContext(auth.WithPrincipal(fsReq.Context(), admin))
	fsRec := httptest.NewRecorder()
	s.SaveIngestSettings(fsRec, fsReq)
	if fsRec.Code != http.StatusNoContent || fsReloads != 1 {
		t.Fatalf("fs-watch status=%d reloads=%d body=%s", fsRec.Code, fsReloads, fsRec.Body.String())
	}
	fsGet := httptest.NewRequest(http.MethodGet, "/api/admin/settings/ingest", nil)
	fsGet = fsGet.WithContext(auth.WithPrincipal(fsGet.Context(), admin))
	fsGetRec := httptest.NewRecorder()
	s.GetIngestSettings(fsGetRec, fsGet)
	if fsGetRec.Code != http.StatusOK || !strings.Contains(fsGetRec.Body.String(), inbox) ||
		!strings.Contains(fsGetRec.Body.String(), `"fs_watch_owner_email":"u1@t.local"`) {
		t.Fatalf("fs-watch readback status=%d body=%s", fsGetRec.Code, fsGetRec.Body.String())
	}

	s.ScanSettingsReloader = func(context.Context) error {
		return errors.New("marker prefix conflicts with legacy separator token")
	}
	badScanReq := httptest.NewRequest(http.MethodPost, "/api/admin/settings/scan",
		strings.NewReader(`{"scan_asn_mode":"assign","scan_asn_prefix":"SEP","scan_split_dpi":450}`))
	badScanReq = badScanReq.WithContext(auth.WithPrincipal(badScanReq.Context(), admin))
	badScanRec := httptest.NewRecorder()
	s.SaveScanSettings(badScanRec, badScanReq)
	if badScanRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("failed scan reload status=%d body=%s", badScanRec.Code, badScanRec.Body.String())
	}
	rolledBackScan := settings.ResolveScanConfig(context.Background(), s.DB, settings.ScanConfig{})
	if rolledBackScan.ASNMode != "split" || rolledBackScan.ASNPrefix != "BOX-" || rolledBackScan.SplitDPI != 300 {
		t.Fatalf("failed reload persisted invalid scan settings: %+v", rolledBackScan)
	}

	badDir := t.TempDir()
	s.FSWatchReloader = func(context.Context) error {
		return fmt.Errorf("fswatch: open root %s: %w", badDir, os.ErrPermission)
	}
	badReq := httptest.NewRequest(http.MethodPost, "/api/admin/settings/ingest",
		strings.NewReader(`{"fs_watch_dir":"`+badDir+`","fs_watch_owner_email":"u1@t.local"}`))
	badReq = badReq.WithContext(auth.WithPrincipal(badReq.Context(), admin))
	badRec := httptest.NewRecorder()
	s.SaveIngestSettings(badRec, badReq)
	if badRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("failed reload status=%d body=%s", badRec.Code, badRec.Body.String())
	}
	if body := badRec.Body.String(); !strings.Contains(body, "cannot be read by the Suchi process") ||
		!strings.Contains(body, badDir) {
		t.Fatalf("failed reload hid permission cause: %s", body)
	}
	rolledBack := settings.ResolveFSWatchConfig(context.Background(), s.DB, settings.FSWatchConfig{})
	if rolledBack.Dir != inbox || rolledBack.OwnerID != 1 {
		t.Fatalf("failed reload persisted invalid settings: %+v", rolledBack)
	}
}

func TestPreferencesInspectOnlyLocalOCRForAdminEditor(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	tool := filepath.Join(bin, "tesseract")
	if err := os.WriteFile(tool, []byte(`#!/bin/sh
echo "$1" >> "$0.calls"
echo "List of available languages (2):"
echo eng
echo chi_sim
`), 0o700); err != nil {
		t.Fatal(err)
	}
	engines := []string{"http"}
	s := &Server{RuntimePreferencesReader: func(context.Context) (RuntimePreferencesStatus, error) {
		return RuntimePreferencesStatus{
			OCREngines: engines, OCRLanguages: []string{"chi_sim", "fra", "eng"},
		}, nil
	}}
	get := func(role, query string, want int) RuntimePreferencesStatus {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/admin/settings/preferences"+query, nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), &pluginapi.Principal{Kind: "user", UserID: 1, Role: role}))
		rec := httptest.NewRecorder()
		s.GetPreferences(rec, req)
		if rec.Code != want {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var status RuntimePreferencesStatus
		if want == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
				t.Fatal(err)
			}
		}
		return status
	}

	const inspect = "?inspect_ocr=1"
	if got := get("admin", inspect, http.StatusOK); got.Tesseract != nil || !slices.Equal(got.OCREngines, engines) {
		t.Fatalf("HTTP-only settings = %+v", got)
	}
	engines = []string{"http", "tesseract"}
	get("member", inspect, http.StatusForbidden)
	get("admin", "", http.StatusOK)
	got := get("admin", inspect, http.StatusOK)
	if got.Tesseract == nil || !slices.Equal(got.Tesseract.Installed, []string{"chi_sim", "eng"}) ||
		!slices.Equal(got.Tesseract.Missing, []string{"fra"}) || !slices.Equal(got.OCRLanguages, []string{"chi_sim", "fra", "eng"}) {
		t.Fatalf("mixed engine settings = %+v, packs = %+v", got, got.Tesseract)
	}
	if calls, err := os.ReadFile(tool + ".calls"); err != nil || string(calls) != "--list-langs\n" {
		t.Fatalf("unexpected probes %q, err=%v", calls, err)
	}

	t.Setenv("PATH", t.TempDir())
	if got := get("admin", inspect, http.StatusOK); got.Tesseract != nil || len(got.OCRLanguages) != 3 {
		t.Fatalf("unavailable Tesseract should leave preferences readable: %+v", got)
	}
}

func TestPreferencesPreservePinnedAndOmittedFields(t *testing.T) {
	d := openTestDB(t)
	s := &Server{DB: d}
	ctx := auth.WithPrincipal(t.Context(), &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"})
	save := func(body string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/preferences", strings.NewReader(body))
		rec := httptest.NewRecorder()
		s.SavePreferences(rec, req.WithContext(ctx))
		if rec.Code != want {
			t.Fatalf("saving %s: status=%d body=%s", body, rec.Code, rec.Body.String())
		}
	}
	check := func(hours int, codes ...string) {
		t.Helper()
		var storedHours int
		var storedCodes []string
		if err := settings.Get(ctx, d, settings.KeyBackupIntervalHours, &storedHours); err != nil {
			t.Fatal(err)
		}
		if err := settings.Get(ctx, d, settings.KeyOCRLanguages, &storedCodes); err != nil {
			t.Fatal(err)
		}
		if storedHours != hours || !slices.Equal(storedCodes, codes) {
			t.Fatalf("stored %d hours, languages %v", storedHours, storedCodes)
		}
	}
	save(`{"backup_interval_hours":6,"ocr_languages":["fra"]}`, http.StatusNoContent)
	for _, code := range []string{"", "eng+fra", "-l", "x,y", "../eng", "script/../eng", "a b", strings.Repeat("x", 65)} {
		save(fmt.Sprintf(`{"backup_interval_hours":0,"ocr_languages":[%q]}`, code), http.StatusBadRequest)
	}
	save(`{"ocr_languages":[]}`, http.StatusBadRequest)
	check(6, "fra")
	save(`{"ocr_languages":[" chi_sim ","en_US","chi_tra","chi_sim","script/Latin","remote-v2"]}`, http.StatusNoContent)
	check(6, "chi_sim", "en_US", "chi_tra", "script/Latin", "remote-v2")

	t.Setenv("OCR_LANGUAGES", "")
	req := httptest.NewRequest(http.MethodGet, "/api/admin/settings/preferences", nil)
	rec := httptest.NewRecorder()
	s.GetPreferences(rec, req.WithContext(ctx))
	var status RuntimePreferencesStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Managed.OCRLanguages || status.Managed.BackupInterval || !slices.Equal(status.OCRLanguages, []string{"eng"}) {
		t.Fatalf("pinned settings = %+v", status)
	}
	save(`{"backup_interval_hours":8,"ocr_languages":["deu"]}`, http.StatusConflict)
	check(6, "chi_sim", "en_US", "chi_tra", "script/Latin", "remote-v2")
	save(`{"backup_interval_hours":8,"ocr_languages":["eng"]}`, http.StatusNoContent)
	check(8, "chi_sim", "en_US", "chi_tra", "script/Latin", "remote-v2")
	save(`{"backup_interval_hours":0}`, http.StatusNoContent)
	t.Setenv("BACKUP_INTERVAL", "24h")
	save(`{"backup_interval_hours":12}`, http.StatusConflict)
	check(0, "chi_sim", "en_US", "chi_tra", "script/Latin", "remote-v2")
}

func TestSaveIngestSettingsNamesUnusableDirectory(t *testing.T) {
	d := openTestDB(t)
	seedUser(t, d, 1)
	reloads := 0
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		FSWatchReloader: func(context.Context) error { reloads++; return nil }}
	admin := &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"}
	root := t.TempDir()
	file := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, dir, code string }{
		{"quoted", `"` + root + `"`, "bad_dir"},
		{"escaped", root + `/Visa\ Docs`, "bad_dir"},
		{"missing", filepath.Join(root, "Visa Docs"), "dir_not_found"},
		{"file", file, "bad_dir"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]string{"fs_watch_dir": tt.dir, "fs_watch_owner_email": "u1@t.local"})
			req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/ingest", bytes.NewReader(body))
			req = req.WithContext(auth.WithPrincipal(req.Context(), admin))
			rec := httptest.NewRecorder()
			s.SaveIngestSettings(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tt.code) {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
	if reloads != 0 {
		t.Fatalf("rejected directories reached the watcher %d times", reloads)
	}
	if got := settings.ResolveFSWatchConfig(context.Background(), d, settings.FSWatchConfig{}); got.Dir != "" {
		t.Fatalf("rejected directory persisted: %+v", got)
	}

	spaced := filepath.Join(root, "Visa Docs")
	if err := os.Mkdir(spaced, 0o700); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"fs_watch_dir": " " + spaced + "/ ", "fs_watch_owner_email": "u1@t.local"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/ingest", bytes.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), admin))
	rec := httptest.NewRecorder()
	s.SaveIngestSettings(rec, req)
	if rec.Code != http.StatusNoContent || reloads != 1 {
		t.Fatalf("spaced directory status=%d reloads=%d body=%s", rec.Code, reloads, rec.Body.String())
	}
}

func TestSaveScanSettingsRejectsInvalidValues(t *testing.T) {
	d := openTestDB(t)
	seedUser(t, d, 1)
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	admin := &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"}
	tests := []struct {
		name string
		body string
		code string
	}{
		{"mode", `{"scan_asn_mode":"sometimes","scan_asn_prefix":"ASN","scan_split_dpi":150}`, "bad_scan_asn_mode"},
		{"prefix", `{"scan_asn_mode":"split","scan_asn_prefix":"1 ASN","scan_split_dpi":150}`, "bad_scan_asn_prefix"},
		{"dpi", `{"scan_asn_mode":"split","scan_asn_prefix":"ASN","scan_split_dpi":601}`, "bad_scan_split_dpi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/admin/settings/scan", strings.NewReader(tt.body))
			req = req.WithContext(auth.WithPrincipal(req.Context(), admin))
			rec := httptest.NewRecorder()
			s.SaveScanSettings(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tt.code) {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestScanSettingsExposeAndPreservePinnedKeys(t *testing.T) {
	d := openTestDB(t)
	seedUser(t, d, 1)
	ctx := context.Background()
	if err := settings.Set(ctx, d, settings.KeyScanASNMode, "off"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCAN_ASN_MODE", "split")
	s := &Server{Actions: testActions(t), DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	admin := &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"}

	get := httptest.NewRequest(http.MethodGet, "/api/admin/settings/scan", nil)
	get = get.WithContext(auth.WithPrincipal(get.Context(), admin))
	getRec := httptest.NewRecorder()
	s.GetScanSettings(getRec, get)
	var status ScanSettingsStatus
	if err := json.NewDecoder(getRec.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if getRec.Code != http.StatusOK || status.ASNMode != "split" ||
		status.Managed == nil || !status.Managed.Mode || status.Managed.Prefix || status.Managed.DPI {
		t.Fatalf("managed scan status=%d body=%+v", getRec.Code, status)
	}

	blocked := httptest.NewRequest(http.MethodPost, "/api/admin/settings/scan",
		strings.NewReader(`{"scan_asn_mode":"assign","scan_asn_prefix":"ASN","scan_split_dpi":150}`))
	blocked = blocked.WithContext(auth.WithPrincipal(blocked.Context(), admin))
	blockedRec := httptest.NewRecorder()
	s.SaveScanSettings(blockedRec, blocked)
	if blockedRec.Code != http.StatusConflict ||
		!strings.Contains(blockedRec.Body.String(), "scan_setting_managed") {
		t.Fatalf("pinned mode change status=%d body=%s", blockedRec.Code, blockedRec.Body.String())
	}

	allowed := httptest.NewRequest(http.MethodPost, "/api/admin/settings/scan",
		strings.NewReader(`{"scan_asn_mode":"split","scan_asn_prefix":"BOX-","scan_split_dpi":300}`))
	allowed = allowed.WithContext(auth.WithPrincipal(allowed.Context(), admin))
	allowedRec := httptest.NewRecorder()
	s.SaveScanSettings(allowedRec, allowed)
	if allowedRec.Code != http.StatusNoContent {
		t.Fatalf("unpinned save status=%d body=%s", allowedRec.Code, allowedRec.Body.String())
	}

	var storedMode, storedPrefix string
	var storedDPI int
	if err := settings.Get(ctx, d, settings.KeyScanASNMode, &storedMode); err != nil {
		t.Fatal(err)
	}
	if err := settings.Get(ctx, d, settings.KeyScanASNPrefix, &storedPrefix); err != nil {
		t.Fatal(err)
	}
	if err := settings.Get(ctx, d, settings.KeyScanSplitDPI, &storedDPI); err != nil {
		t.Fatal(err)
	}
	if storedMode != "off" || storedPrefix != "BOX-" || storedDPI != 300 {
		t.Fatalf("stored scan settings = mode %q prefix %q DPI %d", storedMode, storedPrefix, storedDPI)
	}
}

func TestLangCode(t *testing.T) {
	good := []string{"eng", "hin", "en_US", "pt_BR", "de"}
	bad := []string{"", "e", "english", "en-US", "En", "eng123", "eng_us"}
	for _, l := range good {
		if !langCode.MatchString(l) {
			t.Errorf("expected valid: %q", l)
		}
	}
	for _, l := range bad {
		if langCode.MatchString(l) {
			t.Errorf("expected invalid: %q", l)
		}
	}
}

func TestValidWatchDir(t *testing.T) {
	good := []string{
		"/data/staging", "/", "/Users/a/My Docs",
		"/Users/a/Library/CloudStorage/ProtonDrive-a@example.com-folder",
		"/Users/a/Library/Mobile Documents/com~apple~CloudDocs",
		"/Users/a/Ritesh's Docs (2024)", "/Users/a/Résumés",
	}
	bad := []string{
		"", "relative/path", `"/Users/a/My Docs"`, `/Users/a/Visa\ Docs/`, "/new\nline", "/nul\x00byte",
		"/bad\xffutf8", "/" + strings.Repeat("a", 4096),
	}
	for _, p := range good {
		if !validWatchDir(p) {
			t.Errorf("expected valid: %q", p)
		}
	}
	for _, p := range bad {
		if validWatchDir(p) {
			t.Errorf("expected invalid: %q", p)
		}
	}
}

func TestIsUniqueViolation(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{"UNIQUE constraint failed: users.email", true},
		{"constraint failed: (2067)", true},
		{"NOT NULL constraint failed: docs.title", false},
		{"connection refused", false},
		{"", false},
	}
	for _, tc := range cases {
		got := isUniqueViolation(&stringErr{s: tc.msg})
		if got != tc.want {
			t.Errorf("isUniqueViolation(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
	if isUniqueViolation(nil) {
		t.Error("isUniqueViolation(nil) should be false")
	}
}

type stringErr struct{ s string }

func (e *stringErr) Error() string { return e.s }

type testSubscriptionProvider struct {
	start  func(context.Context, int64) (settings.SubscriptionLogin, error)
	models func(context.Context) ([]settings.SubscriptionModel, error)
}

func (p testSubscriptionProvider) Start(ctx context.Context, owner int64) (settings.SubscriptionLogin, error) {
	return p.start(ctx, owner)
}
func (p testSubscriptionProvider) Poll(context.Context, int64) (settings.SubscriptionPoll, error) {
	return settings.SubscriptionPoll{Pending: true}, nil
}
func (p testSubscriptionProvider) Cancel(context.Context, int64) error { return nil }
func (p testSubscriptionProvider) Disconnect(context.Context) error    { return nil }
func (p testSubscriptionProvider) Connected(context.Context) bool      { return true }
func (p testSubscriptionProvider) Models(ctx context.Context) ([]settings.SubscriptionModel, error) {
	return p.models(ctx)
}

func testSubscriptionLookup(p settings.SubscriptionProvider) func(string) (settings.SubscriptionProvider, bool) {
	return func(id string) (settings.SubscriptionProvider, bool) { return p, id == "openai_chatgpt" }
}

func TestSubscriptionOperationsRequireAdministrator(t *testing.T) {
	calls := 0
	provider := testSubscriptionProvider{
		start: func(_ context.Context, owner int64) (settings.SubscriptionLogin, error) {
			calls++
			if owner != 7 {
				t.Fatalf("wrong actor %d", owner)
			}
			return settings.SubscriptionLogin{UserCode: "ABCD"}, nil
		},
		models: func(context.Context) ([]settings.SubscriptionModel, error) {
			calls++
			return []settings.SubscriptionModel{{ID: "test", Name: "Test"}}, nil
		},
	}
	s := &Server{SubscriptionProvider: testSubscriptionLookup(provider)}
	for _, operation := range []struct{ method, action string }{{"POST", "start"}, {"GET", "models"}} {
		for _, tc := range []struct {
			role   string
			status int
		}{{"", 401}, {"member", 403}, {"admin", 200}} {
			r := httptest.NewRequest(operation.method, "/api/admin/settings/llm/subscriptions/openai_chatgpt/"+operation.action, nil)
			r.SetPathValue("provider", "openai_chatgpt")
			r.SetPathValue("action", operation.action)
			if tc.role != "" {
				r = r.WithContext(auth.WithPrincipal(r.Context(), &pluginapi.Principal{Kind: "user", UserID: 7, Role: tc.role}))
			}
			w := httptest.NewRecorder()
			if operation.action == "models" {
				s.SubscriptionModels(w, r)
			} else {
				s.SubscriptionLoginAction(w, r)
			}
			if w.Code != tc.status {
				t.Fatalf("%s/%s: %d %s", operation.action, tc.role, w.Code, w.Body.String())
			}
		}
	}
	if calls != 2 {
		t.Fatalf("calls=%d", calls)
	}
	for _, action := range []string{"start", "poll", "cancel", "disconnect", "models"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("provider", "unknown")
		r.SetPathValue("action", action)
		r = r.WithContext(auth.WithPrincipal(r.Context(), adminPrincipal(7)))
		w := httptest.NewRecorder()
		s.SubscriptionLoginAction(w, r)
		if w.Code != 404 {
			t.Fatalf("unknown provider %s: %d", action, w.Code)
		}
	}
	if calls != 2 {
		t.Fatal("unknown provider reached adapter")
	}
}

func TestSubscriptionModelSelectionPersistsWithoutActivatingModel(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if err := settings.SetMany(ctx, d, map[string]any{
		settings.KeyLLMSubscriptionProvider: "openai_chatgpt",
		settings.KeyLLMModel:                "active-model", settings.KeyLLMDisabled: true, settings.KeyLLMEgressAck: false,
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: d, SubscriptionProvider: testSubscriptionLookup(testSubscriptionProvider{}), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), LLMReloader: func(context.Context) error { t.Fatal("selection reloaded the provider"); return nil }}
	patch := func(body string, actor *pluginapi.Principal) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPatch, "/api/admin/settings/llm", strings.NewReader(body))
		if actor != nil {
			r = r.WithContext(auth.WithPrincipal(ctx, actor))
		}
		w := httptest.NewRecorder()
		s.PatchLLMSettings(w, r)
		return w
	}
	for _, body := range []string{`{"subscription_provider":"openai_chatgpt","subscription_model":null}`, `{"subscription_provider":"openai_chatgpt","subscription_model":""}`, `{"subscription_provider":"openai_chatgpt","subscription_model":"bad model"}`, `{"subscription_provider":"openai_chatgpt","subscription_model":"chosen-model","auto_apply":true}`} {
		if w := patch(body, adminPrincipal(1)); w.Code != 400 {
			t.Fatalf("accepted invalid patch %s: %d", body, w.Code)
		}
	}
	if w := patch(`{"subscription_provider":"openai_chatgpt","subscription_model":"chosen-model"}`, &pluginapi.Principal{Kind: "user", Role: "member"}); w.Code != 403 {
		t.Fatalf("member saved selection: %d", w.Code)
	}
	if w := patch(`{"subscription_provider":"openai_chatgpt","subscription_model":"chosen-model"}`, adminPrincipal(1)); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	fresh := &Server{DB: d}
	status, err := fresh.loadLLMSettingsStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.SubscriptionStatus.Model != "chosen-model" || status.Model != "active-model" || status.Enabled || status.EgressAck {
		t.Fatalf("selection changed activation/config: %+v", status)
	}
}

func TestSubscriptionSettingsValidateProviderAndConsent(t *testing.T) {
	d := openTestDB(t)
	calls := 0
	s := &Server{DB: d, SubscriptionProvider: testSubscriptionLookup(testSubscriptionProvider{}), LLMTester: func(_ context.Context, cfg LLMTestConfig) (LLMTestResult, error) {
		calls++
		if cfg.SubscriptionProvider != "openai_chatgpt" || cfg.EndpointURL != "" || !cfg.EgressAck {
			t.Fatalf("wrong candidate: %+v", cfg)
		}
		return LLMTestResult{Title: "synthetic"}, nil
	}}
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"subscription_provider":"unknown","model":"test","egress_ack":true}`, 400},
		{`{"subscription_provider":"openai_chatgpt","model":"test"}`, 400},
		{`{"subscription_provider":"openai_chatgpt","endpoint_url":"http://localhost/v1","model":"test","egress_ack":true}`, 400},
		{`{"subscription_provider":"openai_chatgpt","api_key":"secret","model":"test","egress_ack":true}`, 400},
		{`{"subscription_provider":"openai_chatgpt","model":"test","egress_ack":true}`, 200},
	} {
		r := httptest.NewRequest("POST", "/api/admin/settings/llm/test", strings.NewReader(tc.body))
		r = r.WithContext(auth.WithPrincipal(r.Context(), adminPrincipal(7)))
		w := httptest.NewRecorder()
		s.TestLLMSettings(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.body, w.Code, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatalf("invalid input reached provider: %d", calls)
	}
	var provider string
	if err := settings.Get(context.Background(), d, settings.KeyLLMSubscriptionProvider, &provider); !errors.Is(err, settings.ErrNotFound) {
		t.Fatalf("test persisted activation: %q %v", provider, err)
	}
}

func TestPatchArchiveMatchingDoesNotTouchSubscription(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	cfg := settings.LLMConfig{SubscriptionProvider: "openai_chatgpt", Model: "saved-model", EgressAck: true, ConfidenceThreshold: .8}
	if err := settings.SaveLLMConfig(ctx, d, cfg, nil, settings.LLMUpdates{}); err != nil {
		t.Fatal(err)
	}
	s := &Server{DB: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		SubscriptionProvider: func(string) (settings.SubscriptionProvider, bool) {
			t.Fatal("matching save accessed account state")
			return nil, false
		},
		LLMReloader: func(context.Context) error { t.Fatal("matching save reloaded inference"); return nil },
	}
	patch := func(body string, principal *pluginapi.Principal) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPatch, "/api/admin/settings/llm", strings.NewReader(body))
		if principal != nil {
			r = r.WithContext(auth.WithPrincipal(ctx, principal))
		}
		w := httptest.NewRecorder()
		s.PatchLLMSettings(w, r)
		return w
	}
	body := `{"archive_enabled":false,"archive_review_threshold":0.6,"archive_auto_threshold":0.85}`
	if w := patch(body, nil); w.Code != 401 {
		t.Fatalf("anonymous: %d", w.Code)
	}
	if w := patch(body, &pluginapi.Principal{Kind: "user", Role: "member"}); w.Code != 403 {
		t.Fatalf("member: %d", w.Code)
	}
	for _, invalid := range []string{
		`{"archive_enabled":null}`, `{"archive_enabled":"false"}`, `{"archive_review_threshold":0.95}`,
		`{"archive_auto_threshold":0.5}`, `{"archive_review_threshold":0.9,"archive_auto_threshold":0.9}`,
		`{"archive_enabled":false,"auto_apply":false}`, `{"archive_enabled":false,"subscription_provider":"openai_chatgpt"}`,
		`{"archive_enabled":false,"subscription_model":"new-model","subscription_provider":"openai_chatgpt"}`,
		`{"archive_enabled":false,"endpoint_url":"http://localhost/v1"}`,
	} {
		if w := patch(invalid, adminPrincipal(1)); w.Code != 400 {
			t.Fatalf("accepted %s: %d %s", invalid, w.Code, w.Body.String())
		}
	}
	if w := patch(body, adminPrincipal(1)); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	archive := settings.ResolveArchiveClassifierConfig(ctx, d)
	if archive.Enabled || archive.ReviewThreshold != .6 || archive.AutoThreshold != .85 {
		t.Fatalf("matching config: %+v", archive)
	}
	if w := patch(`{"archive_enabled":true}`, adminPrincipal(1)); w.Code != 200 {
		t.Fatalf("partial save: %d %s", w.Code, w.Body.String())
	}
	archive = settings.ResolveArchiveClassifierConfig(ctx, d)
	if !archive.Enabled || archive.ReviewThreshold != .6 || archive.AutoThreshold != .85 {
		t.Fatalf("partial save lost thresholds: %+v", archive)
	}
	fresh, err := settings.ResolveLLMConfig(ctx, d, settings.LLMConfig{}, nil)
	if err != nil || fresh != cfg {
		t.Fatalf("matching save changed model: %+v %v", fresh, err)
	}
}

type disconnectedSubscriptionProvider struct{ testSubscriptionProvider }

func (disconnectedSubscriptionProvider) Connected(context.Context) bool { return false }

func TestDisconnectedSubscriptionStillRejectsActivationAndTest(t *testing.T) {
	s := &Server{DB: openTestDB(t), SubscriptionProvider: testSubscriptionLookup(disconnectedSubscriptionProvider{})}
	for _, handler := range []http.HandlerFunc{s.SaveLLMSettings, s.TestLLMSettings} {
		r := httptest.NewRequest(http.MethodPost, "/api/admin/settings/llm", strings.NewReader(`{"enabled":true,"subscription_provider":"openai_chatgpt","model":"saved-model","egress_ack":true}`))
		r = r.WithContext(auth.WithPrincipal(r.Context(), adminPrincipal(1)))
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "subscription_not_connected") {
			t.Fatalf("disconnected account accepted: %d %s", w.Code, w.Body.String())
		}
	}
}
