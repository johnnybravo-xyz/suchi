// SPDX-License-Identifier: AGPL-3.0-or-later

package jobs

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"testing"
	"time"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

type dispatchSubscriber struct {
	handle func(context.Context, pluginapi.Event) error
}

func (s dispatchSubscriber) Kinds() []string { return []string{"test-dispatch"} }
func (s dispatchSubscriber) Handle(ctx context.Context, event pluginapi.Event) error {
	return s.handle(ctx, event)
}

func TestRunDrainsReadyJobsBeforeWaiting(t *testing.T) {
	for _, test := range []struct {
		name     string
		initial  int
		expected int
	}{
		{name: "backlog", initial: 17, expected: 17},
		{name: "subscriber enqueues next stage", initial: 1, expected: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := openDB(t)
			docIDs := []int64{99}
			for id := 1; id <= test.expected; id++ {
				docIDs = append(docIDs, int64(id))
			}
			seedJobDocuments(t, d, docIDs...)
			ctx := t.Context()
			if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
				for id := 1; id <= test.initial; id++ {
					if err := Enqueue(ctx, tx, "test-dispatch", int64(id), 1, "{}"); err != nil {
						return err
					}
				}
				_, err := tx.ExecContext(ctx, `
					INSERT INTO jobs(kind, doc_id, system_id, payload, state, next_run_at, created_at, updated_at)
					VALUES ('test-dispatch', 99, 1, '{}', 'pending', unixepoch() + 3600, 0, 0)`)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			handled := make(chan int64, test.expected+1)
			disp := New(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
			disp.Register(dispatchSubscriber{handle: func(ctx context.Context, event pluginapi.Event) error {
				if test.initial == 1 && event.DocID < int64(test.expected) {
					if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
						return Enqueue(ctx, tx, "test-dispatch", event.DocID+1, 1, "{}")
					}); err != nil {
						return err
					}
				}
				handled <- event.DocID
				return nil
			}})
			go disp.Run(ctx)
			t.Cleanup(disp.Stop)

			deadline := time.NewTimer(2 * time.Second)
			defer deadline.Stop()
			seen := make(map[int64]bool, test.expected)
			for len(seen) < test.expected {
				select {
				case id := <-handled:
					if id == 99 {
						t.Fatal("future job ran before next_run_at")
					}
					if seen[id] {
						t.Fatalf("job %d ran twice", id)
					}
					seen[id] = true
				case <-deadline.C:
					t.Fatalf("processed %d/%d ready jobs before polling delay", len(seen), test.expected)
				}
			}
			disp.Stop()

			var done, pending int
			if err := d.Read.QueryRowContext(ctx,
				`SELECT COUNT(*) FILTER (WHERE state = 'done'), COUNT(*) FILTER (WHERE state = 'pending') FROM jobs`).Scan(&done, &pending); err != nil {
				t.Fatal(err)
			}
			if done != test.expected || pending != 1 {
				t.Fatalf("done=%d pending=%d, want %d and one future job", done, pending, test.expected)
			}
		})
	}
}

func TestProcessingPauseTakesEffectOnNextClaim(t *testing.T) {
	d := openDB(t)
	seedJobDocuments(t, d, 1, 2, 3)
	ctx := t.Context()
	if _, err := d.ExecWrite(ctx, `
		INSERT INTO jd_systems(id,code,name,taxonomy,created_at,updated_at) VALUES (2,'S02','Other','jd',0,0);
		INSERT INTO jobs(id,kind,doc_id,system_id,next_run_at,attempts,created_at,updated_at) VALUES
			(1,'post-ingest',1,1,1,0,0,0),
			(2,'post-classify',2,1,2,2,0,0),
			(3,'post-ingest',3,1,3,0,0,0),
			(4,'approval:advance',1,1,4,0,0,0),
			(5,'render',1,1,5,0,0,0),
			(6,'post-ingest',NULL,2,6,0,0,0),
			(7,'approval:timeout-sweep',NULL,NULL,7,0,0,0),
			(8,'post-ingest',1,1,unixepoch()+3600,1,0,0)`); err != nil {
		t.Fatal(err)
	}
	disp := New(d, slog.New(slog.DiscardHandler))
	claim := func(id int64) row {
		t.Helper()
		job, err := disp.claim(ctx)
		if err != nil || job.ID != id {
			t.Fatalf("claim: id=%d err=%v, want %d", job.ID, err, id)
		}
		return job
	}
	running := claim(1)
	if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE jd_systems SET processing_paused=1 WHERE id=1`); err != nil {
			return err
		}
		return Enqueue(ctx, tx, "post-classify", 1, 1, "{}")
	}); err != nil {
		t.Fatal(err)
	}
	disp.markDone(ctx, running)
	for _, id := range []int64{4, 5, 6, 7} {
		disp.markDone(ctx, claim(id))
	}
	// A fresh dispatcher must honor the same pause without loading any state.
	disp = New(d, slog.New(slog.DiscardHandler))
	if job, err := disp.claim(ctx); err != sql.ErrNoRows {
		t.Fatalf("while paused: claimed %+v, err=%v", job, err)
	}
	if _, err := d.ExecWrite(ctx, `UPDATE jd_systems SET processing_paused=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	retry := claim(2)
	if retry.Attempts != 2 {
		t.Fatalf("retry attempts=%d, want 2", retry.Attempts)
	}
	disp.markDone(ctx, retry)
	disp.markDone(ctx, claim(3))
	disp.markDone(ctx, claim(9))
	if job, err := disp.claim(ctx); err != sql.ErrNoRows {
		t.Fatalf("before retry deadline: claimed %+v, err=%v", job, err)
	}
}

func TestDoneRetentionBoundaryAndStartupPrune(t *testing.T) {
	d := openDB(t)
	now := time.Unix(2_000_000_000, 0)
	if _, err := d.ExecWrite(t.Context(), `
		INSERT INTO jobs(id,kind,state,next_run_at,created_at,updated_at) VALUES
			(1,'retention','done',0,1,?),
			(2,'retention','done',0,1,?),
			(3,'retention','done',0,1,?),
			(4,'retention','pending',0,1,1)`,
		now.Add(-DoneRetention-time.Second).Unix(),
		now.Add(-DoneRetention).Unix(),
		now.Add(-DoneRetention+time.Second).Unix(),
	); err != nil {
		t.Fatal(err)
	}
	disp := New(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pruned, err := disp.pruneDone(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	if pruned != 1 {
		t.Fatalf("pruned=%d, want only the job older than seven days", pruned)
	}
	var ids string
	if err := d.Read.QueryRowContext(t.Context(), `
		SELECT group_concat(id, ',')
		FROM (SELECT id FROM jobs ORDER BY id)`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if ids != "2,3,4" {
		t.Fatalf("retained job ids=%q, want boundary, recent, and pending jobs", ids)
	}

	if _, err := d.ExecWrite(t.Context(), `
		INSERT INTO jobs(id,kind,state,next_run_at,created_at,updated_at)
		VALUES(5,'retention','done',0,1,unixepoch()-691200)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	go disp.Run(ctx)
	t.Cleanup(disp.Stop)
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		var count int
		if err := d.Read.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE id=5`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("dispatcher did not prune old done job at startup")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	disp.Stop()
}
