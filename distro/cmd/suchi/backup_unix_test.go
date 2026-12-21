// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/backup"
	"github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/db/migrations"
)

func TestRestoreSignalCleanup(t *testing.T) {
	if name := os.Getenv("SUCHI_TEST_RESTORE_SIGNAL"); name != "" {
		sig := syscall.SIGTERM
		if name == "SIGINT" {
			sig = syscall.SIGINT
		}
		go func() {
			for {
				keys, _ := filepath.Glob(".suchi-restore-*/.decrypt-key")
				if len(keys) != 0 {
					_ = syscall.Kill(os.Getpid(), sig)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		os.Exit(runRecovery("restore", []string{"--from", "dump", "--to", "restored"}))
	}

	ctx := t.Context()
	dir, parent := t.TempDir(), t.TempDir()
	d, err := db.Open(ctx, filepath.Join(dir, "suchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.Prepare(ctx, d, slog.Default()); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, ".decrypt-key")
	if _, err := crypto.LoadOrCreateKey(key); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(parent, "dump")
	if _, err := backup.CreateFull(ctx, dir, key, source, "test"); err != nil {
		t.Fatal(err)
	}
	// A sparse tail keeps the transfer in flight until the child observes
	// the staged key. Finishing the copy would give a checksum error instead.
	if err := os.Truncate(filepath.Join(source, "credential.key"), 128<<20); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SIGINT", "SIGTERM"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRestoreSignalCleanup$")
			cmd.Dir = parent
			cmd.Env = append(os.Environ(), "SUCHI_TEST_RESTORE_SIGNAL="+name)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "context canceled") {
				t.Fatalf("restore did not cancel cleanly: %v\n%s", err, output)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 1 || entries[0].Name() != "dump" {
				t.Fatalf("unexpected staging or published files after cancellation: %v %v", entries, err)
			}
		})
	}
}
