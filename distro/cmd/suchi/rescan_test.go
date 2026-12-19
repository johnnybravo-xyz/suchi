// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"flag"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/db/migrations"
)

func TestRescanRejectsMissingOrInvalidSelection(t *testing.T) {
	t.Setenv("SUCHI_CONFIG", filepath.Join(t.TempDir(), "missing.toml"))
	for _, args := range [][]string{
		nil, {"--yes"}, {"--system", "S02", "--estimate"}, {"--only-failed=false"},
		{"--all", "--sample=1"}, {"--stale", "invalid"}, {"--tag", "tax", "extra"},
		{"--sample=0", "--only-failed"}, {"--sample=-2"}, {"--jd=0", "--only-no-ocr"},
		{"--tag=", "--sample=1"}, {"--correspondent= "}, {"--system=", "--all"},
		{"--older-than=0s", "--only-failed"}, {"--newer-than=-1h", "--sample=2"},
	} {
		if code := runRescan(args); code != 2 {
			t.Errorf("rescan %q: exit=%d, want usage error before opening archive", args, code)
		}
	}
}

func TestRescanCommand(t *testing.T) {
	if os.Getenv("SUCHI_RESCAN_HELPER") == "1" {
		os.Exit(runRescan(flag.Args()))
	}
	root := t.TempDir()
	open := func() *db.DB {
		t.Helper()
		d, err := db.Open(t.Context(), filepath.Join(root, "suchi.db"))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	run := func(want int, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestRescanCommand$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "SUCHI_RESCAN_HELPER=1", "DATA_DIR="+root, "SUCHI_CONFIG=", "PUBLIC_URL=http://127.0.0.1:8000")
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Fatalf("rescan %q: %v, want exit %d: %s", args, err, want, out)
		}
		return string(out)
	}
	d := open()
	if err := migrations.Prepare(t.Context(), d, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecWrite(t.Context(), `
		INSERT INTO users(id,email,display_name,role,created_at,updated_at) VALUES(1,'admin@test','Admin','admin',0,0);
		UPDATE jd_systems SET code='S01' WHERE id=1;
		INSERT INTO jd_systems(id,code,name,taxonomy,created_at,updated_at) VALUES (2,'S02','Other','jd',0,0);
		INSERT INTO jd_areas(system_id,code_start,code_end,name,position) VALUES (1,10,19,'Docs',0),(2,10,19,'Docs',0);
		INSERT INTO jd_categories(system_id,id,area_start,code,name,system) VALUES (1,1,10,13,'Tax',0),(2,2,10,13,'Tax',0);
		INSERT INTO documents(id,system_id,owner_id,original_blob,original_size,jd_category_id,created_at,updated_at)
		VALUES (1,1,1,'outside',1,1,0,0);
		WITH RECURSIVE ids(n) AS (VALUES(2) UNION ALL SELECT n+1 FROM ids WHERE n < 202)
		INSERT INTO documents(id,system_id,owner_id,original_blob,original_size,jd_category_id,created_at,updated_at)
		SELECT n,2,1,printf('%064x',n),1,2,0,0 FROM ids;`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	run(0, "--all", "--dry-run", "--system=S02")
	out := run(0, "--system=S02", "--sample=5")
	d = open()
	var queued string
	if err := d.Read.QueryRow(`SELECT group_concat(doc_id, ', ' ORDER BY id) FROM jobs WHERE kind='post-ingest'`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "first 5: "+queued+"\n") {
		t.Fatalf("queued IDs %s differ from sample preview: %s", queued, out)
	}
	if _, err := d.ExecWrite(t.Context(), `DELETE FROM jobs WHERE kind='post-ingest'`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	out = run(0, "--all", "--system=S02", "--yes")
	if !strings.Contains(out, "enqueued 201 post-ingest jobs") {
		t.Fatalf("missing committed count: %s", out)
	}
	d = open()
	defer d.Close()
	var total, selected int
	if err := d.Read.QueryRow(`SELECT COUNT(*), COUNT(*) FILTER (WHERE system_id=2 AND state='pending') FROM jobs WHERE kind='post-ingest'`).Scan(&total, &selected); err != nil {
		t.Fatal(err)
	}
	if total != 201 || selected != 201 {
		t.Fatalf("committed jobs: total=%d selected=%d, want 201/201", total, selected)
	}
}
