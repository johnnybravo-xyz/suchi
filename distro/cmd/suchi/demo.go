// SPDX-License-Identifier: AGPL-3.0-or-later

// `suchi demo` materializes a versioned corpus manifest into a dedicated
// showcase archive. Corpus content and product-story choices live in the
// sibling suchi-demo repository; this command owns only generic ingestion.

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/core/customfield"
	"github.com/johnnybravo-xyz/suchi/core/db"
	migrations "github.com/johnnybravo-xyz/suchi/core/db/migrations"
	ingestmeta "github.com/johnnybravo-xyz/suchi/core/ingest"
	"github.com/johnnybravo-xyz/suchi/core/intelligence"
	"github.com/johnnybravo-xyz/suchi/core/jd"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/jobs"
	"github.com/johnnybravo-xyz/suchi/core/logx"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/postingest"
	"github.com/johnnybravo-xyz/suchi/core/taxonomy"
	"github.com/johnnybravo-xyz/suchi/distro/demo"
)

func runDemo(args []string) int {
	fs := flag.NewFlagSet("suchi demo", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "DATA_DIR to seed; defaults to $DATA_DIR or /data")
	corpusFile := fs.String("corpus-file", "", "path to a suchi-demo corpus tarball (skips HTTP fetch)")
	corpusURL := fs.String("corpus-url", "", "HTTPS URL of a compatible suchi-demo corpus tarball")
	corpusDirFlag := fs.String("corpus-dir", "", "path to an already-extracted corpus directory (skips tarball fetch + extract)")
	fetchOnly := fs.Bool("fetch-only", false, "download + extract the corpus into the cache; do not seed the DB")
	if err := fs.Parse(args); err != nil {
		return flagParseExit(err)
	}

	sourceCount := 0
	if *corpusFile != "" {
		sourceCount++
	}
	if *corpusDirFlag != "" {
		sourceCount++
	}
	if *corpusURL != "" {
		sourceCount++
	}
	if sourceCount != 1 {
		fmt.Fprintln(os.Stderr, "suchi demo requires exactly one of --corpus-file, --corpus-dir, or --corpus-url")
		fs.Usage()
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	if *dataDir != "" {
		cfg.DataDir = *dataDir
	}

	log := logx.Setup(os.Stdout, cfg.LogLevel)
	slog.SetDefault(log)

	ctx := context.Background()

	// Resolve the selected source. --fetch-only exits after extraction.
	var corpusDir string
	switch {
	case *corpusDirFlag != "":
		corpusDir = *corpusDirFlag
		fmt.Printf("corpus dir: %s\n", corpusDir)
	default:
		corpusDir, err = demo.Fetch(ctx, demo.FetchOptions{
			LocalFile: *corpusFile,
			URL:       *corpusURL,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "corpus fetch: %v\n", err)
			return 1
		}
		fmt.Printf("corpus ready at %s\n", corpusDir)
	}
	if *fetchOnly {
		return 0
	}

	d, err := db.Open(ctx, cfg.DataDir+"/suchi.db")
	if err != nil {
		fmt.Fprintf(os.Stderr, "open db: %v\n", err)
		return 1
	}
	defer func() { _ = d.Close() }()

	if err := migrations.Prepare(ctx, d, log); err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		return 1
	}
	if err := applyDemoTree(ctx, d, log); err != nil {
		fmt.Fprintf(os.Stderr, "jd tree: %v\n", err)
		return 1
	}

	now := time.Now().Unix()

	// Demo mode needs an owner for the shared corpus, not a login. The row has
	// no password hash, so visitors can only use anonymous and scratch sessions.
	if cfg.DemoMode {
		if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO users(email, display_name, role, created_at, updated_at)
				SELECT ?, 'Demo corpus', 'admin', ?, ?
				WHERE NOT EXISTS (SELECT 1 FROM users)
			`, authz.DemoCorpusOwnerEmail, now, now)
			return err
		}); err != nil {
			fmt.Fprintf(os.Stderr, "demo admin: %v\n", err)
			return 1
		}
	}

	// Look up an owner for corpus fixtures. Prefer an admin; fall back to
	// the first user. A normal fresh install must create its administrator first.
	var demoUser int64
	err = d.Read.QueryRowContext(ctx, `
		SELECT id FROM users
		WHERE disabled = 0
		ORDER BY role = 'admin' DESC, id ASC
		LIMIT 1
	`).Scan(&demoUser)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(os.Stderr, "corpus owner lookup: %v\n", err)
		return 1
	}

	// Manifest-driven corpus seed. For every fixture in the manifest:
	//   - stream the file into the CAS
	//   - upsert its correspondent and tags
	//   - insert the document row
	//   - enqueue a post-ingest job so content extraction + FTS happen
	//     in the background once serve starts
	if corpusDir != "" {
		if demoUser <= 0 {
			fmt.Fprintln(os.Stderr, "corpus seed: no admin/owner found — cannot own docs. Open /bootstrap first or enable SUCHI_DEMO_MODE.")
			return 1
		}
		cas, err := blob.New(cfg.DataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "corpus seed cas: %v\n", err)
			return 1
		}
		ingest := makeFixtureIngest(d, cas, demoUser, now)
		viewIngest := makeSavedViewIngest(d, demoUser, now)
		automationIngest := makeAutomationIngest(d, now)
		stats, err := demo.SeedFromManifest(ctx, demo.SeedOptions{
			CorpusDir:        corpusDir,
			Log:              log,
			FixtureIngest:    ingest,
			SavedViewIngest:  viewIngest,
			AutomationIngest: automationIngest,
			LinkIngest:       makeLinkIngest(d, now),
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "manifest seed: %v\n", err)
			return 1
		}
		fmt.Printf("manifest seed: seeded=%d existing=%d skipped=%d failed=%d would-seed=%d views=%d existing-views=%d views-failed=%d automations=%d existing-automations=%d automations-failed=%d links=%d links-failed=%d\n",
			stats.Seeded, stats.Existing, stats.Skipped, stats.Failed, stats.WouldSeed,
			stats.ViewsSeeded, stats.ViewsExisting, stats.ViewsFailed,
			stats.AutomationsSeeded, stats.AutomationsExisting, stats.AutomationsFailed,
			stats.LinksSeeded, stats.LinksFailed)
		if stats.Skipped+stats.Failed+stats.ViewsFailed+stats.AutomationsFailed+stats.LinksFailed > 0 {
			fmt.Fprintln(os.Stderr, "manifest seed incomplete; fix the corpus errors above and retry")
			return 1
		}
	}

	fmt.Println("demo seed complete — start `suchi serve` and browse the doc list.")
	return 0
}

// makeFixtureIngest builds the demo.SeedFromManifest callback. Each
// fixture becomes:
//   - one blob in the CAS (dedup automatic on hash)
//   - one row in `documents` (idempotent — the unique index on
//     (owner_id, original_blob) means a re-run is a no-op)
//   - one link row per tag in `document_tags`
//   - optional curated date facts, accepted without invoking a model
//   - one post-ingest job so content extraction + FTS + thumb happen
//     in the background when serve starts
//
// Correspondents and tags named by the manifest are upserted on demand.
// JD categories are looked up by code and fall back to the JD inbox
// (code=10) if the manifest names something outside the seeded tree.
func makeFixtureIngest(d *db.DB, cas *blob.CAS, ownerID int64, now int64) func(context.Context, demo.ManifestFixture, io.Reader) (bool, error) {
	return func(ctx context.Context, f demo.ManifestFixture, content io.Reader) (bool, error) {
		dates := make([]intelligence.Candidate, 0, len(f.Dates))
		for _, date := range f.Dates {
			candidate, err := intelligence.NewDateCandidate(date.Role, date.Date, "day", date.Date, date.Evidence, 0)
			if err != nil {
				return false, fmt.Errorf("fixture date: %w", err)
			}
			dates = append(dates, candidate)
		}
		// 1. Stream the already-confined fixture into the CAS.
		ref, err := cas.Put(content)
		if err != nil {
			return false, fmt.Errorf("cas put: %w", err)
		}

		// 2. Derive a browsable title from the fixture filename.
		title := titleFromFilename(f.Filename)

		// 3. Sniff MIME from extension. Falls back to octet-stream so
		//    the ingest pipeline can still route it (content-detect
		//    inside post-ingest is the source of truth anyway).
		mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(f.Filename)))
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}

		// 4. JD category by manifest code; fall back to inbox.
		var jdCatID int64
		if f.JDCategory > 0 {
			err := d.Read.QueryRowContext(ctx,
				`SELECT id FROM jd_categories WHERE system_id=1 AND code = ?`, f.JDCategory).
				Scan(&jdCatID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return false, fmt.Errorf("look up JD category %d: %w", f.JDCategory, err)
			}
		}
		if jdCatID == 0 {
			err := d.Read.QueryRowContext(ctx,
				`SELECT id FROM jd_categories WHERE system_id=1 AND code = 10`).Scan(&jdCatID)
			if errors.Is(err, sql.ErrNoRows) {
				err = d.Read.QueryRowContext(ctx,
					`SELECT id FROM jd_categories WHERE system_id=1 ORDER BY id LIMIT 1`).Scan(&jdCatID)
			}
			if err != nil {
				return false, fmt.Errorf("look up fallback JD category: %w", err)
			}
		}

		// 5. One write-tx: upsert taxonomy, insert doc, link tags,
		//    enqueue post-ingest. Keeps the doc row + its outbox job
		//    atomic so a crash between them can't leave orphan work.
		created := false
		err = d.WriteTx(ctx, func(tx *sql.Tx) error {
			corrID, err := upsertCorrespondent(ctx, tx, f.Correspondent, now)
			if err != nil {
				return err
			}
			tagNames := append([]string(nil), f.Tags...)

			previousID, familyKey, err := demoVersionParent(ctx, tx, f.PreviousVersion)
			if err != nil {
				return err
			}
			var docID int64
			err = tx.QueryRowContext(ctx, `
				INSERT INTO documents(
					system_id, owner_id, original_blob, original_size, title, mime_type,
					jd_category_id, sensitivity, languages, added_at, created_at, updated_at,
					previous_version_id, version_family_key, archive_serial_number
				) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT DO NOTHING RETURNING id
			`, ownerID, ref.SHA256, ref.Size, title, mimeType,
				jdCatID, nullString(f.Sensitivity), f.Language, now, now, now,
				previousID, familyKey, nullIfZero(f.ArchiveSerialNumber)).Scan(&docID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			created = true
			// The filename is the fixture's identity for version and link
			// references, and shows as the document's source.
			if err := ingestmeta.RecordSource(ctx, tx, docID, "import", demoSourceLabel, f.Filename, now); err != nil {
				return err
			}
			if corrID.Valid {
				if err := taxonomy.SetPrimaryCorrespondent(ctx, tx, docID, corrID.Int64); err != nil {
					return err
				}
			}

			for _, name := range tagNames {
				tagID, err := upsertTag(ctx, tx, name, now)
				if err != nil {
					return err
				}
				if tagID == 0 {
					continue
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO document_tags(document_id, tag_id)
					VALUES (?, ?) ON CONFLICT DO NOTHING
				`, docID, tagID); err != nil {
					return err
				}
			}

			for _, date := range dates {
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO document_intelligence (
						document_id, intelligence_type, role, value_json, sort_value,
						raw_text, evidence_text, confidence, status, extractor,
						source_blob, extraction_version, created_at, updated_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 'accepted', 'demo-corpus', ?, 1, ?, ?)
				`, docID, date.Type, date.Role, date.ValueJSON, date.SortValue,
					date.RawText, date.EvidenceText, ref.SHA256, now, now); err != nil {
					return fmt.Errorf("seed fixture date: %w", err)
				}
			}

			payload, err := json.Marshal(map[string]any{
				"first_import": true,
				"sha256":       ref.SHA256,
				"size":         ref.Size,
				"mime_type":    mimeType,
				"filename":     f.Filename,
			})
			if err != nil {
				return err
			}
			return jobs.Enqueue(ctx, tx, postingest.Kind, docID, 1, string(payload))
		})
		return created, err
	}
}

func upsertCorrespondent(ctx context.Context, tx *sql.Tx, name string, now int64) (sql.NullInt64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return sql.NullInt64{}, nil
	}
	id, err := taxonomy.UpsertByName(ctx, tx, 1, taxonomy.TableCorrespondents, name, now)
	if err != nil {
		return sql.NullInt64{}, err
	}
	return sql.NullInt64{Int64: id, Valid: true}, nil
}

func upsertTag(ctx context.Context, tx *sql.Tx, name string, now int64) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, nil
	}
	return taxonomy.UpsertByName(ctx, tx, 1, taxonomy.TableTags, name, now)
}

// titleFromFilename turns "bescom_january.pdf" → "Bescom January". Not
// clever — the demo intent is "the row shows up with a plausible
// title", not linguistic accuracy. Anything better belongs in the
// content-extraction pipeline once it runs.
func titleFromFilename(name string) string {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	base = strings.NewReplacer("_", " ", "-", " ", ".", " ").Replace(base)
	fields := strings.Fields(base)
	for i, w := range fields {
		if len(w) == 0 {
			continue
		}
		if w[0] >= 'a' && w[0] <= 'z' {
			fields[i] = string(w[0]-32) + w[1:]
		}
	}
	return strings.Join(fields, " ")
}

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func makeSavedViewIngest(d *db.DB, ownerID, now int64) func(context.Context, demo.ManifestSavedView) (bool, error) {
	return func(ctx context.Context, view demo.ManifestSavedView) (bool, error) {
		display := view.Display
		if display == "" {
			display = "list"
		}
		shared := 0
		if view.Shared {
			shared = 1
		}
		var created bool
		err := d.WriteTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO saved_views(system_id, owner_id, name, filter_json, display, position, shared, created_at, updated_at)
				VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(system_id, owner_id, name) DO NOTHING
			`, ownerID, view.Name, string(view.FilterJSON), display, view.Position, shared, now, now)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			created = n == 1
			return err
		})
		return created, err
	}
}

// demoSourceLabel marks documents seeded from the demo corpus; each source
// detail is the fixture filename.
const demoSourceLabel = "Demo corpus"

// demoDocumentID resolves a fixture filename to its seeded document.
func demoDocumentID(ctx context.Context, tx *sql.Tx, filename string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `
		SELECT document_id FROM document_sources
		WHERE kind = 'import' AND label = ? AND detail = ?
		ORDER BY document_id LIMIT 1
	`, demoSourceLabel, filename).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("fixture %q is not seeded", filename)
	}
	return id, err
}

// demoVersionParent returns the predecessor and shared family key for a
// fixture that replaces an earlier one, creating the family key on first use.
func demoVersionParent(ctx context.Context, tx *sql.Tx, previous string) (sql.NullInt64, sql.NullString, error) {
	if previous == "" {
		return sql.NullInt64{}, sql.NullString{}, nil
	}
	previousID, err := demoDocumentID(ctx, tx, previous)
	if err != nil {
		return sql.NullInt64{}, sql.NullString{}, err
	}
	var familyKey sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT version_family_key FROM documents WHERE id = ?`, previousID).Scan(&familyKey); err != nil {
		return sql.NullInt64{}, sql.NullString{}, err
	}
	if !familyKey.Valid {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return sql.NullInt64{}, sql.NullString{}, fmt.Errorf("generate version family key: %w", err)
		}
		familyKey = sql.NullString{String: "v:" + hex.EncodeToString(random[:]), Valid: true}
		if _, err := tx.ExecContext(ctx, `UPDATE documents SET version_family_key = ? WHERE id = ?`, familyKey.String, previousID); err != nil {
			return sql.NullInt64{}, sql.NullString{}, err
		}
	}
	return sql.NullInt64{Int64: previousID, Valid: true}, familyKey, nil
}

// makeLinkIngest writes a fixture's named document links, creating each
// link field on first use.
func makeLinkIngest(d *db.DB, now int64) func(context.Context, demo.ManifestFixture) (bool, error) {
	return func(ctx context.Context, f demo.ManifestFixture) (bool, error) {
		fields := make([]string, 0, len(f.Links))
		for field := range f.Links {
			fields = append(fields, field)
		}
		sort.Strings(fields)
		err := d.WriteTx(ctx, func(tx *sql.Tx) error {
			sourceID, err := demoDocumentID(ctx, tx, f.Filename)
			if err != nil {
				return err
			}
			for _, field := range fields {
				targetID, err := demoDocumentID(ctx, tx, f.Links[field])
				if err != nil {
					return err
				}
				var fieldID int64
				if err := tx.QueryRowContext(ctx, `
					INSERT INTO custom_fields(system_id, name, data_type, extra_data, created_at, updated_at)
					VALUES (1, ?, 'documentlink', '{}', ?, ?)
					ON CONFLICT(system_id, name) DO UPDATE SET name = excluded.name
					RETURNING id
				`, field, now, now).Scan(&fieldID); err != nil {
					return err
				}
				if err := customfield.WriteDocumentLinkInTx(ctx, tx, sourceID, fieldID, targetID, false); err != nil {
					return fmt.Errorf("link %q: %w", field, err)
				}
			}
			return nil
		})
		return err == nil, err
	}
}

// demoPresetID names the built-in filing tree whose codes the demo corpus
// manifest uses for fixtures and automations.
const demoPresetID = "household"

// applyDemoTree applies the demo's filing tree once.
func applyDemoTree(ctx context.Context, d *db.DB, log *slog.Logger) error {
	system, err := systems.Get(ctx, d.Read, systems.DefaultID)
	if err != nil {
		return err
	}
	if system.PresetID != "" {
		return nil
	}
	return jd.ApplyPreset(ctx, d, log, demoPresetID, jd.ApplyPresetOpts{SystemID: systems.DefaultID})
}

func makeAutomationIngest(d *db.DB, now int64) func(context.Context, int, demo.ManifestAutomation) (bool, error) {
	return func(ctx context.Context, order int, seed demo.ManifestAutomation) (bool, error) {
		created := false
		err := d.WriteTx(ctx, func(tx *sql.Tx) error {
			var existing int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM automations WHERE system_id=1 AND name = ?`, seed.Name).Scan(&existing)
			switch {
			case err == nil:
				return nil
			case err != sql.ErrNoRows:
				return err
			}

			res, err := tx.ExecContext(ctx, `
				INSERT INTO automations(system_id, name, order_index, enabled, created_at, updated_at)
				VALUES (1, ?, ?, 1, ?, ?)
			`, seed.Name, order, now, now)
			if err != nil {
				return err
			}
			automationID, err := res.LastInsertId()
			if err != nil {
				return err
			}

			filterTagID, err := upsertTag(ctx, tx, seed.Trigger.FilterTag, now)
			if err != nil {
				return err
			}
			filterCorrID, err := upsertCorrespondent(ctx, tx, seed.Trigger.FilterCorrespondent, now)
			if err != nil {
				return err
			}
			triggerType := map[int]string{1: "consumption", 2: "document_added", 3: "document_updated"}[seed.Trigger.Type]
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO automation_triggers(
					automation_id, type, filter_path, filter_filename,
					filter_tag_id, filter_corr_id,
					filter_title_re, filter_content_re, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, automationID, triggerType,
				nullIfEmpty(seed.Trigger.FilterPath), nullIfEmpty(seed.Trigger.FilterFilename),
				nullIfZero(filterTagID), nullableInt64(filterCorrID),
				nullIfEmpty(seed.Trigger.FilterTitleMatching), nullIfEmpty(seed.Trigger.FilterContentMatching), now); err != nil {
				return err
			}

			for i, action := range seed.Actions {
				params, err := resolveDemoActionParams(ctx, tx, action.Params, now)
				if err != nil {
					return fmt.Errorf("action %d: %w", i, err)
				}
				body, err := json.Marshal(params)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO automation_actions(automation_id, order_index, kind, params_json, created_at)
					VALUES (?, ?, ?, ?, ?)
				`, automationID, i, action.Kind, string(body), now); err != nil {
					return err
				}
			}
			created = true
			return nil
		})
		return created, err
	}
}

func resolveDemoActionParams(ctx context.Context, tx *sql.Tx, params map[string]any, now int64) (map[string]any, error) {
	out := make(map[string]any, len(params))
	for key, value := range params {
		out[key] = value
	}
	if names := stringList(out["tags"]); len(names) > 0 {
		ids := make([]int64, 0, len(names))
		for _, name := range names {
			id, err := upsertTag(ctx, tx, name, now)
			if err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		delete(out, "tags")
		out["tag_ids"] = ids
	} else if name, ok := out["tag"].(string); ok && name != "" {
		id, err := upsertTag(ctx, tx, name, now)
		if err != nil {
			return nil, err
		}
		delete(out, "tag")
		out["tag_ids"] = []int64{id}
	}
	if name, ok := out["correspondent"].(string); ok && name != "" {
		id, err := upsertCorrespondent(ctx, tx, name, now)
		if err != nil {
			return nil, err
		}
		delete(out, "correspondent")
		out["correspondent_id"] = id.Int64
	}
	if code, ok := numericInt(out["jd_category_code"]); ok {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM jd_categories WHERE system_id=1 AND code = ?`, code).Scan(&id); err != nil {
			return nil, fmt.Errorf("jd category code %d: %w", code, err)
		}
		delete(out, "jd_category_code")
		out["jd_category_id"] = id
	}
	return out, nil
}

func stringList(value any) []string {
	switch values := value.(type) {
	case []string:
		return values
	case []any:
		out := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok && text != "" {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func numericInt(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		return int(number), true
	default:
		return 0, false
	}
}

func nullIfZero(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func nullableInt64(id sql.NullInt64) any {
	if !id.Valid {
		return nil
	}
	return id.Int64
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}
