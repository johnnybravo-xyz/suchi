// SPDX-License-Identifier: AGPL-3.0-or-later

package rescan_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/db"
	migrations "github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/jd"
	"github.com/johnnybravo-xyz/suchi/core/rescan"
)

// setupDB spins up a fresh sqlite with every migration + an admin
// user + the JD tree seeded so `documents.jd_category_id` FK
// insertions pass. Local to the rescan test package — small enough
// to duplicate rather than reach across a shared helper.
func setupDB(t testing.TB) (*db.DB, int64) {
	t.Helper()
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
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if err := db.Migrate(ctx, d, migs, log); err != nil {
		t.Fatal(err)
	}
	if err := jd.ApplyPreset(ctx, d, log, "household", jd.ApplyPresetOpts{SystemID: 1}); err != nil {
		t.Fatal(err)
	}
	// One admin user so documents.owner_id FK is satisfied.
	var ownerID int64
	err = d.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO users(email, display_name, role, password_hash, created_at, updated_at)
			VALUES ('admin@example.com', 'Admin', 'admin', 'x', 0, 0)`)
		if err != nil {
			return err
		}
		ownerID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return d, ownerID
}

func seedDoc(t testing.TB, ctx context.Context, d *db.DB, ownerID int64, sha string, ocrVer int) int64 {
	t.Helper()
	inbox, _ := jd.InboxCategoryID(ctx, d, 1)
	var id int64
	err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO documents(system_id, owner_id, original_blob, original_size, title,
			                      jd_category_id, added_at, created_at, updated_at,
			                      pipeline_version_ocr, pipeline_version_llm, pipeline_version_content)
			VALUES (1, ?, ?, 0, ?, ?, 0, 0, 0, ?, 0, 0)`,
			ownerID, sha, sha, inbox, ocrVer)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func seedDocs(t testing.TB, ctx context.Context, d *db.DB, ownerID int64, prefix string, count int) []int64 {
	t.Helper()
	inbox, _ := jd.InboxCategoryID(ctx, d, 1)
	ids := make([]int64, 0, count)
	err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO documents(system_id, owner_id, original_blob, original_size, title,
			                      jd_category_id, added_at, created_at, updated_at,
			                      pipeline_version_ocr, pipeline_version_llm, pipeline_version_content)
			VALUES (1, ?, ?, 0, ?, ?, 0, 0, 0, 0, 0, 0)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := range count {
			sha := fmt.Sprintf("%s-%05d", prefix, i)
			result, err := stmt.ExecContext(ctx, ownerID, sha, sha, inbox)
			if err != nil {
				return err
			}
			id, err := result.LastInsertId()
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestOptions_Validate(t *testing.T) {
	cases := []struct {
		stale   string
		wantErr bool
	}{
		{"", false},
		{"ocr", false},
		{"llm", false},
		{"content", false},
		{"garbage", true},
	}
	for _, c := range cases {
		err := (rescan.Options{SystemID: 1, Stale: c.stale}).Validate()
		if (err != nil) != c.wantErr {
			t.Errorf("Stale=%q: err=%v wantErr=%v", c.stale, err, c.wantErr)
		}
	}
}

func TestVisionRequiresExplicitUnlockedInputs(t *testing.T) {
	ctx := t.Context()
	d, owner := setupDB(t)
	id := seedDoc(t, ctx, d, owner, "scan", 0)
	if _, err := d.ExecWrite(ctx, `UPDATE documents SET mime_type='application/pdf', encryption_state='encrypted' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	opts := rescan.Options{SystemID: 1, IDs: []int64{id}, OCREngine: "vision", VisionTarget: "selected"}
	if n, err := rescan.Enqueue(ctx, d, opts); !errors.Is(err, rescan.ErrUnsupportedVisionInput) || n != 0 {
		t.Fatalf("locked vision enqueue=%d err=%v", n, err)
	}
	for _, invalid := range []rescan.Options{
		{SystemID: 1, OCREngine: "vision", VisionTarget: "selected"},
		{SystemID: 1, IDs: []int64{id}, OCREngine: "vision"},
		{SystemID: 1, IDs: []int64{id}, OCREngine: "unknown"},
		{SystemID: 1, IDs: []int64{id}, OCREngine: "vision", VisionTarget: "selected", OCRLanguages: []string{"eng"}},
	} {
		if err := invalid.Validate(); err == nil {
			t.Errorf("accepted invalid override: %+v", invalid)
		}
	}
}

func TestCountStale_UnknownKind(t *testing.T) {
	ctx := context.Background()
	d, _ := setupDB(t)
	if _, err := rescan.CountStale(ctx, d, 1, "not-a-kind", 1); err == nil {
		t.Fatal("expected error for unknown kind")
	}
}

func TestCountStale_MatchesLagBehindCurrent(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	// Three docs: one at v0 (stale), one at v1 (stale), one at v2 (current).
	seedDoc(t, ctx, d, owner, "sha-a", 0)
	seedDoc(t, ctx, d, owner, "sha-b", 1)
	seedDoc(t, ctx, d, owner, "sha-c", 2)

	got, err := rescan.CountStale(ctx, d, 1, "ocr", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got != 2 {
		t.Fatalf("CountStale ocr@v2: got %d want 2", got)
	}
	// Bumped to v3 — now all three are stale.
	got, err = rescan.CountStale(ctx, d, 1, "ocr", 3)
	if err != nil {
		t.Fatal(err)
	}
	if got != 3 {
		t.Fatalf("CountStale ocr@v3: got %d want 3", got)
	}
}

func TestCountProposalStale_LLMExcludesNeverProcessed(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	seedDoc(t, ctx, d, owner, "sha-never", 0)
	older := seedDoc(t, ctx, d, owner, "sha-older", 0)
	current := seedDoc(t, ctx, d, owner, "sha-current", 0)
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET pipeline_version_llm = 1 WHERE id = ?`, older); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET pipeline_version_llm = 2 WHERE id = ?`, current); err != nil {
		t.Fatal(err)
	}

	got, err := rescan.CountProposalStale(ctx, d, 1, "llm", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("LLM proposal stale count = %d, want only prior successful version", got)
	}
	if _, err := d.Write.ExecContext(ctx, `UPDATE documents SET pipeline_version_llm = 2 WHERE id = ?`, older); err != nil {
		t.Fatal(err)
	}
	needed, err := rescan.ProposalStillNeeded(ctx, d, 1, map[string]any{"kind": "llm", "current_version": 2})
	if err != nil || needed {
		t.Fatalf("only unclassified and current documents: needed=%v err=%v", needed, err)
	}
}

func TestCountProposalStale_ExcludesDocumentsAlreadyNeedingProcessing(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	queued := seedDoc(t, ctx, d, owner, "sha-queued", 0)
	running := seedDoc(t, ctx, d, owner, "sha-running", 0)
	failed := seedDoc(t, ctx, d, owner, "sha-failed", 0)
	stale := seedDoc(t, ctx, d, owner, "sha-stale", 0)

	for _, job := range []struct {
		docID int64
		state string
	}{{queued, "pending"}, {running, "running"}, {failed, "dead"}} {
		if _, err := d.Write.ExecContext(ctx, `
			INSERT INTO jobs(system_id, kind, doc_id, state, next_run_at, created_at, updated_at)
			VALUES (1, 'post-ingest', ?, ?, 0, 0, 0)
		`, job.docID, job.state); err != nil {
			t.Fatal(err)
		}
	}

	got, err := rescan.CountProposalStale(ctx, d, 1, "ocr", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("proposal stale count = %d, want 1", got)
	}

	run := approvals.Run{SystemID: 1, Vars: map[string]any{"kind": "ocr", "current_version": 1}}
	h := rescan.NewHandler(d)
	for _, want := range []int{1, 0} {
		result, err := h.Handle(ctx, run, approvals.State{}, "")
		if err != nil || result.Event != "success" || result.Vars["enqueued"] != want {
			t.Fatalf("handler result=%+v err=%v, want %d newly queued", result, err, want)
		}
	}
	var count int
	if err := d.Read.QueryRow(`SELECT COUNT(*) FROM jobs WHERE doc_id=? AND state='pending'`, stale).Scan(&count); err != nil || count != 1 {
		t.Fatalf("pending jobs for stale document=%d err=%v, want 1", count, err)
	}
}

func TestCountProposalStale_ExcludesEncryptedDocuments(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	encrypted := seedDoc(t, ctx, d, owner, "sha-encrypted", 0)
	seedDoc(t, ctx, d, owner, "sha-runnable", 0)
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET encryption_state = 'encrypted' WHERE id = ?`, encrypted); err != nil {
		t.Fatal(err)
	}

	got, err := rescan.CountProposalStale(ctx, d, 1, "ocr", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Fatalf("proposal stale count = %d, want only the runnable document", got)
	}
	// Explicit stale queries retain their broad diagnostic behavior.
	got, err = rescan.CountStale(ctx, d, 1, "ocr", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 2 {
		t.Fatalf("explicit stale count = %d, want both documents", got)
	}
}

func TestEnqueue_StaleOCR(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	seedDoc(t, ctx, d, owner, "sha-a", 0)
	seedDoc(t, ctx, d, owner, "sha-b", 1)
	seedDoc(t, ctx, d, owner, "sha-c", 2) // current — should NOT enqueue

	n, err := rescan.Enqueue(ctx, d, rescan.Options{SystemID: 1, Stale: "ocr", OCRVersion: 2})
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("Enqueue: got %d jobs, want 2", n)
	}

	// The two enqueued docs land as post-ingest jobs.
	var jobCount int
	err = d.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE kind = 'post-ingest'`).Scan(&jobCount)
	if err != nil {
		t.Fatal(err)
	}
	if jobCount != 2 {
		t.Fatalf("jobs table: got %d rows, want 2", jobCount)
	}
}

func TestEnqueueSelectedCountsOnlyCommittedBatches(t *testing.T) {
	ctx := t.Context()
	d, owner := setupDB(t)
	ids := seedDocs(t, ctx, d, owner, "batch", 202)
	opts := rescan.Options{SystemID: 1}
	picks, err := rescan.Select(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	// The second batch must roll back even its valid first row.
	if _, err := d.ExecWrite(ctx, `DELETE FROM documents WHERE id=?`, ids[201]); err != nil {
		t.Fatal(err)
	}
	n, err := rescan.EnqueueSelected(ctx, d, opts, picks)
	if err == nil || n != 200 {
		t.Fatalf("committed %d jobs, err=%v; want 200 and a batch failure", n, err)
	}
	var count int
	if err := d.Read.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind='post-ingest'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != n {
		t.Fatalf("reported %d committed jobs but stored %d", n, count)
	}
}

func TestEnqueue_SampleCap(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	for i := 0; i < 10; i++ {
		seedDoc(t, ctx, d, owner, "sha-"+string(rune('a'+i)), 0)
	}
	n, err := rescan.Enqueue(ctx, d, rescan.Options{SystemID: 1, Stale: "ocr", OCRVersion: 1, SampleSize: 3})
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("SampleSize=3 with 10 stale docs: got %d, want 3", n)
	}
}

func TestSelect_SampleUsesBoundedReservoir(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	const corpusSize = 5000
	ids := seedDocs(t, ctx, d, owner, "large", corpusSize)

	// Leave a large eligible set after applying both stale and live-document filters.
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET pipeline_version_ocr = 1 WHERE id % 4 = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET trashed_at = 1 WHERE id % 7 = 0`); err != nil {
		t.Fatal(err)
	}

	const sampleSize = 37
	got, err := rescan.Select(ctx, d, rescan.Options{SystemID: 1, Stale: "ocr", OCRVersion: 1, SampleSize: sampleSize})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != sampleSize {
		t.Fatalf("sample length = %d, want %d", len(got), sampleSize)
	}
	// The old materialize-then-truncate path retained capacity for the corpus.
	if cap(got) >= corpusSize/10 {
		t.Fatalf("sample capacity = %d, want memory proportional to sample size", cap(got))
	}

	seen := make(map[int64]struct{}, sampleSize)
	sorted := true
	for i, row := range got {
		if row.ID%4 == 0 || row.ID%7 == 0 {
			t.Fatalf("sampled ineligible document %d", row.ID)
		}
		if _, exists := seen[row.ID]; exists {
			t.Fatalf("sampled document %d twice", row.ID)
		}
		seen[row.ID] = struct{}{}
		if i > 0 && got[i-1].ID > row.ID {
			sorted = false
		}
	}
	if sorted {
		t.Fatal("sample remained in query order")
	}
	if got[0].ID < ids[0] || got[0].ID > ids[len(ids)-1] {
		t.Fatalf("sampled document %d outside corpus", got[0].ID)
	}
}

func TestSelect_SampleAtOrAboveMatchesReturnsAll(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	ids := seedDocs(t, ctx, d, owner, "small", 3)

	for _, sampleSize := range []int{3, 1_000_000} {
		got, err := rescan.Select(ctx, d, rescan.Options{SystemID: 1, SampleSize: sampleSize})
		if err != nil {
			t.Fatalf("sample %d: %v", sampleSize, err)
		}
		if len(got) != len(ids) {
			t.Fatalf("sample %d returned %d rows, want %d", sampleSize, len(got), len(ids))
		}
		for i := range ids {
			if got[i].ID != ids[i] {
				t.Fatalf("sample %d row %d = %d, want %d", sampleSize, i, got[i].ID, ids[i])
			}
		}
	}
}

func BenchmarkSelect_SampleLargeCorpus(b *testing.B) {
	ctx := context.Background()
	d, owner := setupDB(b)
	seedDocs(b, ctx, d, owner, "benchmark", 10_000)

	for _, tc := range []struct {
		name       string
		sampleSize int
		want       int
	}{
		{name: "all", want: 10_000},
		{name: "sample-37", sampleSize: 37, want: 37},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				got, err := rescan.Select(ctx, d, rescan.Options{SystemID: 1, SampleSize: tc.sampleSize})
				if err != nil {
					b.Fatal(err)
				}
				if len(got) != tc.want {
					b.Fatalf("got %d rows, want %d", len(got), tc.want)
				}
			}
		})
	}
}

func TestEnqueue_MinimumPipelineVersion(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	never := seedDoc(t, ctx, d, owner, "sha-never", 0)
	older := seedDoc(t, ctx, d, owner, "sha-older", 0)
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET pipeline_version_llm = 1 WHERE id = ?`, older); err != nil {
		t.Fatal(err)
	}

	n, err := rescan.Enqueue(ctx, d, rescan.Options{SystemID: 1, Stale: "llm", LLMVersion: 2, MinimumVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("minimum-version enqueue = %d, want 1", n)
	}
	var docID int64
	if err := d.Read.QueryRowContext(ctx,
		`SELECT doc_id FROM jobs WHERE kind = 'post-ingest'`).Scan(&docID); err != nil {
		t.Fatal(err)
	}
	if docID == never || docID != older {
		t.Fatalf("enqueued doc %d, want prior successful doc %d", docID, older)
	}
}

func TestEnqueue_NoMatches(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	seedDoc(t, ctx, d, owner, "sha-a", 5) // ahead of the passed version
	n, err := rescan.Enqueue(ctx, d, rescan.Options{SystemID: 1, Stale: "ocr", OCRVersion: 5})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("no-op case: got %d jobs, want 0", n)
	}
}

func TestRescanSelectionAndWriterRemainSystemBound(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	first := seedDoc(t, ctx, d, owner, "first-stale", 0)
	if _, err := d.Write.ExecContext(ctx, `
		UPDATE jd_systems SET code='S01' WHERE id=1;
		INSERT INTO jd_systems(id,code,name,taxonomy,created_at,updated_at) VALUES (2,'S02','Second','jd',0,0);
		INSERT INTO jd_areas(system_id,code_start,code_end,name,position) VALUES (2,40,49,'System',0);
		INSERT INTO jd_categories(id,system_id,area_start,code,name,system) VALUES (900,2,40,49,'Inbox',1);
		INSERT INTO documents(id,system_id,owner_id,original_blob,original_size,title,jd_category_id,pipeline_version_ocr,created_at,updated_at)
		VALUES (900,2,?,'second-current',1,'Second',900,2,0,0);
	`, owner); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		systemID int64
		want     int
	}{{1, 1}, {2, 0}} {
		got, err := rescan.CountProposalStale(ctx, d, tc.systemID, "ocr", 2)
		if err != nil || got != tc.want {
			t.Fatalf("system=%d count=%d err=%v", tc.systemID, got, err)
		}
	}
	for _, systemID := range []int64{0, -1} {
		if _, err := rescan.Select(ctx, d, rescan.Options{SystemID: systemID}); err == nil {
			t.Fatalf("accepted system %d", systemID)
		}
	}
	rollback := fmt.Errorf("intentional rollback")
	err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		count, err := rescan.EnqueueInTx(ctx, tx, rescan.Options{SystemID: 1, IDs: []int64{first, 900}})
		if err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("cross-system selection count=%d", count)
		}
		return rollback
	})
	if err != rollback {
		t.Fatalf("rollback error=%v", err)
	}
	var count int
	if err := d.Read.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind='post-ingest'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("rolled-back rescan left queued jobs")
	}
	if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := rescan.EnqueueInTx(ctx, tx, rescan.Options{SystemID: 2, IDs: []int64{first, 900}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var systemID, docID int64
	if err := d.Read.QueryRow(`SELECT system_id,doc_id FROM jobs WHERE kind='post-ingest'`).Scan(&systemID, &docID); err != nil {
		t.Fatal(err)
	}
	if systemID != 2 || docID != 900 {
		t.Fatalf("enqueued system=%d doc=%d", systemID, docID)
	}
}

func TestHandler_EnqueuesOnlyRunnableDocuments(t *testing.T) {
	ctx := context.Background()
	d, owner := setupDB(t)
	encrypted := seedDoc(t, ctx, d, owner, "sha-encrypted", 0)
	runnable := seedDoc(t, ctx, d, owner, "sha-runnable", 0)
	current := seedDoc(t, ctx, d, owner, "sha-current", 1)
	if _, err := d.Write.ExecContext(ctx,
		`UPDATE documents SET encryption_state = 'encrypted' WHERE id = ?`, encrypted); err != nil {
		t.Fatal(err)
	}

	h := rescan.NewHandler(d)
	result, err := h.Handle(ctx,
		approvals.Run{SystemID: 1, Vars: map[string]any{"kind": "ocr", "current_version": 1}},
		approvals.State{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Event != "success" || result.Vars["enqueued"] != 1 {
		t.Fatalf("handler result = %#v, want one enqueued document", result)
	}
	var docID int64
	if err := d.Read.QueryRowContext(ctx,
		`SELECT doc_id FROM jobs WHERE kind = 'post-ingest'`).Scan(&docID); err != nil {
		t.Fatal(err)
	}
	if docID != runnable {
		t.Fatalf("enqueued doc %d, want runnable doc %d", docID, runnable)
	}
	var currentJobs int
	if err := d.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE kind = 'post-ingest' AND doc_id = ?`, current).Scan(&currentJobs); err != nil {
		t.Fatal(err)
	}
	if currentJobs != 0 {
		t.Fatalf("handler enqueued %d jobs for a document already at the proposal revision", currentJobs)
	}
}
