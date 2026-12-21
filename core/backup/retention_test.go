// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func retentionFixture(t *testing.T, stamps ...string) (string, backupManifest) {
	t.Helper()
	dataDir := t.TempDir()
	dir := backupDir(dataDir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := backupManifest{Version: 1}
	for i, stamp := range stamps {
		id := "suchi-" + string(rune('a'+i)) + ".db"
		if err := os.WriteFile(filepath.Join(dir, id), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		manifest.Backups = append(manifest.Backups, backupEntry{
			ID: id, CreatedAt: stamp,
			SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		})
	}
	if err := writeManifest(dir, manifest); err != nil {
		t.Fatal(err)
	}
	return dataDir, manifest
}

func TestPruneBefore(t *testing.T) {
	cutoff := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	dataDir, original := retentionFixture(t,
		"2026-01-03T00:00:00Z", "2026-01-02T01:00:00+01:00", "2026-01-01T23:59:59.999999999Z")
	dir := backupDir(dataDir)
	unlisted := filepath.Join(dir, "suchi-unlisted.db")
	if err := os.WriteFile(unlisted, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		ids, err := PruneBefore(t.Context(), dataDir, cutoff, apply)
		if err != nil || !slices.Equal(ids, []string{"suchi-c.db"}) {
			t.Fatalf("apply=%t: ids=%v err=%v", apply, ids, err)
		}
		want := original.Backups
		if apply {
			want = want[:2]
		}
		got, err := readManifest(dir)
		if err != nil || !slices.Equal(got.Backups, want) {
			t.Fatalf("apply=%t: manifest=%v err=%v", apply, got, err)
		}
		for _, entry := range want {
			if _, err := os.Stat(filepath.Join(dir, entry.ID)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "suchi-c.db")); !os.IsNotExist(err) {
		t.Fatalf("expired snapshot stat: %v", err)
	}
	ids, err := PruneBefore(t.Context(), dataDir, cutoff.Add(48*time.Hour), true)
	if err != nil || !slices.Equal(ids, []string{"suchi-b.db"}) {
		t.Fatalf("all expired: ids=%v err=%v", ids, err)
	}
	if _, err := os.Stat(unlisted); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "suchi-a.db")); err != nil {
		t.Fatal(err)
	}
}

func TestPruneBeforeRejectsUnsafeArchiveBeforeDeleting(t *testing.T) {
	cutoff := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	for _, problem := range []string{"missing latest", "linked snapshot", "linked manifest", "linked directory", "bad time", "case alias"} {
		t.Run(problem, func(t *testing.T) {
			dataDir, manifest := retentionFixture(t, "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z")
			dir := backupDir(dataDir)
			latest := filepath.Join(dir, "suchi-b.db")
			var link string
			switch problem {
			case "missing latest":
				if err := os.Remove(latest); err != nil {
					t.Fatal(err)
				}
			case "linked snapshot":
				link = latest
			case "linked manifest":
				link = filepath.Join(dir, manifestName)
			case "linked directory":
				link = dir
			case "bad time":
				manifest.Backups[1].CreatedAt = "invalid"
			case "case alias":
				manifest.Backups[1].ID = "suchi-A.db"
				if err := os.WriteFile(filepath.Join(dir, "suchi-A.db"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := writeManifest(dir, manifest); err != nil {
				t.Fatal(err)
			}
			if link != "" {
				if err := os.Rename(link, link+".real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(link+".real", link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			if _, err := PruneBefore(t.Context(), dataDir, cutoff, true); err == nil {
				t.Fatal("prune accepted unsafe archive")
			}
			if _, err := os.Stat(filepath.Join(dir, "suchi-a.db")); err != nil {
				t.Fatal(err)
			}
			got, err := readManifest(dir)
			if err != nil || !slices.Equal(got.Backups, manifest.Backups) {
				t.Fatalf("manifest changed: %v err=%v", got, err)
			}
		})
	}
}

func TestPruneBeforeNoCandidates(t *testing.T) {
	cutoff := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	dataDir, _ := retentionFixture(t, "2026-01-01T00:00:00Z", "2026-01-01T01:00:00+01:00")
	for _, dir := range []string{t.TempDir(), dataDir} {
		if ids, err := PruneBefore(t.Context(), dir, cutoff, true); err != nil || len(ids) != 0 {
			t.Fatalf("ids=%v err=%v", ids, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := PruneBefore(ctx, dataDir, cutoff, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled prune: %v", err)
	}
}
