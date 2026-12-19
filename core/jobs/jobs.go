// SPDX-License-Identifier: AGPL-3.0-or-later

// Package jobs is the durable outbox dispatcher.
//
// Every unit of asynchronous work in suchi is a row in the jobs table.
// The dispatcher polls that table, hands rows to registered subscribers,
// and updates state on success/failure. In-process nudges shorten the
// poll window; the table remains the source of truth.
//
// Handler contract:
//   - MUST be idempotent (backoff retries do not distinguish duplicates)
//   - MUST return quickly enough that ctx cancellation is honored
//   - Payload is per-kind JSON, documented alongside each subscriber
package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/db"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

// Default backoff/attempt policy. Handlers that need different values can
// PATCH next_run_at/attempts inside their own transaction; the dispatcher
// only owns the baseline.
const (
	MaxAttempts             = 5
	BaseBackoff             = 5 * time.Second
	MaxBackoff              = 30 * time.Minute
	PollInterval            = 5 * time.Second
	DoneRetention           = 7 * 24 * time.Hour
	donePruneInterval       = 24 * time.Hour
	finalizationBaseBackoff = 50 * time.Millisecond
	// Five backoffs total about 1.5s; a longer outage would stall the serial
	// dispatcher, so the row is left for boot reclamation instead.
	finalizationAttempts = 6
)

// ErrTerminal is the sentinel a Subscriber wraps around an error the
// dispatcher must NOT retry. Use with fmt.Errorf("%w: …", jobs.ErrTerminal,
// …) so the caller can still add context. Common case: an HTTP 4xx from an
// upstream — retrying a bad model name or a permission-denied request
// never turns into success, so short-circuit to dead on the first failure
// instead of burning MaxAttempts.
var ErrTerminal = errors.New("jobs: terminal error; do not retry")

// Dispatcher owns the polling loop and the subscriber registry. One per
// process. Zero value not useful; construct with New.
type Dispatcher struct {
	db      *db.DB
	log     *slog.Logger
	subs    map[string][]pluginapi.Subscriber
	nudge   chan struct{}
	stopCh  chan struct{}
	stopped sync.Once
	wg      sync.WaitGroup
}

// New builds a Dispatcher. Register subscribers before calling Run.
func New(d *db.DB, log *slog.Logger) *Dispatcher {
	return &Dispatcher{
		db:     d,
		log:    log.With("component", "jobs"),
		subs:   map[string][]pluginapi.Subscriber{},
		nudge:  make(chan struct{}, 1),
		stopCh: make(chan struct{}),
	}
}

// ReclaimOrphaned resets any dispatcher jobs left in state='running'
// from a previous process. Called once at boot, before Run — a
// process that crashed (or was SIGKILL'd) mid-handler leaves a
// running row with no worker; without this, that job orphans
// forever and the doc it belonged to sits with no OCR, no content,
// no error.
// Safe to call at boot: single-process by design, and the write pool
// pins one connection, so this and Run() never race.
//
// Returns the number of rows reset. Log at INFO as
// `jobs.boot_reclaimed` so operators see a non-zero count after a
// crash without grepping for it.
func (d *Dispatcher) ReclaimOrphaned(ctx context.Context) (int64, error) {
	var affected int64
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE jobs
			   SET state = 'pending',
			       next_run_at = ?,
			       updated_at = ?
				 WHERE state = 'running'
			`, time.Now().Unix(), time.Now().Unix())
		if err != nil {
			return err
		}
		affected, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	if affected > 0 {
		d.log.Info("jobs.boot_reclaimed",
			"count", affected,
			"reason", "prior process crashed mid-handler")
		// Persist the count so `suchi doctor` can surface it later
		// — the log line is transient; a crash-looping box benefits
		// from seeing the last boot's reap count without journalctl.
		audit.Log(ctx, d.db, d.log, audit.Event{
			Action: "jobs.reclaimed", ObjectKind: "server",
			After: map[string]any{"count": affected},
		})
	}
	return affected, nil
}

// Register wires a subscriber to every kind it declares. Safe to call
// only before Run; the registry is not lock-protected because the
// dispatcher loop reads it without a lock.
func (d *Dispatcher) Register(s pluginapi.Subscriber) {
	for _, k := range s.Kinds() {
		d.subs[k] = append(d.subs[k], s)
	}
}

// Enqueue inserts a job row inside tx. Caller controls the transaction
// so the doc row and its post-ingest job land in the same commit — the
// entire point of a durable outbox.
func Enqueue(ctx context.Context, tx *sql.Tx, kind string, docID, systemID int64, payload string) error {
	if docID < 0 || systemID < 0 || (docID > 0 && systemID == 0) {
		return fmt.Errorf("enqueue %s: invalid document/system ownership", kind)
	}
	if payload == "" {
		payload = "{}"
	}
	now := time.Now().Unix()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO jobs(kind, doc_id, system_id, payload, state, next_run_at, created_at, updated_at)
		SELECT ?, ?, ?, ?, 'pending', ?, ?, ?
		WHERE ? = 0 OR EXISTS (SELECT 1 FROM documents WHERE id = ? AND system_id = ?)
	`, kind, nullInt64(docID), nullInt64(systemID), payload, now, now, now, docID, docID, systemID)
	if err != nil {
		return err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if inserted != 1 {
		return fmt.Errorf("enqueue %s: document unavailable in system", kind)
	}
	return nil
}

// Nudge asks the dispatcher to poll immediately instead of waiting for
// the next tick. Non-blocking; multiple nudges coalesce.
func (d *Dispatcher) Nudge() {
	select {
	case d.nudge <- struct{}{}:
	default:
	}
}

// Run blocks until ctx is done or Stop is called.
func (d *Dispatcher) Run(ctx context.Context) {
	d.wg.Add(1)
	defer d.wg.Done()

	t := time.NewTicker(PollInterval)
	defer t.Stop()

	nextPrune := time.Time{}

	d.log.Info("jobs.dispatcher.start", "kinds", d.kindList())
	for {
		select {
		case <-ctx.Done():
			d.log.Info("jobs.dispatcher.stop", "reason", "context")
			return
		case <-d.stopCh:
			d.log.Info("jobs.dispatcher.stop", "reason", "stop")
			return
		default:
		}

		now := time.Now()
		if !now.Before(nextPrune) {
			pruned, err := d.pruneDone(ctx, now)
			if err != nil && !errors.Is(err, context.Canceled) {
				d.log.Warn("jobs.done_prune_failed", "err", err.Error())
			} else if pruned > 0 {
				d.log.Info("jobs.done_pruned", "count", pruned)
			}
			nextPrune = now.Add(donePruneInterval)
		}

		job, err := d.claim(ctx)
		if err == nil {
			d.runJob(ctx, job)
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, context.Canceled) {
			d.log.Error("jobs.poll.error", "err", err.Error())
		}

		// Polling is only an idle fallback; queued and follow-up work runs now.
		select {
		case <-ctx.Done():
		case <-d.stopCh:
		case <-t.C:
		case <-d.nudge:
		}
	}
}

// pruneDone removes successful jobs strictly older than the retention
// boundary. Rows exactly seven days old remain observable.
func (d *Dispatcher) pruneDone(ctx context.Context, now time.Time) (int64, error) {
	var pruned int64
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			`DELETE FROM jobs WHERE state = 'done' AND updated_at < ?`,
			now.Add(-DoneRetention).Unix(),
		)
		if err != nil {
			return err
		}
		pruned, err = result.RowsAffected()
		return err
	})
	return pruned, err
}

// Stop signals the loop to exit and waits for it. Safe to call multiple
// times.
func (d *Dispatcher) Stop() {
	d.stopped.Do(func() { close(d.stopCh) })
	d.wg.Wait()
}

func (d *Dispatcher) kindList() []string {
	out := make([]string, 0, len(d.subs))
	for k := range d.subs {
		out = append(out, k)
	}
	return out
}

type row struct {
	ID       int64
	Kind     string
	DocID    sql.NullInt64
	SystemID sql.NullInt64
	Payload  string
	Attempts int
}

// Claim only the job the serial worker can start now. A pause committed
// during its handler must apply to the very next claim, including retries.
// The two document kinds are owned by postingest, which imports jobs.
func (d *Dispatcher) claim(ctx context.Context) (row, error) {
	var r row
	err := d.db.WriteTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			UPDATE jobs
			   SET state = 'running', updated_at = unixepoch()
			 WHERE id = (
			     SELECT id FROM jobs INDEXED BY jobs_ready
			      WHERE state = 'pending' AND next_run_at <= unixepoch()
			        AND (kind NOT IN ('post-ingest', 'post-classify') OR NOT EXISTS (
			            SELECT 1 FROM jd_systems
			            WHERE id = jobs.system_id AND processing_paused
			        ))
			      ORDER BY next_run_at, id
			      LIMIT 1
			 )
			RETURNING id, kind, doc_id, system_id, payload, attempts
		`).Scan(&r.ID, &r.Kind, &r.DocID, &r.SystemID, &r.Payload, &r.Attempts)
	})
	return r, err
}

func (d *Dispatcher) runJob(ctx context.Context, r row) {
	subs := d.subs[r.Kind]
	if len(subs) == 0 {
		// Unknown kind is a dead-letter — surface it, do not silently drop.
		d.markDead(ctx, r, "no subscriber registered for kind "+r.Kind)
		d.log.Warn("jobs.no_subscriber", "job_id", r.ID, "kind", r.Kind)
		return
	}
	e := pluginapi.Event{
		Kind:     r.Kind,
		DocID:    r.DocID.Int64,
		SystemID: r.SystemID.Int64,
		Time:     time.Now(),
	}
	// Payload parsing is per-subscriber; we hand it the raw string via
	// a documented convention (event.Payload["raw"]) so this file stays
	// out of the JSON business.
	e.Payload = map[string]any{"raw": r.Payload}

	var failure error
	for _, s := range subs {
		err := ctx.Err()
		if err == nil {
			err = s.Handle(ctx, e)
		}
		if err == nil {
			continue
		}
		// Only interruption by the dispatcher context is free. A subscriber's
		// own timeout or an earlier failure still counts against the budget.
		if errors.Is(err, ctx.Err()) && !errors.Is(err, ErrTerminal) {
			if failure == nil {
				d.markInterrupted(ctx, r)
				return
			}
			break
		}
		// A later subscriber cannot make a terminal failure retryable.
		if !errors.Is(failure, ErrTerminal) {
			failure = err
		}
		d.log.Error("jobs.handler.error",
			"job_id", r.ID, "kind", r.Kind, "attempts", r.Attempts+1, "err", err.Error())
	}
	switch {
	case failure == nil:
		d.markDone(ctx, r)
	case errors.Is(failure, ErrTerminal), r.Attempts+1 >= MaxAttempts:
		d.markDead(ctx, r, failure.Error())
	default:
		d.markRetry(ctx, r, r.Attempts+1, failure.Error())
	}
}

// Keep the original due time, retry count and any prior failure for restart.
func (d *Dispatcher) markInterrupted(ctx context.Context, r row) {
	d.finalize(ctx, r, "pending", "jobs.mark_interrupted.failed", func(ctx context.Context) error {
		_, err := d.db.ExecWrite(ctx, `
			UPDATE jobs SET state='pending', updated_at=unixepoch() WHERE id=?
		`, r.ID)
		return err
	})
}

func (d *Dispatcher) markDone(ctx context.Context, r row) {
	d.finalize(ctx, r, "done", "jobs.mark_done.failed", func(ctx context.Context) error {
		_, err := d.db.ExecWrite(ctx, `
			UPDATE jobs SET state='done', last_error=NULL, updated_at=unixepoch() WHERE id=?
		`, r.ID)
		return err
	})
}

func (d *Dispatcher) markRetry(ctx context.Context, r row, attempts int, msg string) {
	backoff := min(time.Duration(math.Pow(2, float64(attempts-1)))*BaseBackoff, MaxBackoff)
	next := time.Now().Add(backoff).Unix()
	d.finalize(ctx, r, "pending", "jobs.mark_retry.failed", func(ctx context.Context) error {
		_, err := d.db.ExecWrite(ctx, `
			UPDATE jobs
			   SET state='pending', attempts=?, next_run_at=?, last_error=?, updated_at=unixepoch()
			 WHERE id=?
		`, attempts, next, msg, r.ID)
		return err
	})
}

func (d *Dispatcher) markDead(ctx context.Context, r row, msg string) {
	if !d.finalize(ctx, r, "dead", "jobs.mark_dead.failed", func(ctx context.Context) error {
		_, err := d.db.ExecWrite(ctx, `
			UPDATE jobs SET state='dead', last_error=?, updated_at=unixepoch() WHERE id=?
		`, msg, r.ID)
		return err
	}) {
		return
	}

	// Audit: operator-actionable signal that E-track SIEM exports
	// consume via audit_events. Truncate the error to keep the row
	// bounded — SIEMs choke on multi-KB fields. The full string
	// stays in jobs.last_error.
	truncated := msg
	if len(truncated) > 512 {
		truncated = truncated[:512] + "…(truncated)"
	}
	after := map[string]any{
		"job_id":   r.ID,
		"kind":     r.Kind,
		"attempts": r.Attempts,
		"error":    truncated,
	}
	if r.DocID.Valid {
		after["doc_id"] = r.DocID.Int64
	}
	// The dead state is already durable, so record it even during shutdown.
	audit.Log(context.WithoutCancel(ctx), d.db, d.log, audit.Event{
		SystemID: r.SystemID.Int64,
		Action:   "job.dead", ObjectKind: "job", ObjectID: r.ID,
		After: after,
	})
}

// finalize keeps ownership of a completed handler invocation until its state
// transition is durable, retrying at most finalizationAttempts times. The first
// write ignores cancellation so a handler finishing during graceful shutdown
// still persists its result. On shutdown or after the last attempt it gives up
// and leaves the row running: boot ReclaimOrphaned returns it to pending and
// the handler replays after restart. It never reruns the subscriber itself.
func (d *Dispatcher) finalize(ctx context.Context, r row, state, failureMessage string, write func(context.Context) error) bool {
	writeCtx := context.WithoutCancel(ctx)
	backoff := finalizationBaseBackoff
	for attempt := 1; ; attempt++ {
		err := write(writeCtx)
		if err == nil {
			return true
		}
		d.log.Error(failureMessage,
			"job_id", r.ID, "kind", r.Kind, "attempt", attempt, "err", err.Error())
		if attempt >= finalizationAttempts {
			d.abandonFinalization(r, state, "retries exhausted")
			return false
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			d.abandonFinalization(r, state, "context")
			return false
		case <-d.stopCh:
			timer.Stop()
			d.abandonFinalization(r, state, "stop")
			return false
		case <-timer.C:
		}
		backoff *= 2
		writeCtx = ctx
	}
}

func (d *Dispatcher) abandonFinalization(r row, state, reason string) {
	d.log.Warn("jobs.finalize.abandoned",
		"job_id", r.ID, "kind", r.Kind, "intended_state", state, "reason", reason,
		"recovery", "left running; boot reclamation replays the handler")
}

func nullInt64(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}
