// SPDX-License-Identifier: AGPL-3.0-or-later

// Package rescan is the shared pipeline-rescan primitive. Callers
// pick a filter (which docs?) plus a set of current pipeline version
// constants (whose signature counts as "current?"), and Enqueue lands
// one post-ingest job per matching doc into the durable outbox.
//
// Two callers today: the `suchi rescan` CLI (distro/cmd/suchi/) and
// the `rescan_enqueue` approvals-engine handler (this package's own
// handler.go). Sharing the enqueue path is why this package exists —
// the filter surface and job-payload shape stay in one place.
//
// Design principle: this package doesn't import
// core/pipeline/postingest — postingest imports us (via the handler
// registration in main.go). Version constants come from the caller
// as an Options field, breaking the cycle without magic.

package rescan

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/jobs"
)

// PostIngestKind mirrors postingest.Kind. Duplicated as a constant
// here so this package doesn't import postingest (see package-doc).
// If postingest.Kind ever changes, this constant must move with it.
const PostIngestKind = "post-ingest"

// runnableDocumentWhere is shared by automatic proposal counting and the
// approval handler's eventual selection. Encrypted PDFs cannot advance their
// pipeline versions until a password is supplied, so proposing them creates a
// rescan loop with no possible successful outcome.
const runnableDocumentWhere = `COALESCE(d.encryption_state, '') != 'encrypted'`

// Options is the filter + version snapshot passed by callers.
// Every filter field is optional; the empty Options selects every
// live doc (rare — usually paired with at least one filter).
type Options struct {
	SystemID int64
	// Selection filters — combined with AND.
	Stale         string        // "ocr" | "llm" | "content" | ""
	IDs           []int64       // explicit id list; empty = no filter
	JDCategory    int64         // 0 = no filter
	Tag           string        // by name; empty = no filter
	Correspondent string        // by name; empty = no filter
	OlderThan     time.Duration // 0 = no filter
	NewerThan     time.Duration // 0 = no filter
	OnlyFailed    bool
	OnlyNoOCR     bool
	SampleSize    int // 0 = no cap; otherwise cap the matched set to N random picks
	// MinimumVersion narrows a stale-pipeline selection to documents that
	// have already completed at least this pipeline version. Automatic LLM
	// upgrade proposals set this to 1 so enabling the classifier does not
	// reinterpret never-classified documents as stale results.
	MinimumVersion int
	// OnlyRunnable excludes documents parked behind an operator action such as
	// PDF decryption. Automatic proposals set this; explicit CLI rescans do not.
	OnlyRunnable bool

	// OCRLanguages overrides the archive languages for this rescan only.
	OCRLanguages []string

	// Pipeline version constants at the caller's binary. Passed in
	// so this package doesn't import postingest or the LLM plugin.
	OCRVersion     int
	LLMVersion     int
	ContentVersion int
}

// Row is the projection Enqueue reads for each picked doc. Exported
// so the CLI can share the same struct for its preview output —
// otherwise there'd be two Row types and one would drift.
type Row struct {
	ID     int64
	SHA256 string
	Size   int64
	MIME   string
	// HasContent — used by the CLI's --estimate to guess whether a
	// doc still needs OCR or is content-populated already.
	HasContent bool
}

// ProposalTarget is the bounded document preview attached to a rescan
// approval. Titles are displayed as document links in the approval details.
type ProposalTarget struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

// Validate returns an error if Options carries a nonsense
// combination — currently just an unknown --stale kind. Kept as a
// separate step so callers can print a nice usage message before
// Enqueue would otherwise no-op silently.
func (o Options) Validate() error {
	if o.SystemID <= 0 {
		return fmt.Errorf("rescan: system required")
	}
	switch o.Stale {
	case "", "ocr", "llm", "content":
		return nil
	}
	return fmt.Errorf("rescan: --stale must be ocr|llm|content (got %q)", o.Stale)
}

// Select fetches the filtered set of doc rows from the read pool.
// Shared with the CLI so its preview + estimate see the same set
// Enqueue is about to write.
func Select(ctx context.Context, d *db.DB, opts Options) ([]Row, error) {
	return selectRows(ctx, d.Read, opts)
}

func selectRows(ctx context.Context, q systems.Queryer, opts Options) ([]Row, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	where, args := buildFilters(opts)
	rows, err := q.QueryContext(ctx, `
		SELECT d.id, COALESCE(d.original_blob, ''), COALESCE(d.original_size, 0),
		       COALESCE(d.mime_type, ''),
		       CASE WHEN COALESCE(d.content, '') = '' THEN 0 ELSE 1 END
		FROM documents d
		WHERE d.trashed_at IS NULL`+where+`
		ORDER BY d.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Row
	var matched int64
	for rows.Next() {
		var r Row
		var hasContent int
		if err := rows.Scan(&r.ID, &r.SHA256, &r.Size, &r.MIME, &hasContent); err != nil {
			return nil, err
		}
		r.HasContent = hasContent == 1
		if opts.SampleSize <= 0 {
			out = append(out, r)
			continue
		}

		matched++
		if len(out) < opts.SampleSize {
			out = append(out, r)
			continue
		}

		// Algorithm R gives every matching row an equal chance using O(sample) memory.
		if pick := rand.Int63n(matched); pick < int64(opts.SampleSize) {
			out[int(pick)] = r
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Randomize the bounded sample's presentation order, as before.
	if opts.SampleSize > 0 && matched > int64(opts.SampleSize) {
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	return out, nil
}

// Enqueue selects the doc set and lands one post-ingest job per row
// in the durable outbox. Batched at 200/tx so a crash mid-run leaves
// a consistent state — jobs resume from where the last commit
// landed, matching the outbox invariants a fresh upload relies on.
//
// Returns the number of jobs enqueued.
func Enqueue(ctx context.Context, d *db.DB, opts Options) (int, error) {
	picks, err := Select(ctx, d, opts)
	if err != nil {
		return 0, err
	}
	if len(picks) == 0 {
		return 0, nil
	}
	const batchSize = 200
	enqueued := 0
	for i := 0; i < len(picks); i += batchSize {
		end := i + batchSize
		if end > len(picks) {
			end = len(picks)
		}
		batch := picks[i:end]
		if err := d.WriteTx(ctx, func(tx *sql.Tx) error {
			return enqueueRows(ctx, tx, opts, batch)
		}); err != nil {
			return enqueued, fmt.Errorf("enqueue batch %d: %w", i/batchSize, err)
		}
		enqueued += len(batch)
	}
	return enqueued, nil
}

// EnqueueInTx keeps authorization, selection and outbox writes in one writer turn.
func EnqueueInTx(ctx context.Context, tx *sql.Tx, opts Options) (int, error) {
	picks, err := selectRows(ctx, tx, opts)
	if err != nil {
		return 0, err
	}
	if err := enqueueRows(ctx, tx, opts, picks); err != nil {
		return 0, err
	}
	return len(picks), nil
}

func enqueueRows(ctx context.Context, tx *sql.Tx, opts Options, picks []Row) error {
	for _, row := range picks {
		payload, err := json.Marshal(struct {
			SHA256       string   `json:"sha256"`
			Size         int64    `json:"size"`
			MIME         string   `json:"mime_type"`
			OCRLanguages []string `json:"ocr_languages,omitempty"`
		}{row.SHA256, row.Size, row.MIME, opts.OCRLanguages})
		if err != nil {
			return err
		}
		if err := jobs.Enqueue(ctx, tx, PostIngestKind, row.ID, opts.SystemID, string(payload)); err != nil {
			return err
		}
	}
	return nil
}

// buildFilters always selects one system and adds the optional document filters.
func buildFilters(opts Options) (string, []any) {
	var b strings.Builder
	b.WriteString(" AND d.system_id = ?")
	args := []any{opts.SystemID}

	if col, cur, ok := staleColumn(opts); ok {
		b.WriteString(" AND d." + col + " < ?")
		args = append(args, cur)
		if opts.MinimumVersion > 0 {
			b.WriteString(" AND d." + col + " >= ?")
			args = append(args, opts.MinimumVersion)
		}
	}
	if opts.OnlyRunnable {
		b.WriteString(" AND " + runnableDocumentWhere)
	}
	if len(opts.IDs) > 0 {
		// Explicit id list — used by the SPA's rescan bulk action.
		// Combines with trashed_at IS NULL so trashed picks silently drop.
		b.WriteString(" AND d.id IN (")
		for i, id := range opts.IDs {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString("?")
			args = append(args, id)
		}
		b.WriteString(")")
	}
	if opts.JDCategory > 0 {
		b.WriteString(" AND d.jd_category_id = ?")
		args = append(args, opts.JDCategory)
	}
	if opts.Tag != "" {
		b.WriteString(` AND EXISTS (SELECT 1 FROM document_tags dt JOIN tags t ON t.id = dt.tag_id
			WHERE dt.document_id = d.id AND t.name = ?)`)
		args = append(args, opts.Tag)
	}
	if opts.Correspondent != "" {
		b.WriteString(` AND EXISTS (SELECT 1 FROM document_correspondents dc
			JOIN correspondents c ON c.id = dc.correspondent_id
			WHERE dc.document_id = d.id AND c.name = ?)`)
		args = append(args, opts.Correspondent)
	}
	if opts.OlderThan > 0 {
		b.WriteString(" AND d.created_at < ?")
		args = append(args, time.Now().Add(-opts.OlderThan).Unix())
	}
	if opts.NewerThan > 0 {
		b.WriteString(" AND d.created_at > ?")
		args = append(args, time.Now().Add(-opts.NewerThan).Unix())
	}
	if opts.OnlyFailed {
		b.WriteString(` AND EXISTS (SELECT 1 FROM jobs j
			WHERE j.doc_id = d.id AND j.kind = 'post-ingest' AND j.state = 'dead')`)
	}
	if opts.OnlyNoOCR {
		b.WriteString(" AND COALESCE(d.content, '') = ''")
	}
	return b.String(), args
}

// staleColumn maps a Stale filter value to (column, currentVersion,
// found?). Returns ok=false when Stale is empty.
func staleColumn(opts Options) (string, int, bool) {
	switch opts.Stale {
	case "ocr":
		return "pipeline_version_ocr", opts.OCRVersion, true
	case "content":
		return "pipeline_version_content", opts.ContentVersion, true
	case "llm":
		return "pipeline_version_llm", opts.LLMVersion, true
	}
	return "", 0, false
}

// CountStale returns how many live docs' pipeline_version_<kind> is
// behind the given current version. Used by the boot-time detector
// in detect.go — the tasks-inbox proposal only surfaces when > 0.
func CountStale(ctx context.Context, d *db.DB, systemID int64, kind string, current int) (int, error) {
	return countStale(ctx, d, systemID, kind, current, 0, false)
}

// CountProposalStale counts results eligible for an automatic upgrade
// proposal. Documents already represented by an unfinished post-ingest job
// are new or already need attention, not candidates for a second prompt.
// LLM version 0 means no successful classifier run, not an older result.
func CountProposalStale(ctx context.Context, d *db.DB, systemID int64, kind string, current int) (int, error) {
	minimum := 0
	if kind == "llm" {
		minimum = 1
	}
	return countStale(ctx, d, systemID, kind, current, minimum, true)
}

// ProposalTargets returns a deterministic, bounded preview using the exact
// eligibility predicate used by CountProposalStale.
func ProposalTargets(ctx context.Context, d *db.DB, systemID int64, kind string, current, limit int) ([]ProposalTarget, error) {
	if limit <= 0 {
		return []ProposalTarget{}, nil
	}
	minimum := 0
	if kind == "llm" {
		minimum = 1
	}
	where, args, err := proposalWhere(systemID, kind, current, minimum)
	if err != nil {
		return nil, err
	}
	args = append(args, limit)
	rows, err := d.Read.QueryContext(ctx, `
		SELECT d.id, COALESCE(d.title, '')
		FROM documents d
		WHERE `+where+`
		ORDER BY d.id
		LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := []ProposalTarget{}
	for rows.Next() {
		var target ProposalTarget
		if err := rows.Scan(&target.ID, &target.Title); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

func countStale(ctx context.Context, d *db.DB, systemID int64, kind string, current, minimum int, proposal bool) (int, error) {
	if proposal {
		where, args, err := proposalWhere(systemID, kind, current, minimum)
		if err != nil {
			return 0, err
		}
		var n int
		err = d.Read.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM documents d WHERE `+where, args...).Scan(&n)
		return n, err
	}
	col, _, ok := staleColumn(Options{Stale: kind})
	if !ok {
		return 0, fmt.Errorf("rescan: unknown kind %q", kind)
	}
	query := `SELECT COUNT(*) FROM documents d WHERE d.system_id = ? AND d.trashed_at IS NULL AND d.` + col + ` < ?`
	args := []any{systemID, current}
	if minimum > 0 {
		query += ` AND d.` + col + ` >= ?`
		args = append(args, minimum)
	}
	var n int
	err := d.Read.QueryRowContext(ctx, query, args...).Scan(&n)
	return n, err
}

func proposalWhere(systemID int64, kind string, current, minimum int) (string, []any, error) {
	col, _, ok := staleColumn(Options{Stale: kind})
	if !ok {
		return "", nil, fmt.Errorf("rescan: unknown kind %q", kind)
	}
	where := `d.system_id = ? AND d.trashed_at IS NULL AND d.` + col + ` < ?`
	args := []any{systemID, current}
	if minimum > 0 {
		where += ` AND d.` + col + ` >= ?`
		args = append(args, minimum)
	}
	where += ` AND ` + runnableDocumentWhere + ` AND NOT EXISTS (
		SELECT 1 FROM jobs j
		 WHERE j.doc_id = d.id
		   AND j.kind = 'post-ingest'
		   AND j.state IN ('pending', 'running', 'dead')
	)`
	return where, args, nil
}
