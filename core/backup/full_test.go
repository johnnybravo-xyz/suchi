// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/archivelock"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/settings"
)

func fullFixture(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	ctx := t.Context()
	d, err := db.Open(ctx, filepath.Join(dir, "suchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := migrations.Prepare(ctx, d, slog.Default()); err != nil {
		t.Fatal(err)
	}
	cas, err := blob.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := cas.Put(strings.NewReader("receipt"))
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(t.TempDir(), "external-key")
	box, err := crypto.LoadOrCreateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal([]byte("test-only"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecWrite(ctx, `
		INSERT INTO users(id,email,display_name,role,created_at,updated_at) VALUES(1,'a@test','Test','admin',1,1);
		INSERT INTO jd_areas(system_id,code_start,code_end,name,position) VALUES(1,10,19,'Finance',1);
		INSERT INTO jd_categories(id,system_id,area_start,code,name) VALUES(1,1,10,11,'Invoices');
		INSERT INTO decryption_passwords(owner_id,ciphertext,created_at,system_id) VALUES(1,?,1,1);
		INSERT INTO documents(system_id,owner_id,original_blob,original_size,title,jd_category_id,created_at,updated_at)
		VALUES(1,1,?2,7,'Receipt',1,1,1)`, sealed, ref.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateFull(ctx, dir, key, filepath.Join(t.TempDir(), "dump"), "test"); !errors.Is(err, archivelock.ErrArchiveInUse) {
		t.Fatalf("backup beside active writer: %v", err)
	}
	return dir, key, ref.SHA256
}

func TestFullRestore(t *testing.T) {
	dir, key, hash := fullFixture(t)
	ctx := t.Context()
	parent := t.TempDir()
	source := filepath.Join(parent, "dump")
	wrong := filepath.Join(parent, "wrong")
	if _, err := crypto.LoadOrCreateKey(wrong); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateFull(ctx, dir, wrong, source, "test"); err == nil {
		t.Fatal("accepted a valid key from another archive")
	}
	m, err := CreateFull(ctx, dir, key, source, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyFull(ctx, source); err != nil {
		t.Fatal(err)
	}
	if drill, err := TestRestore(ctx, source, parent); err != nil || !drill.Clone || drill.Active != 1 {
		t.Fatalf("drill: %+v %v", drill, err)
	}
	dest := filepath.Join(parent, "restored")
	file := filepath.Join(source, "blobs", hash)
	if err := os.WriteFile(file, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyFull(ctx, source); err == nil {
		t.Fatal("accepted same-size corruption")
	}
	if _, err := RestoreFull(ctx, source, dest, false, false); err == nil {
		t.Fatal("restored damaged bytes")
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published failed restore")
	}
	cached := filepath.Join(dest+".partial-"+m.Database[:12], hash)
	if err := os.WriteFile(cached, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreFull(ctx, source, dest, false, true); err == nil {
		t.Fatal("trusted a corrupted resume file")
	}
	if got, err := os.ReadFile(cached); err != nil || string(got) != "changed" {
		t.Fatalf("failed resume modified the supplied cache: %q %v", got, err)
	}
	if err := os.WriteFile(cached, []byte("receipt"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A planted cache entry can still be writable after its name is removed.
	writer, err := os.OpenFile(cached, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := RestoreFull(ctx, source, dest, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteAt([]byte("changed"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(cached)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("transfer cache survived successful restore: %v", err)
	}
	if _, err := RestoreFull(ctx, source, dest, true, true); err == nil {
		t.Fatal("overwrote existing archive")
	}
	d, err := db.OpenReadOnly(ctx, filepath.Join(dest, "suchi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var rel string
	if err := d.Read.QueryRow(`SELECT new_path FROM render_moves WHERE state='applied'`).Scan(&rel); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dest, "rendered", rel)
	if got, err := os.ReadFile(link); err != nil || string(got) != "receipt" {
		t.Fatalf("restored projection: %q %v", got, err)
	}
	info, err := os.Stat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("restored CAS permissions: %o", info.Mode().Perm())
	}
	if _, err := VerifyRestore(ctx, d, filepath.Join(dest, ".decrypt-key")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyRestore(ctx, d, filepath.Join(dest, ".decrypt-key")); err == nil {
		t.Fatal("missed a missing projection")
	}
}

func TestFullModelCredentials(t *testing.T) {
	for _, setting := range []string{"llm.chatgpt_sealed", settings.KeyLLMAPIKeySealed, settings.KeyVisionOCR} {
		t.Run(setting, func(t *testing.T) {
			ctx := t.Context()
			dir, parent := t.TempDir(), t.TempDir()
			key := filepath.Join(dir, ".decrypt-key")
			box, err := crypto.LoadOrCreateKey(key)
			if err != nil {
				t.Fatal(err)
			}
			d, err := db.Open(ctx, filepath.Join(dir, "suchi.db"))
			if err != nil {
				t.Fatal(err)
			}
			if err := migrations.Prepare(ctx, d, slog.Default()); err != nil {
				t.Fatal(err)
			}
			switch setting {
			case settings.KeyVisionOCR:
				if err := settings.SaveVisionOCR(ctx, d, settings.VisionOCRConfig{
					Mode: "custom", EndpointURL: "https://model.example.test/v1/chat/completions",
					Model: "vision", APIKey: "test-vision-key", EgressAck: true,
				}, box); err != nil {
					t.Fatal(err)
				}
			case settings.KeyLLMAPIKeySealed:
				apiKey := "test-api-key"
				if err := settings.SaveLLMConfig(ctx, d, settings.LLMConfig{}, box, &apiKey); err != nil {
					t.Fatal(err)
				}
			default:
				sealed, err := box.Seal([]byte(`{"refresh_token":"test","account_id":"test"}`))
				if err != nil {
					t.Fatal(err)
				}
				if err := settings.Set(ctx, d, setting, sealed); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}

			source := filepath.Join(parent, "dump")
			m, err := CreateFull(ctx, dir, key, source, "test")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyFull(ctx, source); err != nil {
				t.Fatal(err)
			}
			if _, err := TestRestore(ctx, source, parent); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(parent, "restored")
			if _, err := RestoreFull(ctx, source, dest, false, false); err != nil {
				t.Fatal(err)
			}
			restored, err := db.OpenReadOnly(ctx, filepath.Join(dest, "suchi.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			if _, err := VerifyRestore(ctx, restored, filepath.Join(dest, ".decrypt-key")); err != nil {
				t.Fatal(err)
			}
			var value json.RawMessage
			if err := settings.Get(ctx, restored, setting, &value); err != nil {
				t.Fatalf("normal restore lost model credential: %v", err)
			}

			// Replace the key and its digest together. Only authenticating
			// this setting (before stripping it on clone) can detect the mix-up.
			key = filepath.Join(source, "credential.key")
			if err := os.Remove(key); err != nil {
				t.Fatal(err)
			}
			if _, err := crypto.LoadOrCreateKey(key); err != nil {
				t.Fatal(err)
			}
			m.Key, _, err = digestFile(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(source, manifestName), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyFull(ctx, source); err == nil {
				t.Fatal("verified a credential with another archive's key")
			}
			for _, clone := range []bool{false, true} {
				bad := filepath.Join(t.TempDir(), "bad")
				if _, err := RestoreFull(ctx, source, bad, clone, false); err == nil {
					t.Fatalf("restored a credential with another archive's key (clone=%t)", clone)
				}
				if _, err := os.Stat(bad); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("published an unusable restore (clone=%t): %v", clone, err)
				}
			}
		})
	}
}

func TestResumeAccumulatesProgress(t *testing.T) {
	source, dest := t.TempDir(), filepath.Join(t.TempDir(), "archive")
	dir := filepath.Join(source, "blobs")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := FullManifest{Database: strings.Repeat("a", 64), Blobs: make(map[string]int64)}
	cache := dest + ".partial-" + m.Database[:12]
	if err := os.Mkdir(cache, 0o700); err != nil { // empty cache after a killed restore
		t.Fatal(err)
	}
	for _, text := range []string{"first", "second"} {
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
		m.Blobs[hash] = int64(len(text))
		src := filepath.Join(dir, hash)
		if err := os.WriteFile(src, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		// Simulate losing the stage between transfers. Only the next blob
		// will be readable at the source on the next attempt.
		cas, err := blob.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := m.copyBlobs(t.Context(), cas, source, cache, true); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(src); err != nil {
			t.Fatal(err)
		}
	}
	stage := t.TempDir()
	if err := m.restoreBlobs(t.Context(), source, stage, dest, true); err != nil {
		t.Fatal(err)
	}
	cas, err := blob.At(stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.checkBlobs(t.Context(), stage, cas); err != nil {
		t.Fatal(err)
	}
}

func TestResumeReplacesDamagedCache(t *testing.T) {
	dir, key, hash := fullFixture(t)
	ctx := t.Context()
	parent := t.TempDir()
	source, dest := filepath.Join(parent, "dump"), filepath.Join(parent, "restored")
	m, err := CreateFull(ctx, dir, key, source, "test")
	if err != nil {
		t.Fatal(err)
	}
	cache := dest + ".partial-" + m.Database[:12]
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, hash), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreFull(ctx, source, dest, false, true); err != nil {
		t.Fatal(err)
	}
	cas, err := blob.At(dest)
	if err != nil {
		t.Fatal(err)
	}
	path, err := cas.Path(hash)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "receipt" {
		t.Fatalf("restored bad cached bytes: %q %v", got, err)
	}
}

func TestPruneFull(t *testing.T) {
	dir, key, _ := fullFixture(t)
	ctx := t.Context()
	parent := t.TempDir()
	old := filepath.Join(parent, "old")
	newest := filepath.Join(parent, "new")
	for _, path := range []string{old, newest} {
		if _, err := CreateFull(ctx, dir, key, path, "test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, apply := range []bool{false, true} {
		got, err := PruneFull(ctx, parent, time.Now().Add(time.Hour), apply)
		if err != nil || len(got) != 1 || got[0] != old {
			t.Fatalf("prune: %v %v", got, err)
		}
		if _, err := os.Stat(old); errors.Is(err, os.ErrNotExist) != apply {
			t.Fatalf("old backup apply=%t: %v", apply, err)
		}
	}
	if _, err := VerifyFull(ctx, newest); err != nil {
		t.Fatal(err)
	}
}
