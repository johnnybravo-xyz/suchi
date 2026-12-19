// SPDX-License-Identifier: AGPL-3.0-or-later

package rescan_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/rescan"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

// newDetectorEngine sets up the approvals engine with the rescan-proposal
// def seeded + the rescan_enqueue handler registered — the same shape
// main.go wires. Returns the engine and the ownerID from setupDB.
func newDetectorEngine(t *testing.T) (*approvals.Engine, *db.DB, int64) {
	t.Helper()
	d, owner := setupDB(t)
	return detectorEngine(t, d), d, owner
}

func detectorEngine(t *testing.T, d *db.DB) *approvals.Engine {
	t.Helper()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	e := approvals.New(d, log)
	e.RegisterHandler(rescan.NewHandler(d))
	e.SetAssigneeResolver(approvals.AdminAssigneeResolver{Engine: e, Log: log})
	if err := e.EnsureDef(context.Background(), 1, rescan.ProposalSlug, rescan.ProposalSpec(), adminActor()); err != nil {
		t.Fatalf("seed proposal def: %v", err)
	}
	return e
}

func adminActor() *pluginapi.Principal {
	return &pluginapi.Principal{Kind: "user", UserID: 1, Role: "admin"}
}

func countProposalRuns(t *testing.T, ctx context.Context, d *db.DB, state string) int {
	t.Helper()
	var n int
	err := d.Read.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM approval_runs r
		JOIN approval_defs def ON def.id = r.def_id
		WHERE def.slug = ? AND r.state = ?
	`, rescan.ProposalSlug, state).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestValidateProposalVersions(t *testing.T) {
	current := rescan.Versions{OCR: 2, LLM: 3, Content: 2}
	for _, tc := range []struct {
		name     string
		proposal rescan.Versions
		wantErr  bool
	}{
		{name: "default off"},
		{name: "earlier recommendation", proposal: rescan.Versions{OCR: 1}},
		{name: "current recommendations", proposal: current},
		{name: "negative", proposal: rescan.Versions{LLM: -1}, wantErr: true},
		{name: "future", proposal: rescan.Versions{Content: 3}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := rescan.ValidateProposalVersions(tc.proposal, current)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateProposalVersions(%+v, %+v) error = %v, wantErr %t", tc.proposal, current, err, tc.wantErr)
			}
		})
	}
}

func TestDetect_StartsRun_WhenStaleFound(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	// Two docs at OCR v0; binary at v2 → both stale.
	seedDoc(t, ctx, d, owner, "sha-a", 0)
	seedDoc(t, ctx, d, owner, "sha-b", 0)

	err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 1 {
		t.Fatalf("expected 1 running proposal, got %d", got)
	}
	var targets int
	if err := d.Read.QueryRowContext(ctx, `
		SELECT json_array_length(json_extract(r.vars_json, '$.target_documents'))
		FROM approval_runs r
		JOIN approval_defs def ON def.id = r.def_id
		WHERE def.slug = ? AND r.state = 'running'
	`, rescan.ProposalSlug).Scan(&targets); err != nil {
		t.Fatal(err)
	}
	if targets != 2 {
		t.Fatalf("proposal target preview has %d documents, want 2", targets)
	}
}

func TestDetect_RejectsRevisionThatWouldChangeInStorage(t *testing.T) {
	revision := int64(1<<53 + 1)
	if int64(int(revision)) != revision {
		t.Skip("all int revisions fit exactly in a JSON float on this platform")
	}
	e, d, owner := newDetectorEngine(t)
	seedDoc(t, t.Context(), d, owner, "sha-stale", 1)
	if err := rescan.EnsureProposals(t.Context(), d, 1, e, rescan.Versions{OCR: 2}); err != nil {
		t.Fatal(err)
	}
	err := rescan.EnsureProposals(t.Context(), d, 1, e, rescan.Versions{OCR: int(revision)})
	if !errors.Is(err, rescan.ErrMalformedProposalVars) {
		t.Fatalf("expected invalid revision, got %v", err)
	}
	if countProposalRuns(t, t.Context(), d, "running") != 1 || countProposalRuns(t, t.Context(), d, "cancelled") != 0 {
		t.Fatal("invalid revision replaced the previous reminder")
	}
}

func TestDetect_LegacyUserRunsDoNotSuppressReminder(t *testing.T) {
	ctx := t.Context()
	e, d, owner := newDetectorEngine(t)
	seedDoc(t, ctx, d, owner, "legacy-rescan", 0)
	if _, err := e.Start(ctx, 1, rescan.ProposalSlug, 0, map[string]any{"kind": "ocr", "current_version": 2}, adminActor()); err != nil {
		t.Fatal(err)
	}
	resolveProposal(t, ctx, e, "dismiss")
	if _, err := e.Start(ctx, 1, rescan.ProposalSlug, 0, map[string]any{"kind": "ocr"}, adminActor()); err != nil {
		t.Fatal(err)
	}
	if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 2}); err != nil {
		t.Fatal(err)
	}
	var revision int
	if err := d.Read.QueryRowContext(ctx, `
		SELECT json_extract(vars_json, '$.current_version') FROM approval_runs
		WHERE started_by IS NULL AND state = 'running'`).Scan(&revision); err != nil || revision != 2 {
		t.Fatalf("system reminder revision = %d, err=%v", revision, err)
	}
}

func TestDetect_Idempotent_SameVersionNoDoubleStart(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	seedDoc(t, ctx, d, owner, "sha-a", 0)

	v := rescan.Versions{OCR: 2}
	if err := rescan.EnsureProposals(ctx, d, 1, e, v); err != nil {
		t.Fatal(err)
	}
	// Second pass — should find the pending run and no-op.
	if err := rescan.EnsureProposals(ctx, d, 1, e, v); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 1 {
		t.Fatalf("double-boot idempotency: got %d running runs, want 1", got)
	}
}

func resolveProposal(t *testing.T, ctx context.Context, e *approvals.Engine, choice string) int64 {
	t.Helper()
	var runID int64
	if err := e.DB().Read.QueryRowContext(ctx, `
		SELECT r.id FROM approval_runs r
		JOIN approval_defs def ON def.id = r.def_id
		WHERE def.slug = ? AND r.state = 'running'
		ORDER BY r.id DESC LIMIT 1
	`, rescan.ProposalSlug).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if err := e.Advance(ctx, runID, ""); err != nil {
		t.Fatal(err)
	}
	_, tasks, err := e.GetRun(ctx, runID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("proposal review: tasks=%v err=%v", tasks, err)
	}
	if err := e.Resolve(ctx, tasks[0].ID, choice, adminActor()); err != nil {
		t.Fatal(err)
	}
	return runID
}

func TestDetect_DismissalSurvivesRestart(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(fmt.Sprintf("advance_completed=%t", completed), func(t *testing.T) {
			ctx := context.Background()
			e, d, owner := newDetectorEngine(t)
			seedDoc(t, ctx, d, owner, "sha-dismissed", 0)
			versions := rescan.Versions{OCR: 2}
			if err := rescan.EnsureProposals(ctx, d, 1, e, versions); err != nil {
				t.Fatal(err)
			}
			runID := resolveProposal(t, ctx, e, "dismiss")
			if completed {
				if err := e.Advance(ctx, runID, "dismiss"); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := db.Open(ctx, d.Path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			e = detectorEngine(t, reopened)
			for range 2 {
				if err := rescan.EnsureProposals(ctx, reopened, 1, e, versions); err != nil {
					t.Fatal(err)
				}
			}
			if got := countProposalRuns(t, ctx, reopened, "running"); got != 0 {
				t.Fatalf("dismissed proposal reopened after restart: %d running", got)
			}
			if !completed {
				if err := e.Advance(ctx, runID, "dismiss"); err != nil {
					t.Fatalf("resume queued dismissal: %v", err)
				}
			}
		})
	}
}

func TestDetect_DismissalScopedToKindAndRevision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		versions rescan.Versions
		kind     string
		revision int
	}{
		{"new revision", rescan.Versions{OCR: 3}, "ocr", 3},
		{"other pipeline", rescan.Versions{OCR: 2, Content: 2}, "content", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			e, d, owner := newDetectorEngine(t)
			seedDoc(t, ctx, d, owner, "sha-dismissed", 0)
			if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 2}); err != nil {
				t.Fatal(err)
			}
			runID := resolveProposal(t, ctx, e, "dismiss")
			if err := e.Advance(ctx, runID, "dismiss"); err != nil {
				t.Fatal(err)
			}
			if err := rescan.EnsureProposals(ctx, d, 1, e, tc.versions); err != nil {
				t.Fatal(err)
			}
			if got := countProposalRuns(t, ctx, d, "running"); got != 1 {
				t.Fatalf("want one fresh proposal, got %d", got)
			}
			var kind string
			var revision int
			if err := d.Read.QueryRowContext(ctx, `
				SELECT json_extract(vars_json, '$.kind'), json_extract(vars_json, '$.current_version')
				FROM approval_runs WHERE state = 'running'
			`).Scan(&kind, &revision); err != nil {
				t.Fatal(err)
			}
			if kind != tc.kind || revision != tc.revision {
				t.Fatalf("fresh proposal %s/%d, want %s/%d", kind, revision, tc.kind, tc.revision)
			}
		})
	}
}

func TestDetect_DismissalCancelsRecreatedProposalUnlessAlreadyApproved(t *testing.T) {
	for _, choice := range []string{"", "approve_all", "approve_sample"} {
		t.Run("later_choice="+choice, func(t *testing.T) {
			ctx := context.Background()
			e, d, owner := newDetectorEngine(t)
			seedDoc(t, ctx, d, owner, "sha-dismissed", 0)
			versions := rescan.Versions{OCR: 2}
			if err := rescan.EnsureProposals(ctx, d, 1, e, versions); err != nil {
				t.Fatal(err)
			}
			runID := resolveProposal(t, ctx, e, "dismiss")
			if err := e.Advance(ctx, runID, "dismiss"); err != nil {
				t.Fatal(err)
			}
			// Earlier binaries recreated a run after the completed dismissal.
			duplicateID, err := e.Start(ctx, 1, rescan.ProposalSlug, 0, map[string]any{
				"kind": "ocr", "current_version": 2, "stale_count": 1,
			}, &pluginapi.Principal{Kind: "system"})
			if err != nil {
				t.Fatal(err)
			}
			if choice != "" {
				resolveProposal(t, ctx, e, choice)
			} else if err := e.Advance(ctx, duplicateID, ""); err != nil {
				t.Fatal(err)
			}
			if err := rescan.EnsureProposals(ctx, d, 1, e, versions); err != nil {
				t.Fatal(err)
			}
			run, tasks, err := e.GetRun(ctx, duplicateID)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := "cancelled"
			if choice != "" {
				wantStatus = "running"
			}
			if run.Status != wantStatus || len(tasks) != 0 {
				t.Fatalf("recreated run: status=%s open tasks=%d, want %s/0", run.Status, len(tasks), wantStatus)
			}
			if choice != "" {
				if err := e.Advance(ctx, duplicateID, choice); err != nil {
					t.Fatal(err)
				}
				if err := e.Advance(ctx, duplicateID, ""); err != nil {
					t.Fatal(err)
				}
				var queued int
				if err := d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind = 'post-ingest'`).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				if queued != 1 {
					t.Fatalf("later explicit approval enqueued %d documents, want 1", queued)
				}
			}
		})
	}
}

func TestDetect_SampleApprovalStillOffersRemainingDocuments(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	seedDocs(t, ctx, d, owner, "sha-sample", 21)
	versions := rescan.Versions{OCR: 2}
	if err := rescan.EnsureProposals(ctx, d, 1, e, versions); err != nil {
		t.Fatal(err)
	}
	runID := resolveProposal(t, ctx, e, "approve_sample")
	if err := e.Advance(ctx, runID, "approve_sample"); err != nil {
		t.Fatal(err)
	}
	if err := e.Advance(ctx, runID, ""); err != nil {
		t.Fatal(err)
	}
	remaining, err := rescan.CountProposalStale(ctx, d, 1, "ocr", 2)
	if err != nil || remaining != 1 {
		t.Fatalf("after queuing sample: %d remaining, err=%v, want 1", remaining, err)
	}
	if err := rescan.EnsureProposals(ctx, d, 1, e, versions); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 1 {
		t.Fatalf("sample approval suppressed remaining work: %d proposals, want 1", got)
	}
}

func TestDetect_CancelsWhenStaleHitsZero(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	doc := seedDoc(t, ctx, d, owner, "sha-a", 0)
	v := rescan.Versions{OCR: 2}
	if err := rescan.EnsureProposals(ctx, d, 1, e, v); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 1 {
		t.Fatalf("setup: want 1 running proposal, got %d", got)
	}
	// The doc catches up out-of-band (someone ran suchi rescan).
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET pipeline_version_ocr = 2 WHERE id = ?`, doc); err != nil {
		t.Fatal(err)
	}
	if err := rescan.EnsureProposals(ctx, d, 1, e, v); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 0 {
		t.Fatalf("stale→0: expected cancel; got %d running", got)
	}
	if got := countProposalRuns(t, ctx, d, "cancelled"); got != 1 {
		t.Fatalf("stale→0: expected 1 cancelled run, got %d", got)
	}
}

func TestDetect_SupersedesOnVersionBump(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	seedDoc(t, ctx, d, owner, "sha-a", 0)

	// Boot 1: binary at OCR v2.
	if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 2}); err != nil {
		t.Fatal(err)
	}
	// Boot 2: binary bumped to OCR v3. The v2-tagged run supersedes.
	if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 3}); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "cancelled"); got != 1 {
		t.Fatalf("supersede: expected 1 cancelled, got %d", got)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 1 {
		t.Fatalf("supersede: expected 1 new running, got %d", got)
	}
	// The new run's current_version should be 3.
	var currentVersion int
	err := d.Read.QueryRowContext(ctx, `
		SELECT CAST(json_extract(r.vars_json, '$.current_version') AS INTEGER)
		  FROM approval_runs r
		  JOIN approval_defs def ON def.id = r.def_id
		 WHERE def.slug = ? AND r.state = 'running'
	`, rescan.ProposalSlug).Scan(&currentVersion)
	if err != nil {
		t.Fatal(err)
	}
	if currentVersion != 3 {
		t.Fatalf("new run current_version: got %d, want 3", currentVersion)
	}
}

func TestDetect_LowerPolicyPreservesNewerProposal(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	doc := seedDoc(t, ctx, d, owner, "sha-newer-proposal", 0)

	if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET pipeline_version_ocr = 2 WHERE id = ?`, doc); err != nil {
		t.Fatal(err)
	}
	if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 2}); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 1 {
		t.Fatalf("lower policy left %d newer proposals running, want 1", got)
	}
	if got := countProposalRuns(t, ctx, d, "cancelled"); got != 0 {
		t.Fatalf("lower policy cancelled %d newer proposals, want 0", got)
	}
}

func TestDetect_NoOp_WhenNothingStale(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	seedDoc(t, ctx, d, owner, "sha-a", 2) // already at current
	err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 0 {
		t.Fatalf("no-stale: expected 0 runs, got %d", got)
	}
}

func TestDetect_LLMDoesNotProposeNeverProcessedDocuments(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	seedDoc(t, ctx, d, owner, "sha-never-classified", 0)

	if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{LLM: 1}); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 0 {
		t.Fatalf("version-zero LLM docs opened %d proposal runs, want 0", got)
	}
}

func TestDetect_DoesNotProposeEncryptedDocuments(t *testing.T) {
	ctx := context.Background()
	e, d, owner := newDetectorEngine(t)
	doc := seedDoc(t, ctx, d, owner, "sha-encrypted", 0)
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET encryption_state = 'encrypted' WHERE id = ?`, doc); err != nil {
		t.Fatal(err)
	}

	if err := rescan.EnsureProposals(ctx, d, 1, e, rescan.Versions{OCR: 2}); err != nil {
		t.Fatal(err)
	}
	if got := countProposalRuns(t, ctx, d, "running"); got != 0 {
		t.Fatalf("encrypted document opened %d proposal runs, want 0", got)
	}
}

func TestProposalStillNeededTracksEligibleDocuments(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	vars := map[string]any{
		"kind":             "ocr",
		"current_version":  float64(2),
		"target_documents": []any{},
	}

	first := seedDoc(t, ctx, d, owner, "sha-first", 0)
	needed, err := rescan.ProposalStillNeeded(ctx, d, 1, vars)
	if err != nil || !needed {
		t.Fatalf("live stale document: needed=%v err=%v", needed, err)
	}
	for _, version := range []any{2, int64(2)} {
		vars["current_version"] = version
		needed, err = rescan.ProposalStillNeeded(ctx, d, 1, vars)
		if err != nil || !needed {
			t.Fatalf("current_version=%T: needed=%v err=%v", version, needed, err)
		}
	}
	if _, err := d.Write.ExecContext(ctx, `UPDATE documents SET trashed_at = 1 WHERE id = ?`, first); err != nil {
		t.Fatal(err)
	}
	needed, err = rescan.ProposalStillNeeded(ctx, d, 1, vars)
	if err != nil || needed {
		t.Fatalf("only stale document trashed: needed=%v err=%v", needed, err)
	}

	ids := make([]int64, 11)
	for i := range ids {
		ids[i] = seedDoc(t, ctx, d, owner, fmt.Sprintf("sha-preview-%d", i), 0)
	}
	vars["target_documents"] = ids[:10]
	for _, id := range ids[:10] {
		if _, err := d.Write.ExecContext(ctx, `UPDATE documents SET trashed_at = 1 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	needed, err = rescan.ProposalStillNeeded(ctx, d, 1, vars)
	if err != nil || !needed {
		t.Fatalf("eligible document beyond preview: needed=%v err=%v", needed, err)
	}
	if _, err := d.Write.ExecContext(ctx, `UPDATE documents SET trashed_at = 1 WHERE id = ?`, ids[10]); err != nil {
		t.Fatal(err)
	}
	needed, err = rescan.ProposalStillNeeded(ctx, d, 1, vars)
	if err != nil || needed {
		t.Fatalf("all stale documents trashed: needed=%v err=%v", needed, err)
	}
}

func TestProposalStillNeededRejectsMalformedVars(t *testing.T) {
	ctx := context.Background()
	d, _ := setupDB(t)
	for _, vars := range []map[string]any{
		{},
		{"kind": "ocr"},
		{"kind": "unknown", "current_version": 2},
		{"kind": "ocr", "current_version": 0},
		{"kind": "ocr", "current_version": -1},
		{"kind": "ocr", "current_version": 1.5},
		{"kind": "ocr", "current_version": "2"},
	} {
		if _, err := rescan.ProposalStillNeeded(ctx, d, 1, vars); !errors.Is(err, rescan.ErrMalformedProposalVars) {
			t.Fatalf("vars=%v: got error %v", vars, err)
		}
	}
}
