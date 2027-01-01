// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// Bulk-edit surface. Load-bearing invariants:
//   - anonymous → 401; missing scope → 403 (RequireScope path)
//   - unknown method → 400 (bad_method)
//   - empty documents[] → 400
//   - happy path (set_correspondent, add_tag, trash) mutates the row
//   - one audit event per call (not N)
//   - authorized set is empty → 200 with all rows forbidden and
//     zero db writes (no false-positive audit trail)

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/automations"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/documentstate"
	"github.com/johnnybravo-xyz/suchi/core/jobs"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/visionocr"
	"github.com/johnnybravo-xyz/suchi/core/render/view"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	"github.com/johnnybravo-xyz/suchi/core/trash"
)

func newBulkServer(t *testing.T) *Server {
	t.Helper()
	d := openTestDB(t)
	return &Server{Actions: testActions(t),
		DB:    d,
		Log:   slog.New(slog.NewTextHandler(os.Stderr, nil)),
		Authz: authz.ACLAuthorizer{DB: d},
	}
}

func doBulkEdit(t *testing.T, s *Server, body any, p *pluginapi.Principal) (int, BulkEditResponse) {
	t.Helper()
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	ctx := context.Background()
	if p != nil {
		ctx = auth.WithPrincipal(ctx, p)
	}
	r := httptest.NewRequest("POST", "/api/documents/bulk_edit", bytes.NewReader(raw)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	s.BulkEdit(rec, r)
	var out BulkEditResponse
	if rec.Code == 200 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

const bulkUpdateTestAction = "test_bulk_update_effect"

type bulkUpdateRuleAction struct {
	kind   string
	params string
}

func installBulkUpdateTestAction(t *testing.T, s *Server,
	execute func(context.Context, *sql.Tx, automations.ActionTarget, map[string]any) error,
) {
	t.Helper()
	definitions := automations.BuiltinActions()
	definitions = append(definitions, automations.ActionDefinition{
		Kind: bulkUpdateTestAction,
		Validate: func(context.Context, *sql.Tx, int64, map[string]any) error {
			return nil
		},
		Execute: execute,
	})
	registry, err := automations.NewRegistry(definitions)
	if err != nil {
		t.Fatal(err)
	}
	s.Actions = registry
}

func seedBulkDocumentUpdatedRule(t *testing.T, s *Server, actions ...bulkUpdateRuleAction) {
	t.Helper()
	if _, err := s.DB.ExecWrite(t.Context(), `
		INSERT INTO automations(id,system_id,name,order_index,enabled,created_at,updated_at)
		VALUES(990,1,'Bulk update test',0,1,0,0);
		INSERT INTO automation_triggers(automation_id,type,created_at)
		VALUES(990,'document_updated',0)
	`); err != nil {
		t.Fatal(err)
	}
	for order, action := range actions {
		if _, err := s.DB.ExecWrite(t.Context(), `
			INSERT INTO automation_actions(automation_id,order_index,kind,params_json,created_at)
			VALUES(990,?,?,?,0)
		`, order, action.kind, action.params); err != nil {
			t.Fatal(err)
		}
	}
}

func createBulkUpdateEffectTable(t *testing.T, s *Server) {
	t.Helper()
	if _, err := s.DB.ExecWrite(t.Context(), `
		CREATE TABLE test_bulk_update_effects(
			document_id INTEGER PRIMARY KEY,
			runs INTEGER NOT NULL
		)
	`); err != nil {
		t.Fatal(err)
	}
}

func recordBulkUpdateEffect(ctx context.Context, tx *sql.Tx, target automations.ActionTarget, _ map[string]any) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO test_bulk_update_effects(document_id,runs) VALUES(?,1)
		ON CONFLICT(document_id) DO UPDATE SET runs=runs+1
	`, target.DocID)
	return err
}

func TestBulkMetadataMethodsRunDocumentUpdatedAutomationsOncePerAuthorizedDocument(t *testing.T) {
	s := newBulkServer(t)
	createBulkUpdateEffectTable(t, s)
	installBulkUpdateTestAction(t, s, recordBulkUpdateEffect)
	seedBulkDocumentUpdatedRule(t, s,
		bulkUpdateRuleAction{kind: "assign_title", params: `{"template":"Updated by bulk rule"}`},
		bulkUpdateRuleAction{kind: bulkUpdateTestAction, params: `{}`},
	)
	inbox := seedStatsJDInbox(t, s.DB)
	updated := seedStatsDoc(t, s.DB, 1, "bulk-update-allowed", "Allowed", inbox, false, 0)
	denied := seedStatsDoc(t, s.DB, 1, "bulk-update-denied", "Denied", inbox, false, 0)
	seedUser(t, s.DB, 2)
	if _, err := s.DB.ExecWrite(t.Context(), `
		INSERT INTO object_acls(
			object_kind,object_id,principal_kind,principal_id,perm_bits,created_at,created_by
		) VALUES('document',?,'user',2,?,0,1);
		INSERT INTO jd_categories(system_id,id,area_start,code,name,system)
		SELECT 1,902,area_start,CASE WHEN code=area_start THEN area_start+1 ELSE area_start END,'Filed',0
		FROM jd_categories WHERE system_id=1 ORDER BY id LIMIT 1;
		INSERT INTO correspondents(system_id,id,name,slug,created_at,updated_at)
		VALUES(1,903,'Acme','acme',0,0);
		INSERT INTO tags(system_id,id,name,slug,created_at,updated_at)
		VALUES(1,904,'Paid','paid',0,0);
		INSERT INTO storage_paths(system_id,id,name,slug,path,created_at,updated_at)
		VALUES(1,905,'By title','by-title','{{ title }}',0,0)
	`, updated, int(authz.PermView|authz.PermChange)); err != nil {
		t.Fatal(err)
	}

	code, result := doBulkEdit(t, s, map[string]any{
		"documents": []int64{updated, updated, denied},
		"method":    "set_sensitivity",
		"parameters": map[string]any{
			"sensitivity": "restricted",
		},
	}, memberPrincipal(2))
	if code != http.StatusOK || result.Applied != 2 || result.Results[2].Code != "forbidden" {
		t.Fatalf("sensitivity status=%d result=%+v", code, result)
	}
	for _, edit := range []struct {
		method string
		params map[string]any
	}{
		{method: "set_correspondent", params: map[string]any{"correspondent_id": 903}},
		{method: "set_rendered_layout", params: map[string]any{"rendered_layout_id": 905}},
		{method: "set_jd_category", params: map[string]any{"jd_category_id": 902}},
		{method: "add_tag", params: map[string]any{"tag_id": 904}},
		{method: "remove_tag", params: map[string]any{"tag_id": 904}},
	} {
		code, result = doBulkEdit(t, s, map[string]any{
			"documents": []int64{updated}, "method": edit.method, "parameters": edit.params,
		}, memberPrincipal(2))
		if code != http.StatusOK || result.Applied != 1 {
			t.Fatalf("%s status=%d result=%+v", edit.method, code, result)
		}
	}

	var title, sensitivity string
	if err := s.DB.Read.QueryRow(`
		SELECT title,sensitivity FROM documents WHERE id=?
	`, updated).Scan(&title, &sensitivity); err != nil {
		t.Fatal(err)
	}
	var runs int
	if err := s.DB.Read.QueryRow(`
		SELECT runs FROM test_bulk_update_effects WHERE document_id=?
	`, updated).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if title != "Updated by bulk rule" || sensitivity != "restricted" || runs != 6 {
		t.Fatalf("updated title/sensitivity/runs=%q/%q/%d", title, sensitivity, runs)
	}
	var deniedTitle string
	var deniedSensitivity sql.NullString
	var deniedRuns int
	if err := s.DB.Read.QueryRow(`
		SELECT title,sensitivity,
		       (SELECT count(*) FROM test_bulk_update_effects WHERE document_id=documents.id)
		FROM documents WHERE id=?
	`, denied).Scan(&deniedTitle, &deniedSensitivity, &deniedRuns); err != nil {
		t.Fatal(err)
	}
	if deniedTitle != "Denied" || deniedSensitivity.Valid || deniedRuns != 0 {
		t.Fatalf("denied title/sensitivity/runs=%q/%v/%d", deniedTitle, deniedSensitivity, deniedRuns)
	}
}

func TestBulkDocumentUpdatedAutomationFailureContinuesWithLaterDocuments(t *testing.T) {
	s := newBulkServer(t)
	createBulkUpdateEffectTable(t, s)
	inbox := seedStatsJDInbox(t, s.DB)
	first := seedStatsDoc(t, s.DB, 1, "bulk-update-first", "First", inbox, false, 0)
	second := seedStatsDoc(t, s.DB, 1, "bulk-update-second", "Second", inbox, false, 0)
	installBulkUpdateTestAction(t, s, func(ctx context.Context, tx *sql.Tx, target automations.ActionTarget, params map[string]any) error {
		if target.DocID == first {
			return errors.New("first document rule failed")
		}
		return recordBulkUpdateEffect(ctx, tx, target, params)
	})
	seedBulkDocumentUpdatedRule(t, s, bulkUpdateRuleAction{kind: bulkUpdateTestAction, params: `{}`})

	code, result := doBulkEdit(t, s, map[string]any{
		"documents": []int64{first, second},
		"method":    "set_sensitivity",
		"parameters": map[string]any{
			"sensitivity": "internal",
		},
	}, adminPrincipal(1))
	if code != http.StatusOK || result.Applied != 2 {
		t.Fatalf("status=%d result=%+v", code, result)
	}
	var changed, runs int
	if err := s.DB.Read.QueryRow(`
		SELECT count(*), (SELECT count(*) FROM test_bulk_update_effects WHERE document_id=?)
		FROM documents WHERE id IN (?,?) AND sensitivity='internal'
	`, second, first, second).Scan(&changed, &runs); err != nil {
		t.Fatal(err)
	}
	if changed != 2 || runs != 1 {
		t.Fatalf("committed documents/later rule runs=%d/%d, want 2/1", changed, runs)
	}
}

func TestBulkDocumentUpdatedAutomationsSurviveRequestCancellation(t *testing.T) {
	s := newBulkServer(t)
	createBulkUpdateEffectTable(t, s)
	inbox := seedStatsJDInbox(t, s.DB)
	first := seedStatsDoc(t, s.DB, 1, "bulk-cancel-first", "First", inbox, false, 0)
	second := seedStatsDoc(t, s.DB, 1, "bulk-cancel-second", "Second", inbox, false, 0)
	ctx, cancel := context.WithCancel(auth.WithPrincipal(context.Background(), adminPrincipal(1)))
	defer cancel()
	// The client disconnects while the first document's rules run.
	installBulkUpdateTestAction(t, s, func(actionCtx context.Context, tx *sql.Tx, target automations.ActionTarget, params map[string]any) error {
		if target.DocID == first {
			cancel()
		}
		return recordBulkUpdateEffect(actionCtx, tx, target, params)
	})
	seedBulkDocumentUpdatedRule(t, s, bulkUpdateRuleAction{kind: bulkUpdateTestAction, params: `{}`})

	raw, _ := json.Marshal(map[string]any{
		"documents": []int64{first, second}, "method": "set_sensitivity",
		"parameters": map[string]any{"sensitivity": "internal"},
	})
	r := httptest.NewRequest("POST", "/api/documents/bulk_edit", bytes.NewReader(raw)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.BulkEdit(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var runs int
	if err := s.DB.Read.QueryRow(`SELECT count(*) FROM test_bulk_update_effects WHERE runs=1`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 2 {
		t.Fatalf("documents whose rules ran=%d, want 2 after cancellation", runs)
	}
}

func TestBulkDocumentUpdatedTitleRuleQueuesRenderedMove(t *testing.T) {
	s := newBulkServer(t)
	seedBulkDocumentUpdatedRule(t, s,
		bulkUpdateRuleAction{kind: "assign_title", params: `{"template":"Renamed by rule"}`},
	)
	docID := seedStatsDoc(t, s.DB, 1, "bulk-rule-render", "Receipt", seedStatsJDInbox(t, s.DB), false, 0)
	if _, err := s.DB.ExecWrite(t.Context(), `
		INSERT INTO storage_paths(system_id,id,name,slug,path,created_at,updated_at)
		VALUES(1,905,'By title','by-title','{{ title }}',0,0);
		UPDATE documents SET storage_path_id=905 WHERE id=?
	`, docID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		code, result := doBulkEdit(t, s, map[string]any{
			"documents": []int64{docID}, "method": "set_sensitivity",
			"parameters": map[string]any{"sensitivity": "internal"},
		}, adminPrincipal(1))
		if code != http.StatusOK || result.Applied != 1 {
			t.Fatalf("status=%d result=%+v", code, result)
		}
	}
	var title string
	var renderJobs int
	if err := s.DB.Read.QueryRow(`
		SELECT title, (SELECT count(*) FROM jobs WHERE kind='render' AND doc_id=documents.id)
		FROM documents WHERE id=?`, docID).Scan(&title, &renderJobs); err != nil {
		t.Fatal(err)
	}
	if title != "Renamed by rule" || renderJobs != 1 {
		t.Fatalf("title=%q render jobs=%d, want rule title and one move", title, renderJobs)
	}
}

func TestBulkFailedAndLifecycleEditsDoNotRunDocumentUpdatedAutomations(t *testing.T) {
	s := newBulkServer(t)
	createBulkUpdateEffectTable(t, s)
	installBulkUpdateTestAction(t, s, recordBulkUpdateEffect)
	seedBulkDocumentUpdatedRule(t, s,
		bulkUpdateRuleAction{kind: "assign_title", params: `{"template":"Should not run"}`},
		bulkUpdateRuleAction{kind: bulkUpdateTestAction, params: `{}`},
	)
	inbox := seedStatsJDInbox(t, s.DB)
	failed := seedStatsDoc(t, s.DB, 1, "bulk-update-failed", "Failed", inbox, false, 0)
	if _, err := s.DB.ExecWrite(t.Context(), `
		CREATE TRIGGER reject_bulk_sensitivity
		BEFORE UPDATE OF sensitivity ON documents
		WHEN NEW.id = `+strconv.FormatInt(failed, 10)+`
		BEGIN SELECT RAISE(ABORT, 'reject bulk sensitivity'); END
	`); err != nil {
		t.Fatal(err)
	}
	code, _ := doBulkEdit(t, s, map[string]any{
		"documents": []int64{failed},
		"method":    "set_sensitivity",
		"parameters": map[string]any{
			"sensitivity": "restricted",
		},
	}, adminPrincipal(1))
	if code != http.StatusInternalServerError {
		t.Fatalf("failed transaction status=%d", code)
	}

	lifecycle := []struct {
		method  string
		trashed bool
	}{
		{method: "trash"},
		{method: "delete"},
		{method: "restore", trashed: true},
		{method: "rescan_enqueue"},
	}
	lifecycleIDs := make([]int64, 0, len(lifecycle))
	for i, edit := range lifecycle {
		id := seedStatsDoc(t, s.DB, 1, "bulk-lifecycle-"+strconv.Itoa(i), "Lifecycle "+strconv.Itoa(i), inbox, false, 0)
		lifecycleIDs = append(lifecycleIDs, id)
		if edit.trashed {
			if _, err := s.DB.ExecWrite(t.Context(), `UPDATE documents SET trashed_at=? WHERE id=?`, time.Now().Unix(), id); err != nil {
				t.Fatal(err)
			}
		}
		code, result := doBulkEdit(t, s, map[string]any{
			"documents": []int64{id}, "method": edit.method,
		}, adminPrincipal(1))
		if code != http.StatusOK || result.Applied != 1 {
			t.Fatalf("%s status=%d result=%+v", edit.method, code, result)
		}
	}

	var effects, renamed int
	if err := s.DB.Read.QueryRow(`
		SELECT (SELECT count(*) FROM test_bulk_update_effects),
		       count(*) FILTER (WHERE title='Should not run')
		FROM documents
		WHERE id=? OR id IN (?,?,?,?)
	`, failed, lifecycleIDs[0], lifecycleIDs[1], lifecycleIDs[2], lifecycleIDs[3]).Scan(&effects, &renamed); err != nil {
		t.Fatal(err)
	}
	if effects != 0 || renamed != 0 {
		t.Fatalf("excluded edits produced effects/renames=%d/%d", effects, renamed)
	}
}

func TestRescanLanguagesReflectAvailableEngines(t *testing.T) {
	s := newBulkServer(t)
	seedUser(t, s.DB, 1)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "tesseract"), []byte(`#!/bin/sh
printf '%s\n' eng chi_sim script/Latin osd equ --help ../eng
`), 0o700); err != nil {
		t.Fatal(err)
	}
	engines := []string{"auto"}
	languages := []string{"eng"}
	s.RuntimePreferencesReader = func(context.Context) (RuntimePreferencesStatus, error) {
		return RuntimePreferencesStatus{
			BackupIntervalHours: 12, OCREngines: engines, OCRLanguages: languages,
		}, nil
	}
	mux := http.NewServeMux()
	s.Register(mux)
	const path = "/api/documents/rescan-languages"
	denied := httptest.NewRecorder()
	mux.ServeHTTP(denied, scopedReaderRequest(path, "", nil))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("unscoped language probe: %d", denied.Code)
	}
	check := func(want string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), memberPrincipal(1))))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("engines=%v status=%d choices=%s", engines, rec.Code, rec.Body)
		}
	}
	// Extra installed packs aren't a reason to prompt in an English-only archive.
	check(`{"available":[]}`)
	languages = []string{"eng", "eng"}
	check(`{"available":[]}`)
	languages = []string{"fra", "eng", "-l"}
	check(`{"available":["chi_sim","eng","script/Latin"]}`)
	engines = []string{"http", "ocrmypdf"}
	check(`{"available":["chi_sim","eng","fra","script/Latin"]}`)
	engines = []string{"http"}
	check(`{"available":["eng","fra"]}`)
	model := visionocr.Options{Endpoint: "http://localhost/ocr", Model: "local-reader"}
	enableBulkVision(t, s, model)
	target := func() string { return model.Target() }
	check(`{"available":["eng","fra"],"vision":{"hosted":false,"model":"local-reader","target":"` + target() + `"}}`)
	t.Setenv("PATH", t.TempDir())
	engines = []string{"tesseract"}
	check(`{"available":[],"vision":{"hosted":false,"model":"local-reader","target":"` + target() + `"}}`)
	languages = []string{"eng"}
	model.Endpoint = "https://hosted.example/ocr"
	enableBulkVision(t, s, model)
	check(`{"available":[],"vision":{"hosted":true,"model":"local-reader","target":"` + target() + `"}}`)

	if err := settings.Set(t.Context(), s.DB, settings.KeyVisionOCR, "invalid"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), memberPrincipal(1))))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable vision settings must not start an archive rescan: %d", rec.Code)
	}
}

func enableBulkVision(t *testing.T, s *Server, model visionocr.Options) {
	t.Helper()
	s.ActiveVisionModel = func() (visionocr.Options, bool) { return model, false }
	if err := settings.SaveVisionOCR(t.Context(), s.DB, settings.VisionOCRConfig{Target: model.Target()}); err != nil {
		t.Fatal(err)
	}
}

func TestBulkRescanLanguagesAreValidatedAndLimitedToAuthorizedJobs(t *testing.T) {
	s := newBulkServer(t)
	enableBulkVision(t, s, visionocr.Options{Endpoint: "http://localhost/ocr", Model: "reader"})
	inbox := seedStatsJDInbox(t, s.DB)
	allowed := seedStatsDoc(t, s.DB, 1, "rescan-allowed", "Allowed", inbox, false, 0)
	denied := seedStatsDoc(t, s.DB, 1, "rescan-denied", "Denied", inbox, false, 0)
	seedUser(t, s.DB, 2)
	if _, err := s.DB.ExecWrite(t.Context(), `INSERT INTO object_acls(
		object_kind,object_id,principal_kind,principal_id,perm_bits,created_at,created_by
	) VALUES('document',?,'user',2,?,0,1)`, allowed, int(authz.PermView|authz.PermChange)); err != nil {
		t.Fatal(err)
	}
	s.RuntimePreferencesReader = func(context.Context) (RuntimePreferencesStatus, error) {
		return RuntimePreferencesStatus{OCREngines: []string{"http"}, OCRLanguages: []string{"eng", "fra", "deu"}}, nil
	}
	params := map[string]any{"ocr_languages": []string{"deu", "eng"}}
	body := BulkEditRequest{Documents: []int64{allowed, denied}, Method: "rescan_enqueue", Parameters: params}
	reader := &pluginapi.Principal{Kind: "token", UserID: 1, Role: "admin", Scopes: []string{auth.ScopeDocumentsRead}}
	if code, _ := doBulkEdit(t, s, body, reader); code != http.StatusForbidden {
		t.Fatalf("read-only rescan status=%d", code)
	}
	p := memberPrincipal(2)
	code, result := doBulkEdit(t, s, body, p)
	if code != http.StatusOK || result.Applied != 1 || !result.Results[0].OK || result.Results[1].Code != "forbidden" {
		t.Fatalf("mixed rescan status=%d result=%+v", code, result)
	}
	body.Documents = []int64{denied}
	if code, result := doBulkEdit(t, s, body, p); code != http.StatusOK || result.Applied != 0 {
		t.Fatalf("denied rescan status=%d result=%+v", code, result)
	}
	body.Documents = []int64{allowed}
	for _, bad := range []any{nil, "fra", []string{}, []any{1}, []string{"eng", "eng"}, []string{"eng", "spa"},
		[]string{"../eng"}, []string{"-l"}, []string{"fra+eng"}, []string{"eng;exit"}} {
		params["ocr_languages"] = bad
		if code, _ := doBulkEdit(t, s, body, p); code != http.StatusBadRequest {
			t.Fatalf("ocr_languages=%v status=%d", bad, code)
		}
	}
	body.Parameters = nil
	s.RuntimePreferencesReader = func(context.Context) (RuntimePreferencesStatus, error) {
		t.Fatal("ordinary rescan must not probe or snapshot language settings")
		return RuntimePreferencesStatus{}, nil
	}
	if code, result := doBulkEdit(t, s, body, p); code != http.StatusOK || result.Applied != 1 {
		t.Fatalf("default rescan status=%d result=%+v", code, result)
	}
	var total, overrides, defaults int
	if err := s.DB.Read.QueryRow(`SELECT COUNT(*),
		COUNT(*) FILTER (WHERE doc_id=? AND json_extract(payload,'$.ocr_languages')='["deu","eng"]'
			AND json_type(payload,'$.ocr_engine') IS NULL),
		COUNT(*) FILTER (WHERE doc_id=? AND json_type(payload,'$.ocr_languages') IS NULL
			AND json_type(payload,'$.ocr_engine') IS NULL)
		FROM jobs WHERE kind='post-ingest'`, allowed, allowed).Scan(&total, &overrides, &defaults); err != nil {
		t.Fatal(err)
	}
	if total != 2 || overrides != 1 || defaults != 1 {
		t.Fatalf("jobs: total=%d overrides=%d defaults=%d", total, overrides, defaults)
	}
}

func TestBulkVisionRescanValidatesSelectionAndPreservesContent(t *testing.T) {
	s := newBulkServer(t)
	s.RuntimePreferencesReader = func(context.Context) (RuntimePreferencesStatus, error) {
		t.Fatal("vision rescan must not probe archive OCR languages")
		return RuntimePreferencesStatus{}, nil
	}
	inbox := seedStatsJDInbox(t, s.DB)
	pdf := seedStatsDoc(t, s.DB, 1, "vision-pdf", "Scan", inbox, false, 0)
	image := seedStatsDoc(t, s.DB, 1, "vision-image", "Photo", inbox, false, 0)
	other := seedStatsDoc(t, s.DB, 2, "vision-other", "Notes", inbox, false, 0)
	trashed := seedStatsDoc(t, s.DB, 1, "vision-trashed", "Trash", inbox, true, 1)
	if _, err := s.DB.ExecWrite(t.Context(), `UPDATE documents
		SET content='previous text', mime_type=CASE id WHEN ? THEN 'application/pdf'
		WHEN ? THEN 'image/jpeg' ELSE 'text/plain' END`, pdf, image); err != nil {
		t.Fatal(err)
	}
	p := memberPrincipal(1)
	params := map[string]any{"ocr_engine": "vision"}
	body := BulkEditRequest{Documents: []int64{pdf, other, image}, Method: "rescan_enqueue", Parameters: params}
	if code, _ := doBulkEdit(t, s, body, p); code != http.StatusBadRequest {
		t.Fatalf("disabled vision status=%d", code)
	}
	enableBulkVision(t, s, visionocr.Options{Endpoint: "http://localhost/ocr", Model: "reader"})
	params["vision_target"] = "old-destination"
	if code, _ := doBulkEdit(t, s, body, p); code != http.StatusBadRequest {
		t.Fatalf("stale target status=%d", code)
	}
	params["vision_target"] = (visionocr.Options{Endpoint: "http://localhost/ocr", Model: "reader"}).Target()
	for _, bad := range []any{nil, "", "auto", "Vision", " vision", 1, []string{"vision"}} {
		params["ocr_engine"] = bad
		if code, _ := doBulkEdit(t, s, body, p); code != http.StatusBadRequest {
			t.Fatalf("ocr_engine=%v status=%d", bad, code)
		}
	}
	params["ocr_engine"] = "vision"
	params["ocr_languages"] = []string{"eng"}
	if code, _ := doBulkEdit(t, s, body, p); code != http.StatusBadRequest {
		t.Fatalf("mixed overrides status=%d", code)
	}
	delete(params, "ocr_languages")
	locked := seedStatsDoc(t, s.DB, 1, "vision-locked", "Locked", inbox, false, 0)
	if _, err := s.DB.ExecWrite(t.Context(), `UPDATE documents SET encryption_state='encrypted' WHERE id=?`, locked); err != nil {
		t.Fatal(err)
	}
	body.Documents = []int64{pdf, other, image, trashed, locked}
	for _, tc := range []struct {
		principal *pluginapi.Principal
		otherCode string
	}{{adminPrincipal(1), "unsupported_format"}, {p, "forbidden"}} {
		path := "/api/documents/rescan-languages?documents=" + strconv.FormatInt(pdf, 10) + "," + strconv.FormatInt(other, 10) + "," + strconv.FormatInt(locked, 10)
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		s.RuntimePreferencesReader = func(context.Context) (RuntimePreferencesStatus, error) {
			return RuntimePreferencesStatus{}, nil
		}
		s.rescanLanguages(rec, req.WithContext(auth.WithPrincipal(req.Context(), tc.principal)))
		var choices struct {
			Vision struct{ Issues map[int64]string }
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &choices); err != nil || len(choices.Vision.Issues) != 2 ||
			choices.Vision.Issues[other] != tc.otherCode || choices.Vision.Issues[locked] != "locked" {
			t.Fatalf("vision preflight: %s", rec.Body)
		}
		code, result := doBulkEdit(t, s, body, tc.principal)
		if code != http.StatusOK || result.Applied != 0 || len(result.Results) != len(body.Documents) {
			t.Fatalf("mixed vision rescan status=%d result=%+v", code, result)
		}
		for i, want := range []string{"not_queued", tc.otherCode, "not_queued", "unavailable", "locked"} {
			if got := result.Results[i]; got.ID != body.Documents[i] || got.OK || got.Code != want {
				t.Fatalf("result %d: %+v, want %s", i, got, want)
			}
		}
	}
	body.Documents = []int64{other}
	if code, result := doBulkEdit(t, s, body, p); code != http.StatusOK || result.Applied != 0 {
		t.Fatalf("denied vision rescan status=%d result=%+v", code, result)
	}
	body.Documents = []int64{pdf, image}
	if code, result := doBulkEdit(t, s, body, p); code != http.StatusOK || result.Applied != 2 {
		t.Fatalf("eligible vision rescan status=%d result=%+v", code, result)
	}
	var total, valid int
	if err := s.DB.Read.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT j.doc_id) FILTER (
		WHERE j.doc_id IN (?,?) AND json_extract(j.payload,'$.ocr_engine')='vision'
		AND json_type(j.payload,'$.ocr_languages') IS NULL AND d.content='previous text')
		FROM jobs j JOIN documents d ON d.id=j.doc_id WHERE j.kind='post-ingest'`, pdf, image).Scan(&total, &valid); err != nil {
		t.Fatal(err)
	}
	if total != 2 || valid != 2 {
		t.Fatalf("vision jobs total=%d valid=%d", total, valid)
	}
}

func TestBulkEdit_Anonymous(t *testing.T) {
	s := newBulkServer(t)
	code, _ := doBulkEdit(t, s, map[string]any{"documents": []int64{1}, "method": "trash"}, nil)
	if code != 401 {
		t.Fatalf("anonymous status=%d, want 401", code)
	}
}

func TestBulkEdit_BadMethod(t *testing.T) {
	s := newBulkServer(t)
	docA := seedStatsDoc(t, s.DB, 1, "sha_a", "a", seedStatsJDInbox(t, s.DB), false, 0)
	code, _ := doBulkEdit(t, s,
		map[string]any{"documents": []int64{docA}, "method": "nuke"},
		adminPrincipal(1))
	if code != 400 {
		t.Errorf("unknown-method status=%d, want 400", code)
	}
}

func TestBulkEdit_TrashHappyPath(t *testing.T) {
	s := newBulkServer(t)
	d := s.DB
	inbox := seedStatsJDInbox(t, s.DB)
	a := seedStatsDoc(t, s.DB, 1, "sha_a", "a", inbox, false, 0)
	b := seedStatsDoc(t, s.DB, 1, "sha_b", "b", inbox, false, 0)

	code, body := doBulkEdit(t, s,
		map[string]any{"documents": []int64{a, b}, "method": "trash"},
		adminPrincipal(1))
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if body.Applied != 2 || body.Total != 2 {
		t.Errorf("applied=%d total=%d, want 2/2 (body=%+v)", body.Applied, body.Total, body)
	}
	// Both docs must now be trashed.
	var trashed int
	_ = d.Read.QueryRow(
		`SELECT COUNT(*) FROM documents WHERE id IN (?,?) AND trashed_at IS NOT NULL`,
		a, b).Scan(&trashed)
	if trashed != 2 {
		t.Errorf("trashed count = %d, want 2", trashed)
	}
	// Exactly one audit row, not two.
	var n int
	_ = d.Read.QueryRow(
		`SELECT COUNT(*) FROM audit_events WHERE action = 'documents.bulk_edit'`).Scan(&n)
	if n != 1 {
		t.Errorf("bulk_edit audit rows = %d, want 1", n)
	}
}

func TestBulkRenderedLayoutRequiresPreviousArchiveNumber(t *testing.T) {
	s := newBulkServer(t)
	docID := seedStatsDoc(t, s.DB, 1, "layout-sha", "Layout", seedStatsJDInbox(t, s.DB), false, 0)
	if _, err := s.DB.Write.Exec(`
		INSERT INTO storage_paths(id, system_id, name, slug, path, created_at, updated_at)
		VALUES (901, 1, 'Imported folders', 'imported-folders', 'Legacy/{{ asn }}/{{ title }}', 0, 0)
	`); err != nil {
		t.Fatal(err)
	}
	request := map[string]any{
		"documents": []int64{docID}, "method": "set_rendered_layout",
		"parameters": map[string]any{"rendered_layout_id": 901},
	}
	code, _ := doBulkEdit(t, s, request, adminPrincipal(1))
	if code != http.StatusConflict {
		t.Fatalf("layout without archive serial number status=%d, want 409", code)
	}
	var stored sql.NullInt64
	if err := s.DB.Read.QueryRow(`SELECT storage_path_id FROM documents WHERE id=?`, docID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.Valid {
		t.Fatalf("failed layout assignment stored %d", stored.Int64)
	}
	if _, err := s.DB.Write.Exec(`UPDATE documents SET archive_serial_number=77 WHERE id=?`, docID); err != nil {
		t.Fatal(err)
	}
	code, response := doBulkEdit(t, s, request, adminPrincipal(1))
	if code != http.StatusOK || response.Applied != 1 {
		t.Fatalf("compatible layout status=%d response=%+v", code, response)
	}
}

func TestBulkRestoreRejectsExpiredDocumentsAtomically(t *testing.T) {
	s := newBulkServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	recoverable := seedStatsDoc(t, s.DB, 1, "recoverable-sha", "Recoverable", inbox, false, 0)
	expired := seedStatsDoc(t, s.DB, 1, "expired-sha", "Expired", inbox, false, 0)
	now := time.Now().Unix()
	if _, err := s.DB.Write.Exec(`UPDATE documents SET trashed_at = CASE id WHEN ? THEN ? ELSE ? END
		WHERE id IN (?, ?)`, recoverable, now, time.Now().Add(-trash.Retention-time.Hour).Unix(), recoverable, expired); err != nil {
		t.Fatal(err)
	}
	code, _ := doBulkEdit(t, s, map[string]any{
		"documents": []int64{recoverable, expired}, "method": "restore",
	}, adminPrincipal(1))
	if code != http.StatusBadRequest {
		t.Fatalf("expired batch status=%d, want 400", code)
	}
	var stillTrashed, audits int
	if err := s.DB.Read.QueryRow(`SELECT COUNT(*) FROM documents WHERE id IN (?, ?) AND trashed_at IS NOT NULL`, recoverable, expired).Scan(&stillTrashed); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Read.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action='documents.bulk_edit'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if stillTrashed != 2 || audits != 0 {
		t.Fatalf("failed restore changed state: trashed=%d audits=%d", stillTrashed, audits)
	}
	code, response := doBulkEdit(t, s, map[string]any{
		"documents": []int64{recoverable}, "method": "restore",
	}, adminPrincipal(1))
	if code != http.StatusOK || response.Applied != 1 {
		t.Fatalf("recoverable restore status=%d response=%+v", code, response)
	}
	if jobs := renderJobCounts(t, s); jobs[recoverable] != 1 || jobs[expired] != 0 {
		t.Fatalf("render jobs after restore=%v, want one for the restored document only", jobs)
	}
}

func TestBulkEditAddTagTakesOwnershipOfClassifierReview(t *testing.T) {
	s := newBulkServer(t)
	docID := seedStatsDoc(t, s.DB, 1, "review-sha", "Review", seedStatsJDInbox(t, s.DB), false, 0)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		INSERT INTO tags(system_id, id, name, slug, created_at, updated_at)
		VALUES (1, 99, 'needs-review', 'needs-review', 0, 0);
		INSERT INTO document_tags(document_id, tag_id, classifier_owned) VALUES (?, 99, 1)
	`, docID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		code, body := doBulkEdit(t, s, map[string]any{
			"documents": []int64{docID}, "method": "add_tag",
			"parameters": map[string]any{"tag_id": 99},
		}, adminPrincipal(1))
		if code != 200 || body.Applied != 1 {
			t.Fatalf("status=%d body=%+v", code, body)
		}
	}
	var count, owned int
	if err := s.DB.Read.QueryRow(`
		SELECT COUNT(*), SUM(classifier_owned) FROM document_tags WHERE document_id = ?
	`, docID).Scan(&count, &owned); err != nil {
		t.Fatal(err)
	}
	if count != 1 || owned != 0 {
		t.Fatalf("tags=%d classifier_owned=%d, want 1/0", count, owned)
	}
}

func TestPatchDocumentClearsOnlyClassifierReviewTag(t *testing.T) {
	s := newBulkServer(t)
	category := seedStatsJDInbox(t, s.DB)
	automatic := seedStatsDoc(t, s.DB, 1, "review-auto-sha", "Automatic", category, false, 0)
	manual := seedStatsDoc(t, s.DB, 1, "review-manual-sha", "Manual", category, false, 0)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		INSERT INTO tags(system_id, id, name, slug, created_at, updated_at)
		VALUES (1, 99, 'needs-review', 'needs-review', 0, 0);
		INSERT INTO document_tags(document_id, tag_id, classifier_owned)
		VALUES (?, 99, 1), (?, 99, 0)
	`, automatic, manual); err != nil {
		t.Fatal(err)
	}
	baseline, err := documentstate.Load(t.Context(), s.DB.Read, automatic)
	if err != nil {
		t.Fatal(err)
	}
	engine := approvals.New(s.DB, s.Log)
	if err := s.DB.WriteTx(t.Context(), func(tx *sql.Tx) error {
		return approvals.ProposeDocumentChangeInTx(t.Context(), tx, automatic, approvals.DocumentChange{
			Field: "title", Value: "Suggested title", Confidence: .9, Source: "llm", Baseline: &baseline,
		})
	}); err != nil {
		t.Fatal(err)
	}
	var runID int64
	if err := s.DB.Read.QueryRow(`SELECT id FROM approval_runs WHERE doc_id=?`, automatic).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if err := engine.Advance(t.Context(), runID, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{automatic, manual} {
		req := httptest.NewRequest(http.MethodPatch, "/api/documents/"+strconv.FormatInt(id, 10),
			bytes.NewBufferString(`{"title":"Reviewed"}`)).
			WithContext(auth.WithPrincipal(context.Background(), adminPrincipal(1)))
		req.SetPathValue("id", strconv.FormatInt(id, 10))
		rec := httptest.NewRecorder()
		s.PatchDocument(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("patch document %d: status=%d body=%s", id, rec.Code, rec.Body.String())
		}
	}
	var remaining, owned int64
	if err := s.DB.Read.QueryRow(`
		SELECT document_id, classifier_owned FROM document_tags WHERE tag_id=99
	`).Scan(&remaining, &owned); err != nil {
		t.Fatal(err)
	}
	if remaining != manual || owned != 0 {
		t.Fatalf("review tag remains on document %d with classifier_owned=%d, want only manual document %d", remaining, owned, manual)
	}
	var runState, taskState string
	if err := s.DB.Read.QueryRow(`SELECT state FROM approval_runs WHERE id=?`, runID).Scan(&runState); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Read.QueryRow(`SELECT status FROM approval_tasks WHERE run_id=?`, runID).Scan(&taskState); err != nil {
		t.Fatal(err)
	}
	if runState != "cancelled" || taskState != "expired" {
		t.Fatalf("superseded approval run=%q task=%q", runState, taskState)
	}
}

func TestBulkMetadataAndTagEditsClearOnlyClassifierReviewTag(t *testing.T) {
	s := newBulkServer(t)
	category := seedStatsJDInbox(t, s.DB)
	metadata := seedStatsDoc(t, s.DB, 1, "bulk-review-metadata", "Metadata", category, false, 0)
	tagged := seedStatsDoc(t, s.DB, 1, "bulk-review-tagged", "Tagged", category, false, 0)
	manual := seedStatsDoc(t, s.DB, 1, "bulk-review-manual", "Manual", category, false, 0)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		INSERT INTO tags(system_id, id, name, slug, created_at, updated_at)
		VALUES (1, 99, 'needs-review', 'needs-review', 0, 0),
		       (1, 100, 'Travel', 'travel', 0, 0);
		INSERT INTO document_tags(document_id, tag_id, classifier_owned)
		VALUES (?, 99, 1), (?, 99, 1), (?, 99, 0)
	`, metadata, tagged, manual); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []struct {
		ids    []int64
		method string
		params map[string]any
	}{
		{[]int64{metadata, manual}, "set_sensitivity", map[string]any{"sensitivity": "restricted"}},
		{[]int64{tagged}, "add_tag", map[string]any{"tag_id": 100}},
	} {
		code, result := doBulkEdit(t, s, map[string]any{
			"documents": edit.ids, "method": edit.method, "parameters": edit.params,
		}, adminPrincipal(1))
		if code != http.StatusOK || result.Applied != len(edit.ids) {
			t.Fatalf("%s: status=%d response=%+v", edit.method, code, result)
		}
	}
	var remaining, owned int64
	if err := s.DB.Read.QueryRow(`
		SELECT document_id, classifier_owned FROM document_tags WHERE tag_id=99
	`).Scan(&remaining, &owned); err != nil {
		t.Fatal(err)
	}
	if remaining != manual || owned != 0 {
		t.Fatalf("review tag remains on document %d with classifier_owned=%d, want only manual document %d", remaining, owned, manual)
	}
}

func TestBulkEdit_TrashRequiresDeletePermission(t *testing.T) {
	s := newBulkServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	docID := seedStatsDoc(t, s.DB, 1, "shared-sha", "shared", inbox, false, 0)
	seedUser(t, s.DB, 2)
	if _, err := s.DB.Write.ExecContext(context.Background(), `
		INSERT INTO object_acls(
			object_kind, object_id, principal_kind, principal_id,
			perm_bits, created_at, created_by
		) VALUES ('document', ?, 'user', 2, ?, 0, 1)
	`, docID, int(authz.PermView|authz.PermChange)); err != nil {
		t.Fatal(err)
	}

	code, body := doBulkEdit(t, s,
		map[string]any{"documents": []int64{docID}, "method": "trash"},
		memberPrincipal(2))
	if code != 200 || body.Applied != 0 || body.Results[0].Code != "forbidden" {
		t.Fatalf("trash status=%d body=%+v", code, body)
	}
	code, body = doBulkEdit(t, s,
		map[string]any{
			"documents":  []int64{docID},
			"method":     "set_sensitivity",
			"parameters": map[string]any{"sensitivity": "internal"},
		}, memberPrincipal(2))
	if code != 200 || body.Applied != 1 {
		t.Fatalf("metadata edit status=%d body=%+v", code, body)
	}
}

func TestBulkEdit_AuthorizerErrorFailsRequest(t *testing.T) {
	s := newBulkServer(t)
	inbox := seedStatsJDInbox(t, s.DB)
	docID := seedStatsDoc(t, s.DB, 1, "auth-error-sha", "auth error", inbox, false, 0)
	if _, err := s.DB.Write.Exec(`UPDATE documents SET sensitivity='public' WHERE id=?`, docID); err != nil {
		t.Fatal(err)
	}
	s.Authz = authorizerFunc(func(context.Context, authz.Principal, authz.Kind, int64, authz.Perm) error {
		return errors.New("authorizer unavailable")
	})

	code, _ := doBulkEdit(t, s,
		map[string]any{
			"documents": []int64{docID},
			"method":    "set_sensitivity",
			"parameters": map[string]any{
				"sensitivity": "internal",
			},
		}, adminPrincipal(1))
	if code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", code)
	}
	var sensitivity string
	if err := s.DB.Read.QueryRow(`SELECT sensitivity FROM documents WHERE id=?`, docID).Scan(&sensitivity); err != nil {
		t.Fatal(err)
	}
	if sensitivity != "public" {
		t.Fatalf("authorization failure mutated document sensitivity to %q", sensitivity)
	}
}

func TestBulkEdit_SetJDCategory(t *testing.T) {
	s := newBulkServer(t)
	d := s.DB
	inbox := seedStatsJDInbox(t, s.DB)
	a := seedStatsDoc(t, s.DB, 1, "sha_a", "a", inbox, false, 0)

	// Seed a second JD category to move to.
	_, err := d.Write.ExecContext(context.Background(), `
		INSERT INTO jd_categories(system_id, id, area_start, code, name)
		VALUES (1, 2, 0, 2, 'Tax')`)
	if err != nil {
		t.Fatal(err)
	}

	code, body := doBulkEdit(t, s,
		map[string]any{
			"documents":  []int64{a},
			"method":     "set_jd_category",
			"parameters": map[string]any{"jd_category_id": 2},
		},
		adminPrincipal(1))
	if code != 200 || body.Applied != 1 {
		t.Fatalf("status=%d body=%+v", code, body)
	}
	var got int64
	_ = d.Read.QueryRow(`SELECT jd_category_id FROM documents WHERE id = ?`, a).Scan(&got)
	if got != 2 {
		t.Errorf("jd_category_id = %d, want 2", got)
	}
}

func TestBulkPathMetadataEnqueuesRenderOnlyOnChange(t *testing.T) {
	s := newBulkServer(t)
	docID := seedStatsDoc(t, s.DB, 1, "render-sha", "Receipt", seedStatsJDInbox(t, s.DB), false, 0)
	if _, err := s.DB.ExecWrite(t.Context(), `
		INSERT INTO jd_categories(system_id,id,area_start,code,name,system)
		SELECT 1,902,area_start,CASE WHEN code=area_start THEN area_start+1 ELSE area_start END,'Filed',0 FROM jd_categories WHERE system_id=1 ORDER BY id LIMIT 1;
		INSERT INTO correspondents(system_id,id,name,slug,created_at,updated_at)
		VALUES(1,903,'Acme','acme',0,0);
		INSERT INTO tags(system_id,id,name,slug,created_at,updated_at)
		VALUES(1,904,'Paid','paid',0,0);
		INSERT INTO storage_paths(system_id,id,name,slug,path,created_at,updated_at)
		VALUES(1,905,'By title','by-title','{{ title }}',0,0);
	`); err != nil {
		t.Fatal(err)
	}
	edits := []struct {
		method   string
		params   map[string]any
		wantJobs int
	}{
		{"set_correspondent", map[string]any{"correspondent_id": 903}, 1},
		{"set_correspondent", map[string]any{"correspondent_id": 903}, 1},
		{"set_jd_category", map[string]any{"jd_category_id": 902}, 2},
		{"set_jd_category", map[string]any{"jd_category_id": 902}, 2},
		{"add_tag", map[string]any{"tag_id": 904}, 3},
		{"add_tag", map[string]any{"tag_id": 904}, 3},
		{"remove_tag", map[string]any{"tag_id": 904}, 4},
		{"remove_tag", map[string]any{"tag_id": 904}, 4},
		{"set_rendered_layout", map[string]any{"rendered_layout_id": 905}, 5},
		{"set_rendered_layout", map[string]any{"rendered_layout_id": 905}, 5},
	}
	for _, edit := range edits {
		code, result := doBulkEdit(t, s, map[string]any{
			"documents": []int64{docID}, "method": edit.method, "parameters": edit.params,
		}, adminPrincipal(1))
		if code != http.StatusOK || result.Applied != 1 {
			t.Fatalf("%s: status=%d result=%+v", edit.method, code, result)
		}
		var jobs int
		if err := s.DB.Read.QueryRow(
			`SELECT count(*) FROM jobs WHERE kind='render' AND doc_id=?`, docID,
		).Scan(&jobs); err != nil {
			t.Fatal(err)
		}
		if jobs != edit.wantJobs {
			t.Fatalf("%s render jobs=%d, want %d", edit.method, jobs, edit.wantJobs)
		}
	}
}

func TestBulkCategoryDispatcherConvergesRenderedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rendered views require Unix symlinks")
	}
	s := newBulkServer(t)
	docID := seedStatsDoc(t, s.DB, 1, "placeholder", "Receipt", seedStatsJDInbox(t, s.DB), false, 0)
	root := t.TempDir()
	cas, err := blob.New(root)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := cas.Put(strings.NewReader("receipt bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecWrite(t.Context(), `
		UPDATE documents SET original_blob=?,original_size=?,mime_type='application/pdf' WHERE id=?;
		INSERT INTO jd_categories(system_id,id,area_start,code,name,system)
		SELECT 1,906,area_start,CASE WHEN code=area_start THEN area_start+1 ELSE area_start END,'Filed',0 FROM jd_categories WHERE system_id=1 ORDER BY id LIMIT 1;
	`, ref.SHA256, ref.Size, docID); err != nil {
		t.Fatal(err)
	}
	renderDir := filepath.Join(root, "rendered")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	renderer, err := view.New(s.DB, cas, renderDir, log)
	if err != nil {
		t.Fatal(err)
	}
	oldPath, err := renderer.Render(t.Context(), docID)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := jobs.New(s.DB, log)
	dispatcher.Register(view.NewHandler(renderer))
	ctx, cancel := context.WithCancel(t.Context())
	go dispatcher.Run(ctx)
	t.Cleanup(func() {
		cancel()
		dispatcher.Stop()
	})

	code, result := doBulkEdit(t, s, map[string]any{
		"documents": []int64{docID}, "method": "set_jd_category",
		"parameters": map[string]any{"jd_category_id": 906},
	}, adminPrincipal(1))
	if code != http.StatusOK || result.Applied != 1 {
		t.Fatalf("bulk category: status=%d result=%+v", code, result)
	}
	dispatcher.Nudge()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		var state string
		if err := s.DB.Read.QueryRow(
			`SELECT state FROM jobs WHERE kind='render' AND doc_id=? ORDER BY id DESC LIMIT 1`, docID,
		).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "done" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatalf("render job state=%q, want done", state)
		case <-time.After(10 * time.Millisecond):
		}
	}
	var newPath string
	if err := s.DB.Read.QueryRow(
		`SELECT new_path FROM render_moves WHERE document_id=? ORDER BY id DESC LIMIT 1`, docID,
	).Scan(&newPath); err != nil {
		t.Fatal(err)
	}
	if newPath == oldPath {
		t.Fatalf("category mutation retained old rendered path %q", oldPath)
	}
	if got, err := os.ReadFile(filepath.Join(renderDir, newPath)); err != nil || string(got) != "receipt bytes" {
		t.Fatalf("new rendered path %q = %q, %v", newPath, got, err)
	}
	if _, err := os.Lstat(filepath.Join(renderDir, oldPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old rendered path %q remains: %v", oldPath, err)
	}
}

func TestBulkRemovingAbsentTagInvalidatesInFlightSuggestion(t *testing.T) {
	s := newBulkServer(t)
	docID := seedStatsDoc(t, s.DB, 1, "tag-intent-source", "Source", seedStatsJDInbox(t, s.DB), false, 0)
	if _, err := s.DB.Write.Exec(`INSERT INTO tags(system_id,id,name,slug,created_at,updated_at) VALUES(1,301,'Suggested','suggested',0,0)`); err != nil {
		t.Fatal(err)
	}
	baseline, err := documentstate.Load(t.Context(), s.DB.Read, docID)
	if err != nil {
		t.Fatal(err)
	}
	code, result := doBulkEdit(t, s, map[string]any{
		"documents": []int64{docID}, "method": "remove_tag",
		"parameters": map[string]any{"tag_id": 301},
	}, adminPrincipal(1))
	if code != http.StatusOK || result.Applied != 1 {
		t.Fatalf("remove absent tag: status=%d result=%+v", code, result)
	}
	err = s.DB.WriteTx(t.Context(), func(tx *sql.Tx) error {
		return approvals.ProposeDocumentChangeInTx(t.Context(), tx, docID, approvals.DocumentChange{
			Field: "tag", ValueID: 301, Confidence: 1, Source: "llm", Baseline: &baseline,
		})
	})
	if !errors.Is(err, approvals.ErrStaleProposal) {
		t.Fatalf("inference survived explicit removal: %v", err)
	}
}
