// SPDX-License-Identifier: AGPL-3.0-or-later

// Package rescan is the shared pipeline-rescan primitive. Callers
// pick a filter (which docs?) plus a set of current pipeline version
// constants (whose signature counts as "current?"), and Enqueue lands
// one post-ingest job per matching doc into the durable outbox.
//
// CLI previews and approval proposals use the same filters and job
// payloads as transaction-bound document actions. Callers supply pipeline
// versions so this package need not import the processing owners.

package rescan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/jobs"
	"github.com/johnnybravo-xyz/suchi/core/mimeutil"
)

// PostIngestKind mirrors postingest.Kind. Duplicated as a constant
// here so this package doesn't import postingest (see package-doc).
// If postingest.Kind ever changes, this constant must move with it.
const PostIngestKind = "post-ingest"

// OCREngineVision is a manual override, never an archive default.
const OCREngineVision = "vision"

var ErrUnsupportedVisionInput = errors.New("vision OCR requires live, unlocked PDFs or raster images")

// VisionIssues reports only rejected IDs. Selection omits Trash and documents
// outside the system, so absence must not count as eligibility.
func VisionIssues(ids []int64, picks []Row) map[int64]string {
	issues := make(map[int64]string, len(ids))
	for _, id := range ids {
		issues[id] = "unavailable"
	}
	for _, row := range picks {
		format := mimeutil.Lookup(row.MIME)
		switch {
		case row.Encrypted:
			issues[row.ID] = "locked"
		case !format.IsPDF() && !format.IsRasterImage():
			issues[row.ID] = "unsupported_format"
		default:
			delete(issues, row.ID)
		}
	}
	return issues
}

// Recheck the same exclusions when an approved rescan selects its work.
// A document can have been queued or stopped since the proposal was created.
const runnableDocumentWhere = `COALESCE(d.encryption_state, '') != 'encrypted' AND NOT EXISTS (
	SELECT 1 FROM jobs j
	WHERE j.doc_id = d.id AND j.kind = 'post-ingest'
	  AND j.state IN ('pending', 'running', 'dead')
)`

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
	// OnlyRunnable excludes locked documents and unfinished post-ingest jobs
	// from automatic proposals. Explicit rescans do not set this.
	OnlyRunnable bool

	// Engine and language overrides are mutually exclusive and job-local.
	OCREngine    string
	VisionTarget string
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
	ID        int64
	SHA256    string
	Size      int64
	MIME      string
	Encrypted bool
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

// Validate checks filters and per-job overrides before selecting documents.
func (o Options) Validate() error {
	if o.SystemID <= 0 {
		return fmt.Errorf("rescan: system required")
	}
	if o.OCREngine != "" {
		if o.OCREngine != OCREngineVision {
			return fmt.Errorf("rescan: unsupported OCR engine %q", o.OCREngine)
		}
		if len(o.IDs) == 0 || len(o.OCRLanguages) > 0 || o.VisionTarget == "" {
			return fmt.Errorf("rescan: vision OCR requires a target, explicit document IDs and no language override")
		}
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
		       COALESCE(d.mime_type, ''), COALESCE(d.encryption_state, '') = 'encrypted',
		       COALESCE(octet_length(d.content), 0) > 0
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
		if err := rows.Scan(&r.ID, &r.SHA256, &r.Size, &r.MIME, &r.Encrypted, &r.HasContent); err != nil {
			return nil, err
		}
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

// Enqueue selects matching documents and queues one post-ingest job per row.
func Enqueue(ctx context.Context, d *db.DB, opts Options) (int, error) {
	picks, err := Select(ctx, d, opts)
	if err != nil {
		return 0, err
	}
	return EnqueueSelected(ctx, d, opts, picks)
}

// EnqueueSelected queues the exact rows returned by Select with opts, without
// drawing another sample. On failure the count includes only committed batches.
func EnqueueSelected(ctx context.Context, d *db.DB, opts Options, picks []Row) (int, error) {
	if err := opts.Validate(); err != nil {
		return 0, err
	}
	if opts.OCREngine == OCREngineVision && len(VisionIssues(opts.IDs, picks)) != 0 {
		return 0, ErrUnsupportedVisionInput
	}
	const batchSize = 200
	enqueued := 0
	for i := 0; i < len(picks); i += batchSize {
		batch := picks[i:min(i+batchSize, len(picks))]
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
	if opts.OCREngine == OCREngineVision && len(VisionIssues(opts.IDs, picks)) != 0 {
		return 0, ErrUnsupportedVisionInput
	}
	if err := enqueueRows(ctx, tx, opts, picks); err != nil {
		return 0, err
	}
	return len(picks), nil
}

// EnqueueBulkInTx returns per-ID exclusions for an explicit selection. Vision
// is all-or-nothing, including when the caller has already refused an ID.
func EnqueueBulkInTx(ctx context.Context, tx *sql.Tx, opts Options, refused bool) (map[int64]string, error) {
	// Empty IDs in selectRows would select the entire filing system.
	if len(opts.IDs) == 0 {
		return nil, nil
	}
	picks, err := selectRows(ctx, tx, opts)
	if err != nil {
		return nil, err
	}
	if opts.OCREngine == OCREngineVision {
		issues := VisionIssues(opts.IDs, picks)
		if refused || len(issues) > 0 {
			for _, id := range opts.IDs {
				if issues[id] == "" {
					issues[id] = "not_queued"
				}
			}
			return issues, nil
		}
	} else if len(picks) < len(opts.IDs) {
		missing := make(map[int64]string)
		for _, id := range opts.IDs {
			missing[id] = "unavailable"
		}
		for _, row := range picks {
			delete(missing, row.ID)
		}
		return missing, enqueueRows(ctx, tx, opts, picks)
	}
	return nil, enqueueRows(ctx, tx, opts, picks)
}

func enqueueRows(ctx context.Context, tx *sql.Tx, opts Options, picks []Row) error {
	for _, row := range picks {
		payload, err := json.Marshal(struct {
			SHA256       string   `json:"sha256"`
			Size         int64    `json:"size"`
			MIME         string   `json:"mime_type"`
			OCREngine    string   `json:"ocr_engine,omitempty"`
			VisionTarget string   `json:"vision_target,omitempty"`
			OCRLanguages []string `json:"ocr_languages,omitempty"`
		}{row.SHA256, row.Size, row.MIME, opts.OCREngine, opts.VisionTarget, opts.OCRLanguages})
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
		b.WriteString(" AND COALESCE(octet_length(d.content), 0) = 0")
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

// CountStale includes all live documents, even those not eligible for a proposal.
func CountStale(ctx context.Context, d *db.DB, systemID int64, kind string, current int) (int, error) {
	col, _, ok := staleColumn(Options{Stale: kind})
	if !ok {
		return 0, fmt.Errorf("rescan: unknown kind %q", kind)
	}
	var n int
	err := d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM documents d
		WHERE d.system_id = ? AND d.trashed_at IS NULL AND d.`+col+` < ?`, systemID, current).Scan(&n)
	return n, err
}

// CountProposalStale counts results eligible for an automatic upgrade
// proposal. Documents already represented by an unfinished post-ingest job
// are new or already need attention, not candidates for a second prompt.
// LLM version 0 means no successful classifier run, not an older result.
func CountProposalStale(ctx context.Context, d *db.DB, systemID int64, kind string, current int) (int, error) {
	where, args, err := proposalWhere(systemID, kind, current)
	if err != nil {
		return 0, err
	}
	var n int
	err = d.Read.QueryRowContext(ctx, `SELECT COUNT(*) FROM documents d WHERE `+where, args...).Scan(&n)
	return n, err
}

// ProposalTargets returns a deterministic, bounded preview using the exact
// eligibility predicate used by CountProposalStale.
func ProposalTargets(ctx context.Context, d *db.DB, systemID int64, kind string, current, limit int) ([]ProposalTarget, error) {
	if limit <= 0 {
		return []ProposalTarget{}, nil
	}
	where, args, err := proposalWhere(systemID, kind, current)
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

func proposalWhere(systemID int64, kind string, current int) (string, []any, error) {
	col, _, ok := staleColumn(Options{Stale: kind})
	if !ok {
		return "", nil, fmt.Errorf("rescan: unknown kind %q", kind)
	}
	where := `d.system_id = ? AND d.trashed_at IS NULL AND d.` + col + ` < ?`
	args := []any{systemID, current}
	if kind == "llm" {
		where += ` AND d.pipeline_version_llm >= 1`
	}
	return where + ` AND ` + runnableDocumentWhere, args, nil
}
