// SPDX-License-Identifier: AGPL-3.0-or-later

package jobs

// Terminal-error short-circuit: a subscriber that wraps ErrTerminal must
// take the job straight to state=dead on the first failure — no retry
// budget spent. Everything else (network errors, 5xx, transient DB blips)
// stays on the MaxAttempts retry ladder.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"

	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

type failingSubscriber struct {
	kind string
	err  error
}

func (f *failingSubscriber) Kinds() []string { return []string{f.kind} }
func (f *failingSubscriber) Handle(_ context.Context, _ pluginapi.Event) error {
	return f.err
}

func TestRunJob_ErrTerminalGoesStraightToDead(t *testing.T) {
	d := openDB(t)
	seedJobDocuments(t, d, 42)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	disp := New(d, log)
	disp.Register(&failingSubscriber{
		kind: "test-terminal",
		err:  fmt.Errorf("%w: HTTP 404", ErrTerminal),
	})
	disp.Register(&failingSubscriber{kind: "test-terminal", err: errors.New("temporary failure")})

	ctx := context.Background()
	if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		return Enqueue(ctx, tx, "test-terminal", 42, 1, `{}`)
	}); err != nil {
		t.Fatal(err)
	}

	job, err := disp.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	disp.runJob(ctx, job)

	var state string
	var attempts int
	var message string
	if err := d.Read.QueryRow(
		`SELECT state, attempts, last_error FROM jobs WHERE id = ?`, job.ID).Scan(&state, &attempts, &message); err != nil {
		t.Fatal(err)
	}
	if state != "dead" || message != ErrTerminal.Error()+": HTTP 404" {
		t.Errorf("state = %q, error = %q, want dead with the terminal failure", state, message)
	}
	if attempts != 0 {
		// runJob never bumps attempts on the terminal path — it goes
		// straight to markDead without incrementing.
		t.Errorf("attempts = %d, want 0 (no retry spent)", attempts)
	}
}

// A plain (non-terminal) error still takes the normal retry path.
// Sanity check that the short-circuit is scoped to ErrTerminal only.
func TestRunJob_RetryableErrorTakesNormalPath(t *testing.T) {
	d := openDB(t)
	seedJobDocuments(t, d, 43)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	disp := New(d, log)
	disp.Register(&failingSubscriber{
		kind: "test-retryable",
		err:  errors.New("network blip"),
	})

	ctx := context.Background()
	if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		return Enqueue(ctx, tx, "test-retryable", 43, 1, `{}`)
	}); err != nil {
		t.Fatal(err)
	}
	job, err := disp.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	disp.runJob(ctx, job)

	var state string
	var attempts int
	if err := d.Read.QueryRow(
		`SELECT state, attempts FROM jobs WHERE id = ?`, job.ID).Scan(&state, &attempts); err != nil {
		t.Fatal(err)
	}
	if state != "pending" {
		t.Errorf("state = %q, want pending (retry)", state)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
}
