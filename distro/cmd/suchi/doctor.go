// SPDX-License-Identifier: AGPL-3.0-or-later

// `suchi doctor` — one-shot diagnostic. Verifies the running install
// against the design's load-bearing invariants:
//
//   - Egress surface: prints every configured outbound path so
//     "outbound: none" is a check, not a claim. Same content the boot
//     log emits at INFO — this exposes it without needing log access.
//   - Binary availability: reports which pipeline tools are on PATH.
//     Standard vs full deployments differ; a missing binary is the usual
//     cause of a silent pipeline branch.
//   - Schema version: current PRAGMA user_version vs. the highest
//     embedded migration. A drift here means the operator is running
//     a downgraded binary or a partial migration.
//
// Non-zero exit on any hard error (bad config, DB unreachable). Soft
// findings (missing optional binary, non-zero egress paths) print in
// the report but don't fail.

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/archivelock"
	"github.com/johnnybravo-xyz/suchi/core/backup"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/gc"
	"github.com/johnnybravo-xyz/suchi/core/jd/importer"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/netutil"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/tessocr"
	"github.com/johnnybravo-xyz/suchi/core/render/view"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	"github.com/johnnybravo-xyz/suchi/distro/app"
	"github.com/johnnybravo-xyz/suchi/distro/internal/diagnostics"
	llmclassifier "github.com/johnnybravo-xyz/suchi/plugins/llm-classifier"
)

func runDoctor(args []string) int {
	flags := flag.NewFlagSet("suchi doctor", flag.ContinueOnError)
	verifyRestore := flags.Bool("verify-restore", false, "compare this archive to its full restore receipt before first startup")
	checkRendered := flags.Bool("check-rendered", false, "report dangling links under rendered/")
	repairRendered := flags.Bool("repair-rendered", false, "scrub CAS and repair verified dangling links offline")
	scrubCAS := flags.Bool("scrub-cas", false, "hash CAS blobs and report missing or corrupt content")
	quarantineCorrupt := flags.Bool("quarantine-corrupt", false, "move corrupt blobs out of the CAS; requires --scrub-cas")
	if err := flags.Parse(args); err != nil {
		return flagParseExit(err)
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return 2
	}
	if *quarantineCorrupt && !*scrubCAS {
		fmt.Fprintln(os.Stderr, "--quarantine-corrupt requires --scrub-cas")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	if *verifyRestore {
		if flags.NFlag() != 1 {
			fmt.Fprintln(os.Stderr, "run --verify-restore separately from other checks")
			return 2
		}
		ctx := context.Background()
		d, err := db.OpenReadOnly(ctx, filepath.Join(cfg.DataDir, "suchi.db"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer d.Close()
		m, err := backup.VerifyRestore(ctx, d, cfg.DecryptKeyPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "restore verification failed: %v\n", err)
			return 1
		}
		printInventory(m)
		return 0
	}
	configuredDataDir := cfg.DataDir
	_, dataDirExplicit := os.LookupEnv("DATA_DIR")
	resolvedDataDir, usedFallback, err := resolveDoctorDataDir(cfg.DataDir, !dataDirExplicit, os.UserConfigDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  ✗ mkdir %s: %v\n", cfg.DataDir, err)
		return 1
	}
	cfg.DataDir = resolvedDataDir
	if _, explicit := os.LookupEnv("DECRYPT_KEY_FILE"); usedFallback && !explicit {
		cfg.DecryptKeyPath = filepath.Join(cfg.DataDir, ".decrypt-key")
	}
	bi, _ := debug.ReadBuildInfo()
	fmt.Printf("suchi doctor — %s\n", buildVersion(bi))
	if usedFallback {
		fmt.Printf("  ! DATA_DIR %s unavailable; using %s\n", configuredDataDir, cfg.DataDir)
	}
	fmt.Println()
	ctx := context.Background()
	d, err := openDoctorDB(ctx, cfg.DataDir+"/suchi.db", *quarantineCorrupt || *repairRendered)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  ✗ open DB: %v\n", err)
		return 1
	}
	defer d.Close()
	runtimePrefs := settings.ResolveRuntimePreferences(ctx, d, settings.RuntimePreferences{
		BackupInterval: cfg.BackupInterval,
		OCRLanguages:   cfg.OCRLanguages,
	})

	// Egress surface
	fmt.Println("== egress ==")
	egress, egressErr := diagnostics.EnumerateEgress(ctx, d, cfg, resolveDoctorLLMEndpoint(ctx, d, cfg))
	if len(egress) == 0 {
		fmt.Println("  outbound: none")
	} else {
		for _, e := range egress {
			fmt.Printf("  %s\n", e)
		}
	}
	if egressErr != nil {
		fmt.Printf("  ! database-backed inventory incomplete: %v\n", egressErr)
	}
	fmt.Println()

	// Binary availability — same tools the pipeline shells out to.
	fmt.Println("== pipeline binaries ==")
	tesseractPath := ""
	for _, bin := range []string{
		"qpdf",
		"pdftotext",
		"pdftoppm",
		"tesseract",
		"ocrmypdf",
		"djvutxt",
		"anydoc",
		"magick",
		"convert",
		"msgconvert",
		"mbsync",
	} {
		if p, err := exec.LookPath(bin); err == nil {
			fmt.Printf("  ✓ %-12s %s\n", bin, p)
			if bin == "tesseract" {
				tesseractPath = p
			}
		} else {
			fmt.Printf("  ✗ %-12s (not on PATH)\n", bin)
		}
	}
	fmt.Println()

	fmt.Println("== OCR languages ==")
	if tesseractPath == "" {
		fmt.Printf("  ✗ cannot validate configured packs %s: tesseract is not on PATH\n",
			strings.Join(runtimePrefs.OCRLanguages, ", "))
	} else {
		available, missing, err := tessocr.InspectLanguages(ctx, tesseractPath, runtimePrefs.OCRLanguages)
		if err != nil {
			fmt.Printf("  ✗ inspect installed packs: %v\n", err)
		} else {
			if len(missing) == 0 {
				fmt.Printf("  ✓ configured packs available: %s\n", strings.Join(runtimePrefs.OCRLanguages, ", "))
			} else {
				fmt.Printf("  ✗ missing configured packs: %s\n", strings.Join(missing, ", "))
			}
			fmt.Printf("  available: %s\n", strings.Join(available, ", "))
		}
	}
	fmt.Println()

	// Schema version — auto-mkdir the data dir so a fresh install can
	// still get a diagnostic before the first serve.
	fmt.Println("== schema ==")
	var current int
	if err := d.Read.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		fmt.Fprintf(os.Stderr, "  ✗ read user_version: %v\n", err)
		return 1
	}
	target := db.StableSchemaVersion
	if current == target {
		fmt.Printf("  ✓ at version %d\n", current)
	} else if current > target {
		fmt.Printf("  ✗ database is version %d; this binary only supports %d — install a newer suchi binary\n", current, target)
	} else {
		fmt.Printf("  ✗ at version %d, target %d — run `suchi serve` to migrate\n", current, target)
	}
	fmt.Println()

	// Last imported file is provenance, not a claim about the merged archive.
	fmt.Println("== taxonomy ==")
	ids, terr := systems.IDs(ctx, d.Read)
	if terr != nil {
		fmt.Printf("  read systems: %v\n", terr)
	}
	for _, systemID := range ids {
		system, err := systems.Get(ctx, d.Read, systemID)
		if err != nil {
			fmt.Printf("  read system: %v\n", err)
			continue
		}
		tpid, tpver, tpsha, err := importer.ReadImportProvenance(ctx, d, systemID)
		if err != nil {
			fmt.Printf("  read provenance: %v\n", err)
			continue
		}
		fmt.Printf("  %s %s: last imported file %s, version %d (sha256 %s)\n", system.Code, system.Name, tpid, tpver, tpsha)
	}
	fmt.Println()

	// DataDir writable
	fmt.Println("== filesystem ==")
	if err := checkWritable(cfg.DataDir); err != nil {
		fmt.Printf("  ✗ DATA_DIR %s: %v\n", cfg.DataDir, err)
	} else {
		fmt.Printf("  ✓ DATA_DIR %s writable\n", cfg.DataDir)
	}
	if mode, exposed, err := app.DataDirExposed(cfg.DataDir); err == nil && exposed {
		fmt.Printf("  ! DATA_DIR %s is open to other accounts (mode %04o); run chmod o-rwx %s\n", cfg.DataDir, mode, cfg.DataDir)
	}
	keyErr := checkDoctorKey(ctx, d, current, cfg.DecryptKeyPath)
	if keyErr != nil {
		fmt.Printf("  ✗ credential key: %v\n", keyErr)
	}
	fmt.Println()

	// Operational health — surfacing state the review flagged as
	// "would be caught earlier if visible". None of these fail the
	// doctor exit code; they're triage hints, not gate checks.
	fmt.Println("== operational health ==")

	// Last backup age. If BACKUP_INTERVAL=0 the loop is off and
	// missing-backups is by design; note that path separately.
	if runtimePrefs.BackupInterval == 0 {
		fmt.Println("  · backups: effective interval is 0 (disabled)")
	} else {
		age, err := backup.LastSnapshotAge(cfg.DataDir)
		switch {
		case errors.Is(err, os.ErrNotExist):
			fmt.Println("  ✗ backups: none yet (loop enabled but no snapshot on disk)")
		case err != nil:
			fmt.Printf("  ✗ backups: %v\n", err)
		default:
			// WARN if older than 2× the interval — one missed
			// tick is a fluke; two missed is a stuck loop.
			threshold := 2 * runtimePrefs.BackupInterval
			if age > threshold {
				fmt.Printf("  ✗ last backup %s ago (interval %s — loop may be stuck)\n",
					age.Truncate(time.Second), runtimePrefs.BackupInterval)
			} else {
				fmt.Printf("  ✓ last backup %s ago (interval %s)\n",
					age.Truncate(time.Second), runtimePrefs.BackupInterval)
			}
		}
	}

	// Dead jobs + oldest running. Both come out of the jobs table
	// via the read pool; even a slow doctor won't block the writer.
	var dead int64
	if err := d.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE state='dead'`).Scan(&dead); err != nil {
		fmt.Printf("  ✗ dead jobs: %v\n", err)
	} else if dead > 0 {
		fmt.Printf("  ✗ dead jobs: %d (see audit_events action='job.dead')\n", dead)
	} else {
		fmt.Println("  ✓ dead jobs: 0")
	}

	var oldestRunning sql.NullInt64
	if err := d.Read.QueryRowContext(ctx,
		`SELECT MIN(updated_at) FROM jobs WHERE state='running'`).Scan(&oldestRunning); err != nil {
		fmt.Printf("  ✗ running jobs: %v\n", err)
	} else if !oldestRunning.Valid {
		fmt.Println("  ✓ running jobs: none in-flight")
	} else {
		age := time.Since(time.Unix(oldestRunning.Int64, 0))
		// A single handler shouldn't hold running state for more
		// than a few minutes — anything past 15m is a stuck worker
		// that ReclaimOrphaned would have reset at boot but hasn't
		// since (process is still up).
		if age > 15*time.Minute {
			fmt.Printf("  ✗ oldest running job: %s (looks stuck; restart reclaims)\n",
				age.Truncate(time.Second))
		} else {
			fmt.Printf("  ✓ oldest running job: %s\n", age.Truncate(time.Second))
		}
	}

	// Last boot's reaper count — the ReclaimOrphaned pass writes
	// this to audit_events on each boot where it actually reset
	// anything. A crash-looping box shows up as a repeating count
	// here without needing journalctl access.
	var (
		reclaimTs   sql.NullInt64
		reclaimBody sql.NullString
	)
	_ = d.Read.QueryRowContext(ctx,
		`SELECT ts, after_json FROM audit_events
		   WHERE action = 'jobs.reclaimed'
		   ORDER BY id DESC LIMIT 1`).Scan(&reclaimTs, &reclaimBody)
	if reclaimTs.Valid {
		// after_json is a small map like {"count": 3}; a naive
		// string search avoids pulling json in for one field.
		count := "?"
		if reclaimBody.Valid {
			if i := strings.Index(reclaimBody.String, `"count":`); i >= 0 {
				rest := reclaimBody.String[i+len(`"count":`):]
				end := 0
				for end < len(rest) && (rest[end] >= '0' && rest[end] <= '9') {
					end++
				}
				if end > 0 {
					count = rest[:end]
				}
			}
		}
		age := time.Since(time.Unix(reclaimTs.Int64, 0)).Truncate(time.Second)
		fmt.Printf("  · last boot reclaimed %s orphaned jobs (%s ago)\n", count, age)
	} else {
		fmt.Println("  ✓ last boot reclaimed no orphaned jobs")
	}

	// Audit log row count + retention window. The notifications feed
	// sits on audit_events, so unbounded growth here is the storage
	// tail risk. Warn when the window is disabled AND the table is
	// past 100k — that combination means the feed will trend up
	// forever without intervention.
	var auditRows int64
	if err := d.Read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_events`).Scan(&auditRows); err != nil {
		fmt.Printf("  ✗ audit rows: %v\n", err)
	} else {
		switch {
		case cfg.AuditRetentionDays == 0 && auditRows > 100_000:
			fmt.Printf("  ✗ audit rows: %d (AUDIT_RETENTION_DAYS=0; growth unbounded)\n", auditRows)
		case cfg.AuditRetentionDays == 0:
			fmt.Printf("  · audit rows: %d (retention disabled)\n", auditRows)
		case runtimePrefs.BackupInterval == 0:
			fmt.Printf("  ! audit rows: %d (AUDIT_RETENTION_DAYS=%d inactive: effective BACKUP_INTERVAL=0; enable backups to resume pruning)\n",
				auditRows, cfg.AuditRetentionDays)
			cutoff := time.Now().Add(-time.Duration(cfg.AuditRetentionDays) * 24 * time.Hour).Unix()
			var pending int64
			if err := d.Read.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM audit_events WHERE retained = 0 AND ts < ?`, cutoff).Scan(&pending); err != nil {
				fmt.Printf("  ✗ pending audit pruning: %v\n", err)
			} else {
				fmt.Printf("  · non-retained audit rows past the window: %d\n", pending)
			}
		default:
			fmt.Printf("  ✓ audit rows: %d (retention %dd)\n",
				auditRows, cfg.AuditRetentionDays)
		}
	}

	// Upload cap — surfaces the effective limit including the
	// BODY_LIMIT resolution so operators don't
	// have to grep env for it.
	if cfg.BodyLimit <= 0 {
		fmt.Println("  · upload cap: disabled (BODY_LIMIT<=0) — no MaxBytesReader guard")
	} else {
		fmt.Printf("  ✓ upload cap: %s\n", humanBytes(cfg.BodyLimit))
	}

	var cas *blob.CAS
	if *scrubCAS || *repairRendered {
		fmt.Println()
		fmt.Println("== CAS integrity ==")
		references, err := gc.CollectReferences(ctx, d)
		if err != nil {
			fmt.Printf("  ✗ collect references: %v\n", err)
			return 1
		}
		expected := make([]string, 0, len(references))
		for sum := range references {
			expected = append(expected, sum)
		}
		cas, err = blob.New(cfg.DataDir)
		if err != nil {
			fmt.Printf("  ✗ open CAS: %v\n", err)
			return 1
		}
		report, err := cas.Scrub(ctx, expected, blob.ScrubOptions{Quarantine: *quarantineCorrupt})
		if err != nil {
			fmt.Printf("  ✗ scrub: %v\n", err)
			return 1
		}
		fmt.Printf("  checked %d blobs (%s) against %d database references\n",
			report.Checked, humanBytes(report.BytesChecked), report.Referenced)
		for _, sum := range report.Missing {
			fmt.Printf("  ✗ missing %s\n", sum)
		}
		for _, corrupt := range report.Corrupt {
			fmt.Printf("  ✗ corrupt %s (content hashes to %s)\n", corrupt.Expected, corrupt.Actual)
			if corrupt.QuarantinedTo != "" {
				fmt.Printf("    quarantined to %s\n", corrupt.QuarantinedTo)
			}
		}
		for _, failure := range report.Failures {
			fmt.Printf("  ✗ %s: %s\n", failure.Path, failure.Err)
		}
		if len(report.Missing) == 0 && len(report.Corrupt) == 0 && len(report.Failures) == 0 {
			fmt.Println("  ✓ all referenced blobs are present and all CAS hashes match")
		} else {
			return 1
		}
	}
	if *checkRendered || *repairRendered {
		fmt.Println("\n== rendered links ==")
		root := filepath.Join(cfg.DataDir, "rendered")
		links, err := view.DanglingLinks(root)
		if err != nil {
			fmt.Printf("  scan failed: %v\n", err)
			return 1
		}
		fmt.Printf("  dangling links: %d\n", len(links))
		if *repairRendered && len(links) > 0 {
			if current != target || keyErr != nil {
				fmt.Println("  repair requires a current schema and valid credential key")
				return 1
			}
			renderer, err := view.New(d, cas, root, slog.Default())
			if err != nil {
				fmt.Printf("  open renderer: %v\n", err)
				return 1
			}
			for _, path := range links {
				if err := renderer.RepairDanglingLink(ctx, path); err != nil {
					fmt.Printf("  skipped %q: %v\n", path, err)
				}
			}
			links, err = view.DanglingLinks(root)
			if err != nil {
				fmt.Printf("  rescan failed: %v\n", err)
				return 1
			}
			fmt.Printf("  remaining dangling links: %d\n", len(links))
		}
		for _, path := range links {
			fmt.Printf("  dangling: %q\n", path)
		}
		if len(links) > 0 {
			return 1
		}
	}
	if keyErr != nil {
		return 1
	}
	return 0
}

func checkDoctorKey(ctx context.Context, d *db.DB, version int, path string) error {
	mode, err := crypto.CheckKeyFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if version != db.StableSchemaVersion {
			fmt.Printf("  ! credential key missing at %s; cannot check for sealed credentials at schema version %d; restore the original key if recovering an archive\n", path, version)
			return nil
		}
		sealed, err := app.HasSealedCredentials(ctx, d)
		if err != nil {
			return fmt.Errorf("missing at %s; cannot check for sealed credentials: %w", path, err)
		}
		if sealed {
			return fmt.Errorf("missing at %s; restore the original key from backup before starting Suchi to recover sealed credentials", path)
		}
		fmt.Printf("  · credential key missing at %s; no sealed credentials, serve will create a key\n", path)
		return nil
	}
	if err != nil {
		return err
	}
	if mode&0o044 != 0 {
		fmt.Printf("  ! credential key %s (mode %04o) is readable by group or others; chmod 600 or mount it mode 0400 for the Suchi account\n", path, mode)
	} else {
		fmt.Printf("  ✓ credential key %s readable (%d bytes)\n", path, crypto.KeySize)
	}
	return nil
}

// openDoctorDB takes the archive lock when it is free. When a running server
// holds it, the report reads the live database read-only instead, except for
// operations that change archive files.
func openDoctorDB(ctx context.Context, path string, exclusive bool) (*db.DB, error) {
	d, err := db.Open(ctx, path)
	if !errors.Is(err, archivelock.ErrArchiveInUse) {
		return d, err
	}
	if exclusive {
		return nil, fmt.Errorf("%w; stop the server before --quarantine-corrupt or --repair-rendered", err)
	}
	d, err = db.OpenReadOnly(ctx, path)
	if err != nil {
		return nil, err
	}
	fmt.Println("  · archive is in use by another Suchi process; reading it read-only")
	fmt.Println()
	return d, nil
}

// humanBytes formats a byte count with a single unit suffix, matching
// the way BODY_LIMIT is typically written in env.
// Not a general-purpose formatter — three units cover every realistic
// upload cap.
func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

func resolveDoctorLLMEndpoint(ctx context.Context, d *db.DB, cfg *config.Config) string {
	endpoint, ack, disabled := cfg.LLMEndpointURL, cfg.LLMEgressAck, false
	_, endpointPinned := os.LookupEnv("LLM_ENDPOINT_URL")
	if !endpointPinned {
		var storedEndpoint string
		if err := settings.Get(ctx, d, settings.KeyLLMEndpointURL, &storedEndpoint); err == nil && storedEndpoint != "" {
			endpoint = storedEndpoint
		}
		var provider string
		_ = settings.Get(ctx, d, settings.KeyLLMSubscriptionProvider, &provider)
		if provider != "" {
			endpoint = llmclassifier.NewSubscriptions(d, nil).Endpoint(provider)
		}
		_ = settings.Get(ctx, d, settings.KeyLLMDisabled, &disabled)
	}
	if _, ackPinned := os.LookupEnv("LLM_EGRESS_ACK"); !ackPinned {
		_ = settings.Get(ctx, d, settings.KeyLLMEgressAck, &ack)
	}
	if disabled || endpoint == "" {
		return ""
	}
	if _, _, err := netutil.ValidateLLMEndpoint(endpoint, ack); err != nil {
		return ""
	}
	return endpoint
}

func checkWritable(dir string) error {
	tmp, err := os.CreateTemp(dir, ".suchi-doctor-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_ = tmp.Close()
	return os.Remove(name)
}

// resolveDoctorDataDir preserves an explicitly configured DATA_DIR. When the
// built-in /data default is unavailable (common for direct, unprivileged
// installs), it falls back to a per-user directory selected by the OS.
func resolveDoctorDataDir(dataDir string, allowFallback bool, userConfigDir func() (string, error)) (string, bool, error) {
	primaryErr := os.MkdirAll(dataDir, 0o750)
	if primaryErr == nil {
		return dataDir, false, nil
	}
	if !allowFallback {
		return "", false, primaryErr
	}

	base, err := userConfigDir()
	if err != nil {
		return "", false, fmt.Errorf("%w; locate user fallback: %v", primaryErr, err)
	}
	fallback := filepath.Join(base, "suchi")
	if fallback == dataDir {
		return "", false, primaryErr
	}
	if err := os.MkdirAll(fallback, 0o750); err != nil {
		return "", false, fmt.Errorf("%w; create fallback %s: %v", primaryErr, fallback, err)
	}
	return fallback, true, nil
}
