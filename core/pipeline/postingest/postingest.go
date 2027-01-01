// SPDX-License-Identifier: AGPL-3.0-or-later

// Package postingest runs extraction, classification, and rendering after a
// document lands. Optional external tools degrade to storing the original.
package postingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/asn"
	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/automations"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	suchicrypto "github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/customfield"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/documentstate"
	ingestmeta "github.com/johnnybravo-xyz/suchi/core/ingest"
	"github.com/johnnybravo-xyz/suchi/core/jobs"
	"github.com/johnnybravo-xyz/suchi/core/lang"
	"github.com/johnnybravo-xyz/suchi/core/mimeutil"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/anydoc"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/barcode"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/djvu"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/docsplit"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/eml"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/httpocr"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/imgpdf"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/msg"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/ocrmypdf"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/pageanalyze"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/pdfinspector"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/preconsume"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/qpdf"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/tessocr"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/thumb"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/visionocr"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/zugferd"
	renderpaths "github.com/johnnybravo-xyz/suchi/core/render/paths"
	"github.com/johnnybravo-xyz/suchi/core/render/view"
	"github.com/johnnybravo-xyz/suchi/core/taxonomy"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

// postIngestPayload carries job-local inputs from intake, rescans and PDF splits.
type postIngestPayload struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	MIME   string `json:"mime_type"`

	// Consumption-trigger context. Producers populate whichever of
	// these they have; automations.ApplyOnConsumption filters against
	// them. Zero values disable the corresponding filter.
	Filename           string `json:"filename,omitempty"`     // upload multipart / basename of source path
	SourcePath         string `json:"source_path,omitempty"`  // absolute path when the doc came from fs-watch
	MailRuleID         int64  `json:"mail_rule_id,omitempty"` // set by mail-intake plugins that own a rule id
	SkipMarkerPlanning bool   `json:"skip_marker_planning,omitempty"`
	ProtectFirstPage   bool   `json:"protect_first_page,omitempty"`
	EmailFilesOnly     bool   `json:"email_files_only,omitempty"`
	FirstImport        bool   `json:"first_import,omitempty"`

	AcceptedOCRSHA256 string `json:"accepted_ocr_sha256,omitempty"`

	OCRLanguages []string `json:"ocr_languages,omitempty"`
	OCREngine    string   `json:"ocr_engine,omitempty"`
	VisionTarget string   `json:"vision_target,omitempty"`
	vision       visionocr.Options

	visionAttempted bool
}

// PostClassifyKind is the job kind the LLM classifier plugin's Subscriber
// picks up. Post-ingest enqueues one at the tail of Handle when the live
// classifier state reports enabled.
const PostClassifyKind = "post-classify"

// Kind is the job.kind value the outbox uses.
const Kind = "post-ingest"

// Pipeline versions. Written on every documents.content update so
// `suchi rescan --stale <kind>` can pick out docs that lag the
// current binary's signature. Bump the relevant constant here when
// a pipeline change would produce a materially different output.
//
// PipelineVersionContent — the qpdf → pdftotext / OCR chain. Bump
//
//	when the OCR engine changes, when a new content extractor lands,
//	or when the archive-blob renderer's semantics shift.
//
// PipelineVersionOCR     — narrower: OCR-specific. Bump when swapping
//
//	OCR engine or tesseract data.
//
// Zero (the schema default on ADD COLUMN) means "never processed by
// this pipeline" — a fresh row before its first post-ingest tick.
const (
	PipelineVersionContent = 3
	PipelineVersionOCR     = 3
)

// ContentLimits carries the per-format byte caps applied when writing
// documents.content. Zero-valued entries fall back to the extractor's
// package-level DefaultMaxTextBytes.
type ContentLimits struct {
	PDF    int64
	AnyDoc int64
	DjVu   int64
}

// OCR engine selectors. "auto" prefers tessocr when its binaries are on PATH,
// else falls back to ocrmypdf.
const (
	OCREngineAuto      = "auto"
	OCREngineTesseract = "tesseract"
	OCREngineOCRmyPDF  = "ocrmypdf"
	OCREngineHTTP      = "http"
	OCREngineVision    = "vision" // not part of the ordinary engine list
)

// Handler chains qpdf → pdf-inspector → ocrmypdf, updates the
// documents row with content + optional archive_blob, runs the
// automations, refreshes the rendered-view symlink, and
// (when classifyEnabled returns true) hands off to the LLM classifier via a
// post-classify job.
type Handler struct {
	db              *db.DB
	actions         *automations.Registry
	cas             *blob.CAS
	log             *slog.Logger
	langs           []string
	langChain       *lang.Chain     // optional — nil = language detection is a no-op
	render          *view.Renderer  // optional — nil disables rendered-view
	classifyEnabled func() bool     // optional live classifier state
	languageState   func() []string // optional live OCR-language state
	limits          ContentLimits
	ocrEngineNames  []string
	httpOCR         httpocr.Options
	visionOCR       func(context.Context) (visionocr.Options, error)
	scanBlank       ScanBlank
	scanSplit       ScanSplit
	scanSplitState  func() ScanSplit // optional live marker-analysis state
	decrypt         Decrypt
	preConsume      string // path to optional user script; empty → skip
	convertMSG      func(context.Context, io.Reader, *slog.Logger, msg.Options) (*msg.Result, error)
}

// Decrypt carries the per-Handler configuration for password-protected
// document handling. Zero-value = decrypt attempts still happen with
// the empty password (the common owner-restrictions case) but no
// operator-supplied candidates are consulted.
type Decrypt struct {
	// Key is the AEAD key used to open sealed passwords from the
	// decryption_passwords table. When nil, learned passwords are
	// skipped and only PasswordsFile candidates are tried.
	Key *suchicrypto.AEADKey
	// PasswordsFile is an optional path to a newline-separated list
	// of candidate passwords. Blank lines and lines starting with '#'
	// are skipped. Loaded lazily per-ingest so operators can update
	// the file without restarting suchi.
	PasswordsFile string
}

// ScanBlank carries the per-Handler configuration for blank-page
// detection + removal. Zero WhitenessThreshold falls through to
// pageanalyze's default (0.995).
type ScanBlank struct {
	Enabled            bool
	WhitenessThreshold float64
}

// ScanSplit carries the per-Handler configuration for legacy disposable
// separators and retained archive-serial-number QR labels.
type ScanSplit struct {
	Enabled   bool
	Token     string
	DPI       int
	ASNMode   string
	ASNPrefix string
}

// Option configures a Handler. Zero-arg New() → sane defaults;
// caller layers overrides via With*() helpers.
type Option func(*Handler)

// WithLanguages sets the tesseract language codes for the OCR path.
// Empty or nil is a no-op (keeps the default ["eng"]).
func WithLanguages(langs []string) Option {
	return func(h *Handler) {
		if len(langs) > 0 {
			h.langs = langs
		}
	}
}

// WithLanguageState supplies the OCR languages at job execution time. It is
// used by the setup preferences reloader so future documents pick up a saved
// language change immediately.
func WithLanguageState(languages func() []string) Option {
	return func(h *Handler) { h.languageState = languages }
}

// WithRenderer wires in a rendered-view projection. Absent (nil) →
// no symlink tree is refreshed; useful for bare-metal or test setups.
func WithRenderer(r *view.Renderer) Option {
	return func(h *Handler) { h.render = r }
}

// WithLanguageChain wires in a language-detection chain (see
// core/lang). Detectors run at post-content time and stamp the
// dominant language onto documents.languages when confidence
// clears the built-in threshold. A nil chain (or an empty one)
// makes the detection step a no-op — the LLM classifier plugin
// can still write documents.languages on its own if enabled.
func WithLanguageChain(c *lang.Chain) Option {
	return func(h *Handler) { h.langChain = c }
}

// WithLLMClassifier tells post-ingest to enqueue a post-classify job
// after content lands. Pass true only when an llm-classifier plugin
// is actually registered on the dispatcher — otherwise the job goes
// dead.
func WithLLMClassifier(enabled bool) Option {
	return func(h *Handler) { h.classifyEnabled = func() bool { return enabled } }
}

// WithLLMClassifierState wires a live enabled check. Unlike the static option,
// this lets the setup API activate or disable classification without replacing
// the post-ingest handler.
func WithLLMClassifierState(enabled func() bool) Option {
	return func(h *Handler) { h.classifyEnabled = enabled }
}

// WithContentLimits pins the per-format extraction caps. Zero-valued
// entries fall through to each extractor's package default.
func WithContentLimits(l ContentLimits) Option {
	return func(h *Handler) { h.limits = l }
}

// WithOCREngines sets the ordered OCR fallback list. An empty list leaves the
// local "auto" default in place.
func WithOCREngines(engines []string) Option {
	return func(h *Handler) {
		if len(engines) > 0 {
			h.ocrEngineNames = append([]string(nil), engines...)
		}
	}
}

// WithHTTPOCR supplies the validated external OCR endpoint and secret.
func WithHTTPOCR(opts httpocr.Options) Option {
	return func(h *Handler) { h.httpOCR = opts }
}

// WithVisionOCR supplies the current provider and its image transfer policy.
func WithVisionOCR(resolve func(context.Context) (visionocr.Options, error)) Option {
	return func(h *Handler) { h.visionOCR = resolve }
}

// WithScanBlank enables/tunes blank-page detection. When Enabled=true,
// post-ingest runs pageanalyze after qpdf normalize and trims blank
// pages from the working copy before pdf-inspector + OCR. The CAS
// original is never touched.
func WithScanBlank(cfg ScanBlank) Option {
	return func(h *Handler) { h.scanBlank = cfg }
}

// WithPreConsume enables the optional operator-defined pre-consume
// script. Empty path disables the feature entirely. When set,
// post-ingest hands the doc's bytes to the script BEFORE any built-in
// format-specific logic runs; the script can rewrite bytes and/or
// emit tags/custom-fields via a stdout JSON envelope.
func WithPreConsume(path string) Option {
	return func(h *Handler) { h.preConsume = path }
}

// WithDecrypt wires in the AEAD key + passwords-file location that
// post-ingest uses when a PDF returns qpdf.NeedsPassword. Absent → the
// empty-password path still runs (owner-restrictions unlock) but no
// candidate passwords are tried, and encrypted-with-real-password
// PDFs land in encryption_state='encrypted' with the operator asked
// to supply the password via the API/UI.
func WithDecrypt(cfg Decrypt) Option {
	return func(h *Handler) { h.decrypt = cfg }
}

// WithScanSplit configures legacy separator and ASN-label analysis. A PDF is
// scanned once when either marker family is enabled.
func WithScanSplit(cfg ScanSplit) Option {
	return func(h *Handler) { h.scanSplit = cfg }
}

// WithScanSplitState supplies marker-analysis configuration at job execution
// time so future documents can pick up saved settings without a restart.
func WithScanSplitState(state func() ScanSplit) Option {
	return func(h *Handler) { h.scanSplitState = state }
}

// New builds a Handler ready to register with a Dispatcher. The
// required dependencies (db, cas, actions, log) covers what every branch needs; every
// other knob is an Option. Zero options → English OCR, no renderer,
// no LLM handoff, extractor defaults, OCR engine "auto".
func New(d *db.DB, cas *blob.CAS, actions *automations.Registry, log *slog.Logger, opts ...Option) *Handler {
	h := &Handler{
		db:             d,
		actions:        actions,
		cas:            cas,
		log:            log.With("component", "post-ingest"),
		langs:          []string{"eng"},
		ocrEngineNames: []string{OCREngineAuto},
		convertMSG:     msg.Convert,
	}
	for _, o := range opts {
		o(h)
	}
	return h
}

// Kinds implements pluginapi.Subscriber.
func (h *Handler) Kinds() []string { return []string{Kind} }

// Handle runs the pipeline. Errors bubble up to the dispatcher's
// backoff/retry loop; a persistent error (5 attempts) parks the job
// in state=dead and shows up in /api/tasks/.
func (h *Handler) Handle(ctx context.Context, e pluginapi.Event) (result error) {
	log := h.log.With("doc_id", e.DocID)
	job, err := decodePostIngestPayload(e.Payload)
	if err != nil {
		return fmt.Errorf("%w: invalid post-ingest payload", jobs.ErrTerminal)
	}
	if job.AcceptedOCRSHA256 != "" {
		// Duplicate uploads add sources without superseding the accepted text.
		var content []byte
		err := h.db.Read.QueryRowContext(ctx, `SELECT content FROM documents
			WHERE id=? AND system_id=? AND trashed_at IS NULL`, e.DocID, e.SystemID).Scan(&content)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(content)) != job.AcceptedOCRSHA256 {
			return nil
		}
		return h.finishContent(ctx, log, e.DocID, OCREngineVision, false)
	}
	// A retry after either manual or automatic Vision would resend every page.
	defer func() {
		if result != nil && job.visionAttempted && ctx.Err() == nil && !errors.Is(result, jobs.ErrTerminal) {
			result = fmt.Errorf("%w: %w", jobs.ErrTerminal, result)
		}
	}()
	if job.OCREngine != "" {
		if job.OCREngine != OCREngineVision || job.OCRLanguages != nil {
			return fmt.Errorf("%w: invalid OCR override", jobs.ErrTerminal)
		}
		if h.visionOCR == nil {
			return fmt.Errorf("%w: vision OCR is not configured", jobs.ErrTerminal)
		}
		job.vision, err = h.visionOCR(ctx)
		if err != nil {
			return err
		}
		if job.vision.Model == "" || job.vision.Target() != job.VisionTarget {
			return fmt.Errorf("%w: vision OCR settings changed; rescan again", jobs.ErrTerminal)
		}
	}
	skipMarkerPlanning := job.SkipMarkerPlanning
	scanSplit := h.scanSplit
	if h.scanSplitState != nil {
		scanSplit = h.scanSplitState()
	}

	if complete, err := h.completedFanout(ctx, e.DocID); err != nil {
		return fmt.Errorf("check completed fanout: %w", err)
	} else if complete {
		return nil
	}

	var (
		input             documentInput
		inputLoaded       bool
		origBytes         []byte
		mime              string
		mimeCommitted     bool
		preflightPDFBytes []byte
		protectedPages    []int
		bodyRewritten     bool
	)
	if job.ProtectFirstPage {
		protectedPages = []int{1}
	}

	// ASN-enabled PDFs are validated from immutable accepted bytes before any
	// automation, pre-consume metadata, MIME, or decryption state mutation.
	if asnPreflightEnabled(scanSplit) && !skipMarkerPlanning {
		input, err = h.loadDoc(ctx, e.DocID)
		if err != nil {
			return fmt.Errorf("load doc: %w", err)
		}
		inputLoaded = true
		origBytes, err = h.readBlob(input.OriginalBlob)
		if err != nil {
			return fmt.Errorf("cas get %s: %w", input.OriginalBlob, err)
		}
		mime = mimeutil.RefineByContent(input.MIME, origBytes)
		if strings.HasPrefix(strings.ToLower(mime), "application/pdf") {
			var handled bool
			var plan *docsplit.Result
			preflightPDFBytes, plan, handled, err = h.preflightPDF(
				ctx, log, e.DocID, input, origBytes, mime, &job, scanSplit,
			)
			if err != nil {
				return err
			}
			if handled {
				return nil
			}
			mimeCommitted = true
			if plan != nil && len(plan.Segments) == 1 && plan.Segments[0].MarkerPage > 0 {
				protectedPages = []int{plan.Segments[0].MarkerPage}
			}
		}
	}

	// Each ordinary document and each selected split child runs consumption
	// automations exactly once. A combined ASN batch returns above before here.
	consCtx := automations.Context{Filename: job.Filename, SourcePath: job.SourcePath, MailRuleID: job.MailRuleID}
	if err := automations.ApplyOnConsumption(ctx, h.db, h.actions, log, e.DocID, consCtx); err != nil {
		return fmt.Errorf("consumption automations: %w", err)
	}

	if !inputLoaded {
		input, err = h.loadDoc(ctx, e.DocID)
		if err != nil {
			return fmt.Errorf("load doc: %w", err)
		}
		origBytes, err = h.readBlob(input.OriginalBlob)
		if err != nil {
			return fmt.Errorf("cas get %s: %w", input.OriginalBlob, err)
		}
		mime = input.MIME
	}

	// Mail headers can label a real PDF as "bin" or octet-stream. ASN
	// preflight commits this only after marker validation; other paths retain
	// the previous automation-before-MIME-write order.
	if refined := mimeutil.RefineByContent(mime, origBytes); refined != mime {
		if !mimeCommitted {
			result, err := h.db.ExecWrite(ctx, `
				UPDATE documents SET mime_type = ?, updated_at = ?
				WHERE id = ? AND original_blob = ? AND trashed_at IS NULL
			`, refined, time.Now().Unix(), e.DocID, input.OriginalBlob)
			if err != nil {
				return fmt.Errorf("refine source MIME: %w", err)
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return fmt.Errorf("refine source MIME: document changed or unavailable (rows=%d, err=%v)", n, err)
			}
			log.Info("post-ingest.mime.refined", "previous_mime", mime, "mime", refined)
		}
		mime = refined
	}

	// Optional operator pre-consume hook. For a fanout it runs independently
	// in each child; the combined staging parent never reaches this point.
	if h.preConsume != "" {
		pc, err := preconsume.Run(ctx, origBytes, preconsume.Document{
			ID:         e.DocID,
			MIME:       mime,
			Filename:   consCtx.Filename,
			OwnerEmail: input.OwnerEmail,
		}, log,
			preconsume.Options{Script: h.preConsume})
		if err != nil {
			log.Warn("post-ingest.preconsume.error", "err", err.Error())
		} else if !pc.Skipped {
			if len(pc.WorkingBytes) > 0 {
				log.Info("post-ingest.preconsume.body_rewritten",
					"input_bytes", len(origBytes), "output_bytes", len(pc.WorkingBytes))
				origBytes = pc.WorkingBytes
				bodyRewritten = true
				protectedPages = nil
			}
			if len(pc.Tags) > 0 || len(pc.CustomFields) > 0 {
				if err := h.applyPreConsumeMetadata(ctx, e.DocID, pc.Tags, pc.CustomFields); err != nil {
					log.Warn("post-ingest.preconsume.apply_metadata", "err", err.Error())
				}
			}
		}
	}
	format := mimeutil.Lookup(mime)
	if job.OCREngine == OCREngineVision && !format.IsPDF() && !format.IsRasterImage() {
		return fmt.Errorf("%w: vision OCR requires a PDF or raster image", jobs.ErrTerminal)
	}

	// Outlook .msg path: convert to RFC 822 via msgconvert, then fall
	// through to the same handleEmail() as .eml so Message-Id dedup,
	// attachment fanout, and correspondent inheritance work identically.
	// When msgconvert isn't installed, Skipped=true and
	// the doc stays as an opaque blob — same fallback shape as djvu.
	if format.IsOutlook() {
		res, mErr := h.convertMSG(ctx, bytes.NewReader(origBytes), log, msg.Options{})
		if mErr != nil {
			return fmt.Errorf("msg: %w", mErr)
		}
		if res.Skipped || len(res.EML) == 0 {
			log.Info("post-ingest.route.msg.skipped", "reason", res.StderrTail)
			note := "msgconvert: " + firstNonEmpty(res.StderrTail, "not available")
			if err := h.updateDoc(ctx, e.DocID, "", note, "", 0); err != nil {
				return err
			}
			return h.postContentSteps(ctx, log, e.DocID, "")
		}
		log.Info("post-ingest.route.msg", "eml_bytes", len(res.EML),
			"took", res.Duration.String())
		// Route the converted working bytes through the EML parser without
		// changing the source MIME. original_blob still contains CFB bytes.
		mime = mimeutil.MessageRFC822
		format = mimeutil.Lookup(mime)
		origBytes = res.EML
		// Fall through to the shared EML path.
	}

	// Email path: parse the .eml, set title/correspondent/date on the
	// parent doc, fan out one child doc per attachment. See
	// core/pipeline/eml/ for the parser + docs/formats.mdx#email.
	if format.IsEmail() {
		retired, err := h.handleEmail(ctx, log, e.DocID, origBytes, &job)
		if err != nil {
			return fmt.Errorf("email: %w", err)
		}
		if retired {
			// Duplicate and files-only source rows are staging documents.
			// Skip render/classify after they have been removed.
			return nil
		}
		return h.postContentSteps(ctx, log, e.DocID, "")
	}

	// DjVu path: djvutxt extracts the embedded text layer.
	if format.IsDjVu() {
		res, err := djvu.Extract(ctx, bytes.NewReader(origBytes), log,
			djvu.Options{MaxTextBytes: h.limits.DjVu})
		if err != nil {
			return fmt.Errorf("djvu: %w", err)
		}
		log.Info("post-ingest.route.djvu",
			"non_blank", res.NonBlank, "skipped", res.Skipped, "truncated", res.Truncated)
		note := "djvutxt found no text layer"
		if res.Skipped {
			note = "djvutxt: " + firstNonEmpty(res.StderrTail, "not available")
		}
		if err := h.updateDoc(ctx, e.DocID, res.Text, note, "", 0); err != nil {
			return err
		}
		return h.postContentSteps(ctx, log, e.DocID, "")
	}

	// Raster image path: wrap to PDF, run OCR, and merge barcode tokens. Standard
	// (tessocr) and full (ocrmypdf) both work; the archive PDF stays
	// as the preview when the OCR engine is absent. When magick is
	// missing entirely, falls through to barcode-only content, which
	// matches the pre-change behavior for these MIME types.
	if format.IsRasterImage() {
		bcs, berr := barcode.DecodeBytes(ctx, origBytes)
		if berr != nil {
			log.Info("post-ingest.image.decode_failed", "err", berr.Error())
		}
		barcodeTokens := barcode.TokensFor(bcs)
		// Barcode tokens supplement OCR, but are not a replacement for a
		// prior transcription if wrapping or OCR yields no text.
		barcodeOnly := barcodeTokens
		if barcodeOnly != "" && strings.TrimSpace(input.Content) != "" {
			barcodeOnly = ""
		}

		pdfRes, perr := imgpdf.Convert(ctx, bytes.NewReader(origBytes), log,
			imgpdf.Options{Ext: strings.TrimPrefix(format.Extension, ".")})
		if perr != nil {
			return fmt.Errorf("imgpdf: %w", perr)
		}
		if pdfRes.Skipped || len(pdfRes.PDF) == 0 {
			log.Info("post-ingest.route.image.imgpdf_skipped",
				"mime", mime, "reason", pdfRes.StderrTail)
			if job.OCREngine == OCREngineVision {
				return fmt.Errorf("%w: cannot prepare image for vision OCR", jobs.ErrTerminal)
			}
			note := "image to PDF: " + firstNonEmpty(pdfRes.StderrTail, "not available")
			if err := h.updateDoc(ctx, e.DocID, barcodeOnly, note, "", 0); err != nil {
				return err
			}
			return h.postContentSteps(ctx, log, e.DocID, "")
		}
		log.Info("post-ingest.route.image.wrapped",
			"mime", mime, "pdf_bytes", len(pdfRes.PDF),
			"took", pdfRes.Duration.String())

		ocr, err := h.ocrWithVision(ctx, log, e.DocID, pdfRes.PDF, true, &job)
		if err != nil {
			return fmt.Errorf("image.ocr: %w", err)
		}
		ocrContent, archiveBlob, archiveSize := ocr.Text, ocr.ArchiveBlob, ocr.ArchiveSize
		if archiveBlob == "" {
			ref, cerr := h.cas.Put(bytes.NewReader(pdfRes.PDF))
			if cerr != nil {
				return fmt.Errorf("image.cas: %w", cerr)
			}
			archiveBlob = ref.SHA256
			archiveSize = ref.Size
			if strings.TrimSpace(ocrContent) == "" {
				log.Warn("post-ingest.route.image.archive_no_ocr",
					"mime", mime, "doc_id", e.DocID,
					"reason", "no OCR text was extracted; archive is a plain PDF wrapper",
					"hint", "check OCR availability, languages, and image quality; then rescan")
			} else {
				log.Debug("post-ingest.route.image.archive_plain",
					"mime", mime, "doc_id", e.DocID,
					"reason", "OCR engine extracted text without rewriting the PDF")
			}
		}
		content := ocrContent
		if content == "" {
			content = barcodeOnly
		} else if barcodeTokens != "" {
			content += "\n" + barcodeTokens
		}
		ocr.Text, ocr.ArchiveBlob, ocr.ArchiveSize = content, archiveBlob, archiveSize
		if pending, err := h.storeOCR(ctx, e.DocID, ocr, "server"); err != nil || pending {
			return err
		}
		return h.postContentSteps(ctx, log, e.DocID, ocr.Engine)
	}

	// Fallback image path — any image/* type imgpdf doesn't handle
	// (SVG, x-icon, etc.) still gets a barcode decode pass so QR
	// values land in content. No OCR here — these formats either
	// don't rasterize well (SVG) or don't come with printable text.
	if format.IsImage() {
		bcs, berr := barcode.DecodeBytes(ctx, origBytes)
		if berr != nil {
			log.Info("post-ingest.image.decode_failed", "err", berr.Error())
		}
		content := barcode.TokensFor(bcs)
		note := "no OCR for " + mime + " and no barcode found"
		if err := h.updateDoc(ctx, e.DocID, content, note, "", 0); err != nil {
			return err
		}
		return h.postContentSteps(ctx, log, e.DocID, "")
	}

	// EPUB and office documents route through anydoc. A missing binary is a
	// soft skip so the original can be reprocessed after installation.
	if format.IsAnyDoc() {
		res, err := anydoc.Extract(ctx, bytes.NewReader(origBytes), log,
			anydoc.Options{
				MaxTextBytes: h.limits.AnyDoc,
				Ext:          format.Extension,
			})
		if err != nil {
			return fmt.Errorf("anydoc: %w", err)
		}
		log.Info("post-ingest.route.anydoc",
			"mime", mime, "non_blank", res.NonBlank,
			"skipped", res.Skipped, "truncated", res.Truncated)
		note := "anydoc found no text"
		if res.Skipped {
			note = "anydoc: " + firstNonEmpty(res.StderrTail, "not available")
		}
		if err := h.updateDoc(ctx, e.DocID, res.Text, note, "", 0); err != nil {
			return err
		}
		return h.postContentSteps(ctx, log, e.DocID, "")
	}

	// Text sources — plain text, markdown, HTML. The blob IS the content;
	// no external tool is needed. Populating documents.content here means
	// FTS, list snippets, and similar-docs all work for these files
	// instead of matching on titles alone.
	if format.IsDirectText() {
		const cap = 1 << 20 // 1 MiB — generous for markdown/html; caps runaway logs
		text := string(origBytes)
		truncated := false
		if len(text) > cap {
			text = text[:cap]
			truncated = true
		}
		log.Info("post-ingest.route.text",
			"mime", mime, "bytes", len(origBytes), "truncated", truncated)
		if err := h.updateDoc(ctx, e.DocID, text, "file contains no text", "", 0); err != nil {
			return err
		}
		return h.postContentSteps(ctx, log, e.DocID, "")
	}

	if !format.IsPDF() {
		log.Info("post-ingest.skip.non_pdf", "mime", mime)
		if err := h.updateDoc(ctx, e.DocID, "", "no text extractor for "+mime, "", 0); err != nil {
			return err
		}
		return h.postContentSteps(ctx, log, e.DocID, "")
	}

	// 1. qpdf normalize (with password candidates). ASN preflight already
	// normalized immutable input; reuse it unless the trusted pre-consume hook
	// rewrote the body.
	var pdfBytes []byte
	if len(preflightPDFBytes) > 0 && !bodyRewritten {
		pdfBytes = preflightPDFBytes
	} else {
		candidates, pwdSources, err := h.gatherDecryptCandidates(ctx, log, e.DocID)
		if err != nil {
			log.Warn("post-ingest.decrypt.candidates_load_failed", "err", err.Error())
		}
		normalized, err := qpdf.Normalize(ctx, bytes.NewReader(origBytes), log,
			qpdf.Options{Passwords: candidates})
		if err != nil {
			return fmt.Errorf("qpdf: %w", err)
		}
		if normalized.NeedsPassword {
			log.Warn("post-ingest.decrypt.needs_password",
				"doc_id", e.DocID, "tried_candidates", len(candidates))
			return h.markEncrypted(ctx, e.DocID, normalized.StderrTail)
		}
		pdfBytes = normalized.Data
		if !normalized.Skipped && normalized.PasswordIndex >= 0 {
			if err := h.recordDecrypted(ctx, log, e.DocID, pdfBytes, pwdSources, normalized.PasswordIndex); err != nil {
				log.Warn("post-ingest.decrypt.record_failed", "err", err.Error())
			}
		}
	}

	// Legacy-only splitting retains its historical automation/pre-consume
	// order. ASN-enabled input was already planned before either hook above.
	if scanSplit.Enabled && !skipMarkerPlanning && len(preflightPDFBytes) == 0 {
		fanOut, err := h.splitAndFanOut(ctx, log, e.DocID, pdfBytes, &job, mime, scanSplit)
		if err != nil {
			return fmt.Errorf("scan split: %w", err)
		}
		if fanOut {
			return nil
		}
	}

	// 1b. Blank-page removal (opt-in via config). Rasterizes each
	// page at low DPI and drops those above the whiteness threshold.
	// Operates on the working copy only — the CAS original stays
	// verbatim.
	if h.scanBlank.Enabled {
		trimmed, err := h.trimBlankPages(ctx, log, pdfBytes, protectedPages)
		if err != nil {
			log.Warn("post-ingest.scan_blank.error", "err", err.Error())
		} else if trimmed != nil {
			pdfBytes = trimmed
		}
	}

	// 2. pdf-inspector
	ins, err := pdfinspector.Extract(ctx, bytes.NewReader(pdfBytes), log,
		pdfinspector.Options{MaxTextBytes: h.limits.PDF})
	if err != nil {
		return fmt.Errorf("pdf-inspector: %w", err)
	}

	var (
		content       string
		contentSource = "server"
		ocr           ocrOutput
		note          string
	)

	if job.OCREngine != OCREngineVision && ins.HasText {
		// Text-native extraction is authoritative over provisional device OCR.
		content = ins.Text
		log.Info("post-ingest.route.text_native", "chars", ins.NonBlank)
	} else if job.OCREngine != OCREngineVision && input.ContentSource == "device_ocr" && strings.TrimSpace(input.Content) != "" {
		// The API already applied the configured confidence threshold. Avoid
		// repeating OCR for image-only PDFs when accepted device text exists.
		content = input.Content
		contentSource = "device_ocr"
		log.Info("post-ingest.route.device_ocr", "chars", len([]rune(content)))
	} else {
		// Do not send pages when we couldn't determine whether the PDF is text-native.
		if job.OCREngine == OCREngineVision && ins.Skipped {
			return fmt.Errorf("%w: cannot inspect PDF before vision OCR", jobs.ErrTerminal)
		}
		if ins.Skipped {
			ocr, err = h.runOCR(ctx, log, pdfBytes, false, &job)
		} else {
			ocr, err = h.ocrWithVision(ctx, log, e.DocID, pdfBytes, false, &job)
		}
		if err != nil {
			return err
		}
		content = ocr.Text
		note = fmt.Sprintf("pdftotext found %d characters", ins.NonBlank)
		if ins.Skipped {
			note = "pdftotext: " + firstNonEmpty(ins.StderrTail, "skipped")
		}
		note += "; " + ocr.Note
	}

	ocr.Text, ocr.Note = content, note
	if pending, err := h.storeOCR(ctx, e.DocID, ocr, contentSource); err != nil || pending {
		return err
	}

	// ZUGFeRD / Factur-X / XRechnung: pull structured invoice data from
	// the embedded XML if present. Best-effort — every non-invoice PDF
	// short-circuits at attachment discovery.
	if inv, zerr := zugferd.ExtractBytes(ctx, pdfBytes, log, zugferd.Options{}); zerr != nil {
		log.Warn("post-ingest.zugferd.error", "err", zerr.Error())
	} else if inv != nil {
		if aerr := zugferd.Apply(ctx, h.db, e.DocID, inv); aerr != nil {
			log.Warn("post-ingest.zugferd.apply", "err", aerr.Error())
		}
	}

	return h.postContentSteps(ctx, log, e.DocID, ocr.Engine)
}

func asnPreflightEnabled(cfg ScanSplit) bool {
	return cfg.ASNMode == docsplit.ASNModeAssign ||
		cfg.ASNMode == docsplit.ASNModeSplit
}

func (h *Handler) completedFanout(ctx context.Context, parentID int64) (bool, error) {
	var complete bool
	err := h.db.Read.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM documents parent
			WHERE parent.id = ?
			  AND parent.trashed_at IS NOT NULL
			  AND EXISTS (
				  SELECT 1 FROM documents child
				  WHERE child.split_origin_id = parent.id
			  )
		)
	`, parentID).Scan(&complete)
	return complete, err
}

type preparedDecryption struct {
	blob    string
	size    int64
	sources []pwdSource
	index   int
}

func (h *Handler) preflightPDF(
	ctx context.Context,
	log *slog.Logger,
	docID int64,
	input documentInput,
	accepted []byte,
	mime string,
	job *postIngestPayload,
	scanSplit ScanSplit,
) ([]byte, *docsplit.Result, bool, error) {
	candidates, pwdSources, err := h.gatherDecryptCandidates(ctx, log, docID)
	if err != nil {
		log.Warn("post-ingest.decrypt.candidates_load_failed", "err", err.Error())
	}
	normalized, err := qpdf.Normalize(ctx, bytes.NewReader(accepted), log,
		qpdf.Options{Passwords: candidates})
	if err != nil {
		return nil, nil, false, fmt.Errorf("qpdf: %w", err)
	}
	if normalized.NeedsPassword {
		log.Warn("post-ingest.decrypt.needs_password",
			"doc_id", docID, "tried_candidates", len(candidates))
		return nil, nil, true, h.markEncrypted(ctx, docID, normalized.StderrTail)
	}

	plan, err := docsplit.Analyze(ctx, normalized.Data, log, docsplit.Options{
		SeparatorEnabled: scanSplit.Enabled,
		Token:            scanSplit.Token,
		DPI:              scanSplit.DPI,
		ASNMode:          scanSplit.ASNMode,
		ASNPrefix:        scanSplit.ASNPrefix,
	})
	if err != nil {
		var validation *docsplit.ValidationError
		if errors.As(err, &validation) {
			return nil, nil, false, terminalASNError(validation.Code, validation.Page, validation.ASN)
		}
		return nil, nil, false, fmt.Errorf("scan ASN: %w", err)
	}

	decryption, err := h.prepareDecryption(normalized, pwdSources)
	if err != nil {
		return nil, nil, false, err
	}
	fanOut := plan.Mode == docsplit.ModeASNSplit && len(plan.Segments) > 1 ||
		plan.Mode == docsplit.ModeSeparator && len(plan.SeparatorPages) > 0 && len(plan.Segments) > 0
	if fanOut {
		created, err := h.fanOutPlan(
			ctx, log, docID, input.OriginalBlob, normalized.Data, plan,
			job, mime, decryption,
		)
		return nil, plan, created, err
	}
	if plan.Mode == docsplit.ModeSeparator && len(plan.SeparatorPages) > 0 && len(plan.Segments) == 0 {
		log.Warn("post-ingest.scan_split.no_segments",
			"pages", plan.TotalPages, "separators", len(plan.SeparatorPages))
	}
	if err := h.commitPreflightState(ctx, docID, input.OriginalBlob, mime, plan, decryption); err != nil {
		return nil, nil, false, err
	}
	return normalized.Data, plan, false, nil
}

func (h *Handler) prepareDecryption(normalized *qpdf.Result, sources []pwdSource) (*preparedDecryption, error) {
	if normalized.Skipped || normalized.PasswordIndex < 0 {
		return nil, nil
	}
	ref, err := h.cas.Put(bytes.NewReader(normalized.Data))
	if err != nil {
		return nil, fmt.Errorf("cas put decrypted: %w", err)
	}
	return &preparedDecryption{
		blob: ref.SHA256, size: ref.Size, sources: sources, index: normalized.PasswordIndex,
	}, nil
}

func (h *Handler) commitPreflightState(
	ctx context.Context,
	docID int64,
	originalBlob string,
	mime string,
	plan *docsplit.Result,
	decryption *preparedDecryption,
) error {
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := h.applyPreflightStateTx(ctx, tx, docID, originalBlob, mime, decryption); err != nil {
			return err
		}
		if plan == nil || len(plan.Segments) != 1 || plan.Segments[0].ASN == 0 {
			return nil
		}
		return h.assignScannedASNTx(ctx, tx, docID, plan.Segments[0].ASN, plan.Segments[0].MarkerPage)
	})
}

func (h *Handler) applyPreflightStateTx(
	ctx context.Context,
	tx *sql.Tx,
	docID int64,
	originalBlob string,
	mime string,
	decryption *preparedDecryption,
) error {
	now := time.Now().Unix()
	result, err := tx.ExecContext(ctx, `
		UPDATE documents
		SET mime_type = CASE WHEN ? = '' THEN mime_type ELSE ? END,
		    updated_at = ?
		WHERE id = ?
		  AND (? = '' OR original_blob = ?)
		  AND trashed_at IS NULL
	`, mime, mime, now, docID, originalBlob, originalBlob)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return fmt.Errorf("preflight document changed or unavailable (rows=%d, err=%v)", changed, err)
	}
	if decryption == nil {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE documents
		SET encryption_state = 'decrypted', decrypted_blob = ?, decrypted_size = ?, updated_at = ?
		WHERE id = ?
	`, decryption.blob, decryption.size, now, docID); err != nil {
		return err
	}
	if decryption.index >= 0 && decryption.index < len(decryption.sources) {
		source := decryption.sources[decryption.index]
		if source.LearnedID != 0 {
			_, err := tx.ExecContext(ctx, `
				UPDATE decryption_passwords
				SET last_used_at = ?, last_used_doc_id = ?
				WHERE id = ?
			`, now, docID, source.LearnedID)
			return err
		}
	}
	return nil
}

func (h *Handler) assignScannedASNTx(
	ctx context.Context,
	tx *sql.Tx,
	docID int64,
	value int64,
	page int,
) error {
	if err := asn.ValidateValue(value); err != nil {
		return terminalASNError(docsplit.CodeMalformedASN, page, value)
	}
	var (
		systemID    int64
		currentASN  sql.NullInt64
		previous    sql.NullInt64
		family      sql.NullString
		splitOrigin int64
		historical  bool
	)
	err := tx.QueryRowContext(ctx, `
		SELECT d.system_id, d.archive_serial_number, d.previous_version_id,
		       d.version_family_key, d.split_origin_id,
		       EXISTS(
			       SELECT 1 FROM documents newer
			       WHERE d.version_family_key IS NOT NULL
			         AND newer.system_id = d.system_id
			         AND newer.version_family_key = d.version_family_key
			         AND newer.id > d.id
			         AND newer.trashed_at IS NULL
		       )
		FROM documents d
		WHERE d.id = ? AND d.trashed_at IS NULL
	`, docID).Scan(&systemID, &currentASN, &previous, &family, &splitOrigin, &historical)
	if errors.Is(err, sql.ErrNoRows) {
		return terminalASNError("archive_serial_number_requires_current_version", page, value)
	}
	if err != nil {
		return err
	}
	if historical {
		return terminalASNError("archive_serial_number_requires_current_version", page, value)
	}
	if currentASN.Valid {
		if currentASN.Int64 == value {
			return nil
		}
		return terminalASNError("archive_serial_number_mismatch", page, value)
	}
	if previous.Valid || family.Valid {
		return terminalASNError("archive_serial_number_mismatch", page, value)
	}
	if splitOrigin != 0 {
		return terminalASNError("archive_serial_number_batch_not_allowed", page, value)
	}
	holderID, err := asnHolder(ctx, tx, systemID, value, docID)
	if err != nil {
		return err
	}
	if holderID != 0 {
		return terminalASNConflict(page, value, holderID)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE documents SET archive_serial_number = ?, updated_at = ? WHERE id = ?
	`, value, time.Now().Unix(), docID); err != nil {
		return err
	}
	return h.enqueueASNLayoutMove(ctx, tx, docID)
}

func (h *Handler) enqueueASNLayoutMove(ctx context.Context, tx *sql.Tx, docID int64) error {
	var template string
	err := tx.QueryRowContext(ctx, `
		SELECT sp.path
		FROM documents d
		JOIN storage_paths sp ON sp.id = d.storage_path_id AND sp.system_id = d.system_id
		WHERE d.id = ?
	`, docID).Scan(&template)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if renderpaths.UsesVariable(template, "asn") {
		return view.EnqueueMove(ctx, tx, docID)
	}
	return nil
}

func terminalASNError(code string, page int, value int64) error {
	detail := code
	if page > 0 {
		detail += fmt.Sprintf(" page=%d", page)
	}
	if value > 0 {
		detail += fmt.Sprintf(" asn=%d", value)
	}
	return fmt.Errorf("%w: %s", jobs.ErrTerminal, detail)
}

// terminalASNConflict appends the holder's ID so the upload screen can name
// the document when the uploader may open it.
func terminalASNConflict(page int, value, holderID int64) error {
	return fmt.Errorf("%w doc=%d", terminalASNError("archive_serial_number_conflict", page, value), holderID)
}

// splitAndFanOut preserves legacy-only automation/pre-consume ordering while
// using the same atomic prepare/commit path as ASN batches.
func (h *Handler) splitAndFanOut(
	ctx context.Context,
	log *slog.Logger,
	parentID int64,
	pdfBytes []byte,
	job *postIngestPayload,
	mime string,
	scanSplit ScanSplit,
) (bool, error) {
	plan, err := docsplit.Analyze(ctx, pdfBytes, log, docsplit.Options{
		SeparatorEnabled: true,
		Token:            scanSplit.Token,
		DPI:              scanSplit.DPI,
		ASNMode:          docsplit.ASNModeOff,
	})
	if err != nil {
		return false, err
	}
	if plan.Skipped || plan.Mode != docsplit.ModeSeparator || len(plan.SeparatorPages) == 0 {
		return false, nil
	}
	if len(plan.Segments) == 0 {
		log.Warn("post-ingest.scan_split.no_segments",
			"pages", plan.TotalPages, "separators", len(plan.SeparatorPages))
		return false, nil
	}
	return h.fanOutPlan(ctx, log, parentID, "", pdfBytes, plan, job, mime, nil)
}

type preparedSegment struct {
	index int
	seg   docsplit.Segment
	blob  string
	size  int64
}

func (h *Handler) fanOutSegments(
	ctx context.Context,
	log *slog.Logger,
	parentID int64,
	pdfBytes []byte,
	segments []docsplit.Segment,
) (bool, error) {
	return h.fanOutPlan(ctx, log, parentID, "", pdfBytes, &docsplit.Result{
		Mode: docsplit.ModeSeparator, Segments: segments,
	}, &postIngestPayload{}, "", nil)
}

func (h *Handler) fanOutPlan(
	ctx context.Context,
	log *slog.Logger,
	parentID int64,
	originalBlob string,
	pdfBytes []byte,
	plan *docsplit.Result,
	job *postIngestPayload,
	mime string,
	decryption *preparedDecryption,
) (bool, error) {
	if len(plan.Segments) == 0 {
		return false, nil
	}
	parent, err := h.loadSplitParentState(ctx, h.db.Read, parentID)
	if err != nil {
		return false, fmt.Errorf("load parent for split: %w", err)
	}
	asnBatch := plan.Mode == docsplit.ModeASNSplit
	if err := validateBatchParent(parent, asnBatch); err != nil {
		return false, err
	}
	if err := h.precheckSegmentASNs(ctx, h.db.Read, parent.systemID, parentID, plan.Segments); err != nil {
		return false, err
	}
	existing, err := loadExistingSplitIndexes(ctx, h.db.Read, parentID, parent.systemID, len(plan.Segments))
	if err != nil {
		return false, err
	}
	if asnBatch && len(existing) != 0 {
		return false, terminalASNError("archive_serial_number_batch_not_allowed", 0, 0)
	}

	prepared := make(map[int]preparedSegment, len(plan.Segments)-len(existing))
	for i, segment := range plan.Segments {
		index := i + 1
		if _, exists := existing[index]; exists {
			continue
		}
		result, err := qpdf.SelectPages(ctx, pdfBytes, segment.Pages(), log, qpdf.Options{})
		if err != nil {
			return false, fmt.Errorf("extract segment %d: %w", index, err)
		}
		if result.Skipped {
			return false, fmt.Errorf("extract segment %d: qpdf select-pages skipped: %s", index, result.StderrTail)
		}
		ref, err := h.cas.Put(bytes.NewReader(result.Data))
		if err != nil {
			return false, fmt.Errorf("segment %d cas put: %w", index, err)
		}
		prepared[index] = preparedSegment{
			index: index, seg: segment, blob: ref.SHA256, size: ref.Size,
		}
	}

	var childIDs []int64
	err = h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		current, err := h.loadSplitParentState(ctx, tx, parentID)
		if err != nil {
			return fmt.Errorf("reload live parent: %w", err)
		}
		if err := validateBatchParent(current, asnBatch); err != nil {
			return err
		}
		if err := h.precheckSegmentASNs(ctx, tx, current.systemID, parentID, plan.Segments); err != nil {
			return err
		}
		currentExisting, err := loadExistingSplitIndexes(ctx, tx, parentID, current.systemID, len(plan.Segments))
		if err != nil {
			return err
		}
		if asnBatch && len(currentExisting) != 0 {
			return terminalASNError("archive_serial_number_batch_not_allowed", 0, 0)
		}
		if err := h.applyPreflightStateTx(ctx, tx, parentID, originalBlob, mime, decryption); err != nil {
			return err
		}

		now := time.Now().Unix()
		for i, segment := range plan.Segments {
			index := i + 1
			if _, exists := currentExisting[index]; exists {
				continue
			}
			part, ok := prepared[index]
			if !ok {
				return fmt.Errorf("prepared segment %d missing after concurrent state change", index)
			}
			var archiveNumber any
			if segment.ASN > 0 {
				archiveNumber = segment.ASN
			}
			var childID, systemID int64
			var childMIME string
			err := tx.QueryRowContext(ctx, `
				INSERT INTO documents(
					system_id, owner_id, original_blob, original_size, title, mime_type,
					jd_category_id, added_at, created_at, updated_at,
					split_parent_id, split_origin_id, split_index,
					source_mtime, sensitivity, archive_serial_number
				)
				SELECT system_id, owner_id, ?, ?,
				       CASE WHEN title = '' THEN 'Untitled' ELSE title END || ?,
				       COALESCE(mime_type, ''), jd_category_id, ?, ?, ?,
				       id, id, ?, source_mtime, sensitivity, ?
				FROM documents
				WHERE id = ? AND trashed_at IS NULL
				RETURNING id, system_id, mime_type
			`, part.blob, part.size, fmt.Sprintf(" (part %d/%d)", index, len(plan.Segments)),
				now, now, now, index, archiveNumber, parentID).
				Scan(&childID, &systemID, &childMIME)
			if err != nil {
				return fmt.Errorf("create child %d: %w", index, err)
			}
			if err := ingestmeta.CopySources(ctx, tx, parentID, childID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO object_acls(
					object_kind, object_id, principal_kind, principal_id,
					perm_bits, created_at, created_by
				)
				SELECT 'document', ?, principal_kind, principal_id,
				       perm_bits, created_at, created_by
				FROM object_acls
				WHERE object_kind = 'document' AND object_id = ?
			`, childID, parentID); err != nil {
				return err
			}
			// A language selection carries over; permission to send this
			// document to vision OCR does not apply to newly created children.
			payload, err := json.Marshal(postIngestPayload{
				SHA256: part.blob, Size: part.size, MIME: childMIME,
				Filename: job.Filename, SourcePath: job.SourcePath,
				MailRuleID: job.MailRuleID, SkipMarkerPlanning: true, FirstImport: job.FirstImport,
				ProtectFirstPage: segment.ASN > 0, OCRLanguages: job.OCRLanguages,
			})
			if err != nil {
				return err
			}
			if err := jobs.Enqueue(ctx, tx, Kind, childID, systemID, string(payload)); err != nil {
				return err
			}
			childIDs = append(childIDs, childID)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE documents SET trashed_at = ?, updated_at = ?
			WHERE id = ? AND trashed_at IS NULL
		`, now, now, parentID)
		if err != nil {
			return err
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			return fmt.Errorf("retire split parent: rows=%d err=%v", changed, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	log.Info("post-ingest.scan_split.committed",
		"parent_id", parentID, "segments", len(plan.Segments), "children", childIDs)
	return true, nil
}

type splitParentState struct {
	systemID      int64
	archiveASN    sql.NullInt64
	previous      sql.NullInt64
	family        sql.NullString
	splitOrigin   int64
	contentSource string
}

type splitParentQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (h *Handler) loadSplitParentState(
	ctx context.Context,
	q splitParentQuerier,
	parentID int64,
) (splitParentState, error) {
	var state splitParentState
	err := q.QueryRowContext(ctx, `
		SELECT system_id, archive_serial_number, previous_version_id,
		       version_family_key, split_origin_id, content_source
		FROM documents
		WHERE id = ? AND trashed_at IS NULL
	`, parentID).Scan(
		&state.systemID, &state.archiveASN, &state.previous,
		&state.family, &state.splitOrigin, &state.contentSource,
	)
	return state, err
}

func validateBatchParent(parent splitParentState, asnBatch bool) error {
	if !asnBatch {
		return nil
	}
	if parent.previous.Valid || parent.family.Valid || parent.archiveASN.Valid || parent.splitOrigin != 0 {
		return terminalASNError("archive_serial_number_batch_not_allowed", 0, 0)
	}
	return nil
}

type splitQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func loadExistingSplitIndexes(
	ctx context.Context,
	q splitQueryer,
	parentID int64,
	systemID int64,
	expected int,
) (map[int]int64, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, system_id, split_index
		FROM documents
		WHERE split_origin_id = ?
		   OR (split_origin_id = 0 AND split_parent_id = ?)
	`, parentID, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]int64)
	for rows.Next() {
		var id, childSystemID int64
		var index int
		if err := rows.Scan(&id, &childSystemID, &index); err != nil {
			return nil, err
		}
		if childSystemID != systemID || index < 1 || index > expected {
			return nil, fmt.Errorf("legacy split child shape mismatch")
		}
		if _, duplicate := out[index]; duplicate {
			return nil, fmt.Errorf("duplicate legacy split child index %d", index)
		}
		out[index] = id
	}
	return out, rows.Err()
}

type asnConflictQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (h *Handler) precheckSegmentASNs(
	ctx context.Context,
	q asnConflictQuerier,
	systemID int64,
	parentID int64,
	segments []docsplit.Segment,
) error {
	for _, segment := range segments {
		if segment.ASN == 0 {
			continue
		}
		holderID, err := asnHolder(ctx, q, systemID, segment.ASN, parentID)
		if err != nil {
			return err
		}
		if holderID != 0 {
			return terminalASNConflict(segment.MarkerPage, segment.ASN, holderID)
		}
	}
	return nil
}

// asnHolder returns the live, trashed, or historical document that already
// retains value in the filing system, or 0 when the number is free.
func asnHolder(ctx context.Context, q asnConflictQuerier, systemID, value, excludeID int64) (int64, error) {
	var holderID int64
	err := q.QueryRowContext(ctx, `
		SELECT id FROM documents
		WHERE system_id = ? AND archive_serial_number = ? AND id <> ?
		ORDER BY id LIMIT 1
	`, systemID, value, excludeID).Scan(&holderID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return holderID, err
}

// deleteEmailStagingParent removes an email row that only existed long enough
// to deduplicate or fan out attachments. User Trash is reserved for documents
// a user or automation can restore; files-only source messages are neither.
func (h *Handler) deleteEmailStagingParent(ctx context.Context, docID int64) error {
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = ?`, docID)
		return err
	})
}

// applyPreConsumeMetadata writes the tags + custom_fields produced by
// the pre-consume script. All-or-nothing per doc: one tx wraps every
// insert. Best-effort per row inside the tx — an unknown tag/field
// logs a Warn but doesn't fail the whole application.
func (h *Handler) applyPreConsumeMetadata(ctx context.Context, docID int64, tags []string, fields map[string]any) error {
	if len(tags) == 0 && len(fields) == 0 {
		return nil
	}
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var systemID int64
		if err := tx.QueryRowContext(ctx, `SELECT system_id FROM documents WHERE id = ?`, docID).Scan(&systemID); err != nil {
			return err
		}
		now := time.Now().Unix()
		for _, name := range tags {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			tagID, err := taxonomy.UpsertByName(ctx, tx, systemID, taxonomy.TableTags, name, now)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO document_tags(document_id, tag_id) VALUES (?, ?)
				 ON CONFLICT(document_id, tag_id) DO UPDATE SET classifier_owned = 0`,
				docID, tagID); err != nil {
				return err
			}
		}
		for name, raw := range fields {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			var (
				fieldID  int64
				dataType string
				extra    string
			)
			err := tx.QueryRowContext(ctx,
				`SELECT id, data_type, extra_data FROM custom_fields WHERE system_id = ? AND name = ?`, systemID, name).Scan(&fieldID, &dataType, &extra)
			if err != nil {
				h.log.Warn("post-ingest.preconsume.unknown_field", "name", name)
				continue
			}
			handler := customfield.Lookup(dataType)
			typed, err := handler.Validate(json.RawMessage(extra), raw)
			if err != nil {
				h.log.Warn("post-ingest.preconsume.bad_value",
					"field", name, "err", err.Error())
				continue
			}
			if err := handler.Write(ctx, tx, docID, fieldID, typed); err != nil {
				return err
			}
		}
		return nil
	})
}

// handleEmail parses an RFC-822 message, updates the parent doc's
// title / content / correspondent / created_at from the headers, and
// creates one child document per attachment. Each attachment gets its
// own CAS put + post-ingest job so the downstream chain (OCR,
// ZUGFeRD, automations, render) treats it like any other upload, while the
// parent's search index carries the email body text.
//
// Owner + jd_category for children inherit from the parent. Children
// point back via email_parent_id (migration 0014).
// handleEmail returns (retired, err). When retired=true the caller MUST skip
// render / classify because the staging row has been deleted after deduplication
// or attachment fanout.
//
// filesOnly=true (from the mailbox intake policy) tells us to delete the
// parent after successful attachment fanout, and to enhance each child with the
// email metadata that would otherwise have lived on the parent
// (subject prefix on title, email Date on source_mtime, sender via
// the existing correspondent inheritance).
func (h *Handler) handleEmail(ctx context.Context, log *slog.Logger, parentID int64, raw []byte, job *postIngestPayload) (bool, error) {
	parsed, err := eml.Parse(raw)
	if err != nil {
		log.Warn("post-ingest.email.parse_failed", "err", err.Error())
		return false, h.updateDoc(ctx, parentID, "", "email: "+err.Error(), "", 0)
	}
	// Message-ID dedup. If ANOTHER doc under the same owner already
	// carries this Message-ID, this doc is a duplicate — remove the staging row
	// it and stop. Same guarantee the IMAP path enforces at insert;
	// the fs-watch/upload paths don't know Message-ID until we parse.
	if parsed.MessageID != "" {
		var existing int64
		err := h.db.Read.QueryRowContext(ctx, `
			SELECT id FROM documents
			WHERE email_message_id = ?
			  AND id != ?
			  AND owner_id = (SELECT owner_id FROM documents WHERE id = ?)
			  AND system_id = (SELECT system_id FROM documents WHERE id = ?)
			  AND trashed_at IS NULL
			LIMIT 1
		`, parsed.MessageID, parentID, parentID, parentID).Scan(&existing)
		if err == nil {
			log.Info("post-ingest.email.dedup",
				"parent_id", parentID, "existing", existing,
				"message_id", parsed.MessageID)
			if err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
				return ingestmeta.CopySources(ctx, tx, parentID, existing)
			}); err != nil {
				return true, err
			}
			return true, h.deleteEmailStagingParent(ctx, parentID)
		} else if !errors.Is(err, sql.ErrNoRows) {
			log.Warn("post-ingest.email.dedup_check", "err", err.Error())
		}
	}
	log.Info("post-ingest.email.parsed",
		"parent_id", parentID,
		"subject", parsed.Subject,
		"from", parsed.FromEmail,
		"attachments", len(parsed.Attachments))

	// Parent doc: title + content + created_at + Message-Id.
	body := parsed.TextBody
	if body == "" {
		body = parsed.HTMLBody
	}
	// Prepend structured "header" lines so a search for "from:<x>"
	// or "subject:<x>" tokens still lands hits even when the body
	// itself doesn't repeat them.
	var head strings.Builder
	if parsed.Subject != "" {
		fmt.Fprintf(&head, "subject: %s\n", parsed.Subject)
	}
	if parsed.FromEmail != "" {
		fmt.Fprintf(&head, "from: %s\n", parsed.FromEmail)
	}
	for _, a := range parsed.ToList {
		fmt.Fprintf(&head, "to: %s\n", a)
	}
	if head.Len() > 0 {
		body = head.String() + "\n" + body
	}

	if err := h.updateEmailParent(ctx, parentID, parsed, body); err != nil {
		return false, fmt.Errorf("update parent: %w", err)
	}

	// Load owner + jd_category once for children.
	var (
		ownerID      int64
		jdCategoryID int64
	)
	if err := h.db.Read.QueryRowContext(ctx,
		`SELECT owner_id, jd_category_id FROM documents WHERE id = ?`, parentID,
	).Scan(&ownerID, &jdCategoryID); err != nil {
		return false, fmt.Errorf("load parent owner: %w", err)
	}

	// Upsert the From address as a correspondent + attach to parent
	// under role=sender. Best-effort — a failure here doesn't kill
	// the fanout.
	if parsed.FromEmail != "" || parsed.FromName != "" {
		if err := h.attachEmailCorrespondent(ctx, parentID, parsed); err != nil {
			log.Warn("post-ingest.email.correspondent", "err", err.Error())
		}
	}

	childrenCreated := 0
	for i, att := range parsed.Attachments {
		if att.Inline {
			// Inline images referenced from HTML bodies aren't docs
			// — skip. Real attachments carry a Content-Disposition:
			// attachment or a filename+non-inline disposition.
			continue
		}
		if err := h.createEmailAttachmentChild(ctx, log, parentID, ownerID, jdCategoryID, i+1, att, parsed, job); err != nil {
			log.Warn("post-ingest.email.attachment_failed",
				"index", i+1, "filename", att.Filename, "err", err.Error())
			continue
		}
		childrenCreated++
	}
	// files_only accounts: the operator only wanted the attachments filed.
	// Remove the temporary parent .eml row so it cannot appear in Documents or
	// Trash. Guarded on childrenCreated > 0 so a
	// misconfigured account (flag on but no attachments this poll,
	// which shouldn't happen because the gate would drop) still
	// leaves the operator with SOMETHING to look at rather than a
	// silent no-op.
	if job.EmailFilesOnly && childrenCreated > 0 {
		log.Info("post-ingest.email.parent_retired",
			"parent_id", parentID, "children", childrenCreated,
			"reason", "files_only")
		return true, h.deleteEmailStagingParent(ctx, parentID)
	}
	return false, nil
}

// updateEmailParent writes the parsed header fields back onto the
// documents row. created_at flips to the email's Date when present so
// the timeline UI shows the message date, not the ingest time.
//
// pipeline_version_ocr is stamped at the current constant even though
// no OCR ran — an .eml body is plain text and never will need OCR.
// Leaving the column at 0 would cause the boot-time rescan detector
// to flag every ingested email as "OCR stale" forever.
func (h *Handler) updateEmailParent(ctx context.Context, docID int64, e *eml.Email, body string) error {
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		created := now
		if !e.Date.IsZero() {
			created = e.Date.Unix()
		}
		if e.Subject != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE documents
				SET title=?, title_owner='auto', updated_at=?
				WHERE id=? AND title_owner='auto' AND title<>?
			`, e.Subject, now, docID, e.Subject); err != nil {
				return err
			}
		}
		var msgIDArg any
		if e.MessageID != "" {
			msgIDArg = e.MessageID
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE documents
			SET content = ?,
			    created_at = ?,
			    email_message_id = COALESCE(?, email_message_id),
			    pipeline_version_content = ?,
			    pipeline_version_ocr = ?,
			    updated_at = ?
			WHERE id = ?
		`, body, created, msgIDArg,
			PipelineVersionContent, PipelineVersionOCR,
			now, docID)
		return err
	})
}

// attachEmailCorrespondent upserts the From address as a correspondent
// and attaches it under role=sender via the multi-correspondent
// junction. Mirrors the LLM classifier's semantics — one canonical
// path for "who sent this."
func (h *Handler) attachEmailCorrespondent(ctx context.Context, docID int64, e *eml.Email) error {
	name := e.FromName
	if name == "" {
		name = e.FromEmail
	}
	if name == "" {
		return nil
	}
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var systemID int64
		if err := tx.QueryRowContext(ctx, `SELECT system_id FROM documents WHERE id = ?`, docID).Scan(&systemID); err != nil {
			return err
		}
		now := time.Now().Unix()
		corID, err := taxonomy.UpsertByName(ctx, tx, systemID, taxonomy.TableCorrespondents, name, now)
		if err != nil {
			return err
		}
		return taxonomy.AppendCorrespondent(
			ctx, tx, docID, corID, taxonomy.CorrespondentSender,
		)
	})
}

// createEmailAttachmentChild does the (blob put + document row +
// post-ingest job) triple for one attachment. Uses the parent's
// owner + JD category as defaults; the pipeline (automations, LLM) can
// reclassify later.
//
// parsed is the enclosing email — its Date becomes the child's created_at
// and source_mtime, while added_at remains the ingestion time. Under filesOnly
// the subject prefixes the child's title because the parent .eml is deleted.
// email_parent_id is nil in that mode so the child never dangle-points at the
// removed row.
func (h *Handler) createEmailAttachmentChild(ctx context.Context, log *slog.Logger, parentID, ownerID, jdCategoryID int64, index int, att eml.Attachment, parsed *eml.Email, job *postIngestPayload) error {
	filesOnly := job.EmailFilesOnly
	ref, err := h.cas.Put(bytes.NewReader(att.Bytes))
	if err != nil {
		return fmt.Errorf("cas put: %w", err)
	}
	title := att.Filename
	if title == "" {
		title = fmt.Sprintf("attachment-%d", index)
	}
	// files_only: the parent row is about to be deleted, so
	// prefix the subject onto the child title so the operator can still
	// see which email it came from. Skip if subject is empty or already
	// equals the filename (e.g. "Invoice.pdf" mail with a "Invoice.pdf"
	// attachment — the prefix would just double up).
	if filesOnly && parsed != nil && parsed.Subject != "" && parsed.Subject != title {
		title = "[" + parsed.Subject + "] " + title
	}
	mime := mimeutil.RefineByContent(att.ContentType, att.Bytes)
	mime = mimeutil.RefineByFilename(mime, att.Filename)
	// Under filesOnly the staging parent gets deleted. Write NULL up-front so
	// attachment rows never rely on an ON DELETE side effect.
	var parentRef any
	if !filesOnly {
		parentRef = parentID
	}
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var systemID int64
		if err := tx.QueryRowContext(ctx, `SELECT system_id, owner_id, jd_category_id FROM documents WHERE id = ?`, parentID).Scan(&systemID, &ownerID, &jdCategoryID); err != nil {
			return err
		}
		now := time.Now().Unix()
		created := now
		var sourceMtime any
		if parsed != nil && !parsed.Date.IsZero() {
			created = parsed.Date.Unix()
			sourceMtime = created
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO documents(
				system_id, owner_id, original_blob, original_size, title, mime_type,
				jd_category_id, added_at, created_at, updated_at,
				email_parent_id, source_mtime
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, systemID, ownerID, ref.SHA256, ref.Size, title, mime,
			jdCategoryID, now, created, now, parentRef, sourceMtime)
		if err != nil {
			return err
		}
		childID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := ingestmeta.CopySources(ctx, tx, parentID, childID); err != nil {
			return err
		}
		if att.Filename != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE document_sources SET filename = ? WHERE document_id = ?`,
				att.Filename, childID); err != nil {
				return fmt.Errorf("record attachment filename: %w", err)
			}
		}
		// Inherit the parent email's correspondents (sender + any
		// recipients that got upserted). Without this, every attachment
		// PDF renders with a blank "From" field even though the email
		// itself is correctly attributed.
		if err := taxonomy.CopyCorrespondents(ctx, tx, parentID, childID); err != nil {
			return fmt.Errorf("inherit correspondents: %w", err)
		}
		payload, _ := json.Marshal(postIngestPayload{
			SHA256: ref.SHA256, Size: ref.Size, MIME: mime, Filename: att.Filename,
			FirstImport: job.FirstImport,
		})
		if err := jobs.Enqueue(ctx, tx, Kind, childID, systemID, string(payload)); err != nil {
			return err
		}
		log.Info("post-ingest.email.attachment_created",
			"parent_id", parentID, "child_id", childID,
			"filename", att.Filename, "mime", mime, "bytes", len(att.Bytes))
		return nil
	})
}

// trimBlankPages analyses pdfBytes with pageanalyze and, if any pages
// are blank, returns the qpdf-trimmed working copy. Returns (nil, nil)
// when there's nothing to trim so the caller can keep the input.
//
// Never destroys data — the CAS holds the original; this only shapes
// what feeds pdf-inspector + the OCR engine + archive_blob.
func (h *Handler) trimBlankPages(ctx context.Context, log *slog.Logger, pdfBytes []byte, protected []int) ([]byte, error) {
	pa, err := pageanalyze.Analyze(ctx, pdfBytes, log, pageanalyze.Options{
		WhitenessThreshold: h.scanBlank.WhitenessThreshold,
	})
	if err != nil {
		return nil, err
	}
	if pa.Skipped {
		log.Warn("post-ingest.scan_blank.skip.no_binary")
		return nil, nil
	}
	keepSet := make(map[int]struct{}, len(pa.NonBlank)+len(protected))
	for _, page := range pa.NonBlank {
		keepSet[page] = struct{}{}
	}
	for _, page := range protected {
		if page >= 1 && page <= len(pa.Pages) {
			keepSet[page] = struct{}{}
		}
	}
	if len(keepSet) == len(pa.Pages) {
		return nil, nil
	}
	if len(keepSet) == 0 {
		log.Warn("post-ingest.scan_blank.all_blank",
			"pages", len(pa.Pages), "threshold", h.scanBlank.WhitenessThreshold)
		return nil, nil
	}
	keep := make([]int, 0, len(keepSet))
	for page := range keepSet {
		keep = append(keep, page)
	}
	sort.Ints(keep)
	log.Info("post-ingest.scan_blank.trim",
		"total", len(pa.Pages), "blanks", len(pa.Pages)-len(keep), "keep", len(keep))
	res, err := qpdf.SelectPages(ctx, pdfBytes, keep, log, qpdf.Options{})
	if err != nil {
		return nil, err
	}
	if res.Skipped {
		return nil, nil
	}
	return res.Data, nil
}

// pwdSource labels where a candidate came from so recordDecrypted can
// update the right row (or nothing, for file-only candidates).
type pwdSource struct {
	// LearnedID is the decryption_passwords row id when this candidate
	// came from the learned table; zero when the candidate came from
	// the passwords file (in which case there's no last_used_at bump).
	LearnedID int64
}

// gatherDecryptCandidates returns the ordered list of candidate
// passwords qpdf should try, plus a parallel slice of pwdSource for
// the "which row won?" post-decrypt bookkeeping. Order:
//
//  1. Learned passwords for this doc's owner, hottest first.
//  2. Passwords from the operator's PasswordsFile, top-of-file first.
//
// The empty password is NOT in this list — qpdf tries it unconditionally
// before iterating candidates.
func (h *Handler) gatherDecryptCandidates(ctx context.Context, log *slog.Logger, docID int64) ([]string, []pwdSource, error) {
	var candidates []string
	var sources []pwdSource

	// Learned passwords for this doc's owner.
	if h.decrypt.Key != nil {
		ownerID, err := h.loadOwnerID(ctx, docID)
		if err != nil {
			return nil, nil, fmt.Errorf("load owner: %w", err)
		}
		rows, err := h.db.Read.QueryContext(ctx, `
			SELECT id, ciphertext FROM decryption_passwords
			WHERE owner_id = ? AND system_id = (SELECT system_id FROM documents WHERE id = ?)
			ORDER BY last_used_at DESC NULLS LAST, id
		`, ownerID, docID)
		if err != nil {
			return nil, nil, fmt.Errorf("query learned: %w", err)
		}
		for rows.Next() {
			var (
				id     int64
				sealed []byte
			)
			if err := rows.Scan(&id, &sealed); err != nil {
				rows.Close()
				return nil, nil, err
			}
			pt, err := h.decrypt.Key.Open(sealed)
			if err != nil {
				log.Warn("post-ingest.decrypt.stale_password",
					"id", id, "err", err.Error())
				continue
			}
			candidates = append(candidates, string(pt))
			sources = append(sources, pwdSource{LearnedID: id})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("iterate learned passwords: %w", err)
		}
		rows.Close()
	}

	// Operator's passwords file. Cheap re-read each time — the file
	// is small and this lets operators add passwords without restart.
	if h.decrypt.PasswordsFile != "" {
		fileWords, err := loadPasswordsFile(h.decrypt.PasswordsFile)
		if err != nil {
			log.Warn("post-ingest.decrypt.passwords_file_read",
				"path", h.decrypt.PasswordsFile, "err", err.Error())
		}
		for _, w := range fileWords {
			candidates = append(candidates, w)
			sources = append(sources, pwdSource{}) // file-source, no ID
		}
	}
	return candidates, sources, nil
}

// loadOwnerID pulls owner_id for a docID. Kept separate from loadDoc
// so the decrypt candidate lookup doesn't force a schema change to
// loadDoc's shape.
func (h *Handler) loadOwnerID(ctx context.Context, docID int64) (int64, error) {
	var owner int64
	err := h.db.Read.QueryRowContext(ctx,
		`SELECT owner_id FROM documents WHERE id = ?`, docID).Scan(&owner)
	return owner, err
}

// loadPasswordsFile reads a newline-separated password list. Blank
// lines and lines starting with '#' are skipped so operators can
// annotate the file. Trims trailing whitespace on each candidate.
func loadPasswordsFile(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, " \t\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out, nil
}

// markEncrypted transitions a doc to encryption_state='encrypted' and
// stops the post-ingest chain. Called when every decrypt candidate
// (empty + file + learned) fails on password error.
func (h *Handler) markEncrypted(ctx context.Context, docID int64, stderr string) error {
	err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE documents
			SET encryption_state = 'encrypted', updated_at = ?
			WHERE id = ?
		`, time.Now().Unix(), docID)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark encrypted: %w", err)
	}
	h.log.Info("post-ingest.decrypt.awaiting_password",
		"doc_id", docID, "qpdf_stderr_tail", stderr)
	return nil
}

// recordDecrypted writes the decrypted bytes into the CAS as a second
// blob, populates documents.decrypted_blob + decrypted_size + state,
// and bumps last_used_at on the winning learned password (if any).
func (h *Handler) recordDecrypted(ctx context.Context, log *slog.Logger, docID int64, pdfBytes []byte, sources []pwdSource, index int) error {
	ref, err := h.cas.Put(bytes.NewReader(pdfBytes))
	if err != nil {
		return fmt.Errorf("cas put decrypted: %w", err)
	}
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE documents
			SET encryption_state = 'decrypted',
			    decrypted_blob = ?, decrypted_size = ?, updated_at = ?
			WHERE id = ?
		`, ref.SHA256, ref.Size, time.Now().Unix(), docID); err != nil {
			return err
		}
		if index >= 0 && index < len(sources) {
			src := sources[index]
			if src.LearnedID != 0 {
				if _, err := tx.ExecContext(ctx, `
					UPDATE decryption_passwords
					SET last_used_at = ?, last_used_doc_id = ?
					WHERE id = ?
				`, time.Now().Unix(), docID, src.LearnedID); err != nil {
					return err
				}
				log.Info("post-ingest.decrypt.learned_hit",
					"doc_id", docID, "pwd_id", src.LearnedID)
			} else {
				log.Info("post-ingest.decrypt.file_hit",
					"doc_id", docID, "file_index", index)
			}
		}
		return nil
	})
}

func (h *Handler) ocrLanguages() []string {
	if h.languageState != nil {
		if languages := h.languageState(); len(languages) > 0 {
			return append([]string(nil), languages...)
		}
	}
	return append([]string(nil), h.langs...)
}

// ocrOutput is the selected OCR result. ArchiveBlob is empty unless OCRmyPDF's
// candidate won or every engine failed softly after it produced an archive.
type ocrOutput struct {
	LocalRan     bool
	ManualVision bool
	Engine       string
	Text         string
	ArchiveBlob  string
	ArchiveSize  int64
	Note         string
}

type ocrCandidate struct {
	LocalRan   bool
	Text       string
	ArchivePDF []byte
	Note       string
}

type ocrRequest struct {
	pdf                 []byte
	imageInput          bool
	maxTextBytes        int64
	configuredLanguages []string
	localLanguages      []string
	missingLanguages    []string
	localReady          bool
}

func (r *ocrRequest) languagesForLocal(ctx context.Context, log *slog.Logger) ([]string, []string) {
	if !r.localReady {
		r.localLanguages, r.missingLanguages = usableOCRLanguages(ctx, log, r.configuredLanguages)
		r.localReady = true
	}
	return r.localLanguages, r.missingLanguages
}

type ocrEngine interface {
	name() string
	extract(context.Context, *slog.Logger, *ocrRequest) (ocrCandidate, error)
}

type tesseractOCREngine struct{}

func (tesseractOCREngine) name() string { return OCREngineTesseract }

func (tesseractOCREngine) extract(ctx context.Context, log *slog.Logger, request *ocrRequest) (ocrCandidate, error) {
	languages, missing := request.languagesForLocal(ctx, log)
	res, err := tessocr.OCR(ctx, bytes.NewReader(request.pdf), log, tessocr.Options{
		Languages: languages, MaxTextBytes: request.maxTextBytes, ImageInput: request.imageInput,
	})
	if err != nil {
		return ocrCandidate{}, fmt.Errorf("tessocr: %w", err)
	}
	candidate := ocrCandidate{Text: res.Text, LocalRan: !res.Skipped}
	if strings.TrimSpace(candidate.Text) == "" {
		if res.Skipped {
			candidate.Note = "tesseract: " + firstNonEmpty(res.StderrTail, "tessocr skipped")
		} else {
			candidate.Note = "tesseract: " + ocrEmptyNote(languages, missing)
		}
	}
	return candidate, nil
}

type ocrmypdfOCREngine struct{}

func (ocrmypdfOCREngine) name() string { return OCREngineOCRmyPDF }

func (ocrmypdfOCREngine) extract(ctx context.Context, log *slog.Logger, request *ocrRequest) (ocrCandidate, error) {
	languages, missing := request.languagesForLocal(ctx, log)
	res, err := ocrmypdf.OCR(ctx, bytes.NewReader(request.pdf), log, ocrmypdf.Options{
		Languages: languages, MaxText: request.maxTextBytes,
	})
	if err != nil {
		return ocrCandidate{}, fmt.Errorf("ocrmypdf: %w", err)
	}
	candidate := ocrCandidate{Text: res.Text, ArchivePDF: res.ArchivePDF, LocalRan: !res.Skipped}
	if strings.TrimSpace(candidate.Text) == "" {
		if res.Skipped || len(res.ArchivePDF) == 0 {
			candidate.Note = "ocrmypdf: " + firstNonEmpty(res.StderrTail, "ocrmypdf skipped")
		} else {
			candidate.Note = "ocrmypdf: " + ocrEmptyNote(languages, missing)
		}
	}
	return candidate, nil
}

type httpOCREngine struct {
	options httpocr.Options
}

func (httpOCREngine) name() string { return OCREngineHTTP }

func (e httpOCREngine) extract(ctx context.Context, log *slog.Logger, request *ocrRequest) (ocrCandidate, error) {
	opts := e.options
	opts.Languages = request.configuredLanguages
	opts.MaxTextBytes = request.maxTextBytes
	result, err := httpocr.Extract(ctx, request.pdf, log, opts)
	if err != nil {
		return ocrCandidate{}, err
	}
	candidate := ocrCandidate{Text: result.Text}
	if strings.TrimSpace(candidate.Text) == "" {
		candidate.Note = "http: " + firstNonEmpty(result.Reason, "returned no text")
	}
	return candidate, nil
}

func (h *Handler) configuredOCREngine(name string) (ocrEngine, error) {
	switch name {
	case OCREngineTesseract:
		return tesseractOCREngine{}, nil
	case OCREngineOCRmyPDF:
		return ocrmypdfOCREngine{}, nil
	case OCREngineHTTP:
		return httpOCREngine{options: h.httpOCR}, nil
	default:
		return nil, fmt.Errorf("post-ingest: unknown OCR engine %q", name)
	}
}

func (h *Handler) ocrWithVision(ctx context.Context, log *slog.Logger, id int64, pdf []byte, image bool, job *postIngestPayload) (ocrOutput, error) {
	opts := job.vision
	var out ocrOutput
	manual := job.OCREngine == OCREngineVision
	if !manual {
		var err error
		out, err = h.runOCR(ctx, log, pdf, image, job)
		if err != nil || !job.FirstImport || !out.LocalRan || out.Text != "" || h.visionOCR == nil {
			return out, err
		}
		opts, err = h.visionOCR(ctx)
		if err != nil {
			log.Warn("post-ingest.vision.settings", "err", err)
			return out, ctx.Err()
		}
		if !opts.AutoEmpty || opts.Model == "" {
			return out, nil
		}
		// Local OCR can take minutes. Recheck for edits before sending pages.
		var empty bool
		if err := h.db.Read.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM documents
			WHERE id=? AND trashed_at IS NULL AND COALESCE(octet_length(content), 0)=0)`, id).Scan(&empty); err != nil || !empty {
			return out, err
		}
	}

	limit := h.limits.PDF
	if limit == 0 {
		limit = pdfinspector.DefaultMaxTextBytes
	}
	job.visionAttempted = true
	text, err := visionocr.Extract(ctx, pdf, opts, int(limit))
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if manual {
			return out, err
		}
		log.Warn("post-ingest.vision.fallback_failed", "err", err)
		return out, nil
	}
	log.Info("post-ingest.route.ocr", "engine", OCREngineVision, "text_chars", len(text))
	out.Engine, out.Text, out.Note = OCREngineVision, text, ""
	out.ManualVision = manual
	return out, nil
}

func (h *Handler) runOCR(ctx context.Context, log *slog.Logger, pdfBytes []byte, imageInput bool, job *postIngestPayload) (ocrOutput, error) {
	languages := job.OCRLanguages
	if len(languages) == 0 {
		languages = h.ocrLanguages()
	}
	engines := h.ocrEngineNames
	if len(engines) == 1 && engines[0] == OCREngineAuto {
		if tessocr.Available() {
			engines = []string{OCREngineTesseract}
		} else {
			engines = []string{OCREngineOCRmyPDF}
		}
	}

	request := &ocrRequest{
		pdf:                 pdfBytes,
		imageInput:          imageInput,
		maxTextBytes:        h.limits.PDF,
		configuredLanguages: languages,
	}
	var (
		notes          []string
		retryable      []error
		pendingArchive []byte
		localRan       bool
	)
	for _, configuredName := range engines {
		if err := ctx.Err(); err != nil {
			return ocrOutput{}, err
		}
		engine, err := h.configuredOCREngine(configuredName)
		if err != nil {
			return ocrOutput{}, err
		}
		engineName := engine.name()
		candidate, err := engine.extract(ctx, log, request)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ocrOutput{}, ctxErr
			}
			retryable = append(retryable, err)
			log.Warn("post-ingest.route.ocr.retryable", "engine", engineName, "err", err.Error())
			continue
		}
		if strings.TrimSpace(candidate.Text) != "" {
			return h.persistOCRCandidate(log, engineName, candidate)
		}
		localRan = localRan || candidate.LocalRan
		if len(candidate.ArchivePDF) > 0 {
			pendingArchive = candidate.ArchivePDF
		}
		if candidate.Note != "" {
			notes = append(notes, candidate.Note)
			log.Info("post-ingest.route.ocr.skipped", "engine", engineName, "reason", candidate.Note)
		}
	}
	if len(retryable) > 0 {
		return ocrOutput{}, errors.Join(retryable...)
	}
	return h.persistOCRCandidate(log, "", ocrCandidate{
		LocalRan:   localRan,
		ArchivePDF: pendingArchive,
		Note:       strings.Join(notes, "; "),
	})
}

func (h *Handler) persistOCRCandidate(log *slog.Logger, engine string, candidate ocrCandidate) (ocrOutput, error) {
	out := ocrOutput{Engine: engine, Text: candidate.Text, Note: candidate.Note, LocalRan: candidate.LocalRan}
	if len(candidate.ArchivePDF) > 0 {
		ref, err := h.cas.Put(bytes.NewReader(candidate.ArchivePDF))
		if err != nil {
			return ocrOutput{}, fmt.Errorf("cas put archive: %w", err)
		}
		out.ArchiveBlob, out.ArchiveSize = ref.SHA256, ref.Size
	}
	if engine != "" {
		log.Info("post-ingest.route.ocr", "engine", engine, "text_chars", len(candidate.Text))
	}
	return out, nil
}

func ocrEmptyNote(languages, missing []string) string {
	note := "OCR found no text (languages: " + strings.Join(languages, ", ")
	if len(missing) > 0 {
		note += "; not installed: " + strings.Join(missing, ", ")
	}
	return note + ")"
}

// usableOCRLanguages drops configured languages whose Tesseract pack is not
// installed, so one missing pack degrades OCR instead of failing every run.
// Both engines use the tesseract on PATH. When the packs cannot be listed, or
// none of the configured ones is installed, it returns the configured list and
// lets the engine report the failure.
func usableOCRLanguages(ctx context.Context, log *slog.Logger, configured []string) (usable, missing []string) {
	path, err := exec.LookPath(tessocr.DefaultTesseract)
	if err != nil {
		return configured, nil
	}
	_, missing, err = tessocr.InspectLanguages(ctx, path, configured)
	if err != nil {
		log.Warn("post-ingest.ocr.languages_unlisted", "err", err.Error())
		return configured, nil
	}
	if len(missing) == 0 {
		return configured, nil
	}
	for _, language := range configured {
		if !slices.Contains(missing, language) {
			usable = append(usable, language)
		}
	}
	if len(usable) == 0 {
		return configured, missing
	}
	log.Warn("post-ingest.ocr.languages_missing", "missing", missing, "using", usable)
	return usable, missing
}

// postContentSteps runs the after-content-lands steps common to both
// PDF and image paths: automations, rendered-view refresh, and the
// LLM classify handoff. Extracted so both entry paths share exactly
// one implementation.
func (h *Handler) postContentSteps(ctx context.Context, log *slog.Logger, docID int64, ocrEngine string) error {
	return h.finishContent(ctx, log, docID, ocrEngine, true)
}

func (h *Handler) finishContent(ctx context.Context, log *slog.Logger, docID int64, ocrEngine string, refreshThumb bool) error {
	var systemID int64
	if err := h.db.Read.QueryRowContext(ctx, `SELECT system_id FROM documents WHERE id = ?`, docID).Scan(&systemID); err != nil {
		return err
	}
	// Language detectors propose reviewed metadata; an empty chain or a
	// human language lock produces no proposal.
	h.detectLanguages(ctx, log, docID)

	// Local archive matching proposes metadata without applying it. Explicit
	// deterministic automations below remain a separate user-authored path.
	if err := automations.ApplyFromArchive(ctx, h.db, log, docID); err != nil {
		log.Warn("post-ingest.archive_classification.error", "err", err.Error())
	}

	// Automations — trigger→conditions→actions on document_added.
	// Fail-soft: an automation error logs a warning and never blocks the
	// rest of the post-ingest chain. See core/automations for the shape.
	if err := automations.ApplyOnDocumentAdded(ctx, h.db, h.actions, log, docID); err != nil {
		log.Warn("post-ingest.automations.error", "err", err.Error())
	}

	// Rendered-view projection — best-effort. A failed render logs
	// a warning; the doc row is already the source of truth.
	if h.render != nil {
		if _, err := h.render.Render(ctx, docID); err != nil {
			log.Warn("post-ingest.render.error", "err", err.Error())
		}
	}

	// First-page thumbnail. Best-effort — a missing pdftoppm skips, non-PDFs
	// fall through the same skip path. On success the endpoint
	// GET /api/documents/{id}/thumb/ serves it with an immutable ETag.
	if refreshThumb {
		h.generateThumb(ctx, log, docID)
	}

	// LLM classification handoff: enqueue a post-classify job that
	// the llm-classifier plugin's Subscriber picks up. Only enqueue
	// when the plugin is actually registered — otherwise the job
	// would die as a "no subscriber for kind" dead-letter.
	if h.classifyEnabled != nil && h.classifyEnabled() {
		if err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
			return jobs.Enqueue(ctx, tx, PostClassifyKind, docID, systemID, "{}")
		}); err != nil {
			log.Warn("post-ingest.enqueue_classify", "err", err.Error())
		}
	}

	// Notification feed: the pipeline has finished. document.create
	// was already audited at upload time; this event marks "content
	// is available, OCR/render done" — the state a user actually
	// waits for. GET /api/events/ projects this into the activity
	// drawer as "Ingested <title>". Best-effort; a failed audit
	// write doesn't fail the pipeline.
	var title sql.NullString
	_ = h.db.Read.QueryRowContext(ctx,
		`SELECT title FROM documents WHERE id = ?`, docID).Scan(&title)
	after := map[string]any{"title": title.String}
	if ocrEngine != "" {
		after["ocr_engine"] = ocrEngine
	}
	audit.Log(ctx, h.db, log, audit.Event{
		SystemID: systemID,
		Action:   "document.ingested", ObjectKind: "document", ObjectID: docID,
		After: after,
	})
	return nil
}

// generateThumb renders page 1 of the doc's archive PDF (preferred)
// or original blob into a PNG thumbnail, stores it in CAS, and
// updates documents.thumb_sha. Every failure path (no archive_blob,
// non-PDF, pdftoppm missing, rasterize timeout) logs at Warn/Info
// and returns — thumbnails are a UX nicety, not an ingest invariant.
//
// Blob priority: archive → decrypted → original. A doc that was
// decrypted post-ingest (encryption_state='decrypted') has a working
// copy in decrypted_blob; pdftoppm on the raw original_blob would
// fail with "Incorrect password" because originals are preserved
// verbatim in the CAS (spec §immutability).
func (h *Handler) generateThumb(ctx context.Context, log *slog.Logger, docID int64) {
	var (
		archive sql.NullString
		orig    sql.NullString
		dec     sql.NullString
		mime    sql.NullString
	)
	if err := h.db.Read.QueryRowContext(ctx,
		`SELECT archive_blob, original_blob, decrypted_blob, mime_type FROM documents WHERE id = ?`,
		docID).Scan(&archive, &orig, &dec, &mime); err != nil {
		log.Warn("post-ingest.thumb.load_doc", "err", err.Error())
		return
	}
	// Only PDFs have a well-known page-1 concept. Non-PDF docs (image
	// originals, epub, msg) skip; the endpoint 404s and the SPA
	// renders its initials placeholder.
	var blobSHA string
	switch {
	case archive.Valid && archive.String != "":
		blobSHA = archive.String
	case dec.Valid && dec.String != "":
		blobSHA = dec.String
	case orig.Valid && orig.String != "" && mime.Valid && mimeutil.Lookup(mime.String).IsPDF():
		blobSHA = orig.String
	}
	if blobSHA == "" {
		return
	}
	rc, err := h.cas.Get(blobSHA)
	if err != nil {
		log.Warn("post-ingest.thumb.cas_get", "err", err.Error())
		return
	}
	pdfBytes, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		log.Warn("post-ingest.thumb.read", "err", err.Error())
		return
	}

	res, err := thumb.Render(ctx, pdfBytes, log, thumb.Options{})
	if err != nil {
		log.Warn("post-ingest.thumb.render", "err", err.Error())
		return
	}
	if res.Skipped {
		return
	}
	ref, err := h.cas.Put(bytes.NewReader(res.PNG))
	if err != nil {
		log.Warn("post-ingest.thumb.cas_put", "err", err.Error())
		return
	}
	if _, err := h.db.ExecWrite(ctx,
		`UPDATE documents SET thumb_sha = ?, updated_at = unixepoch() WHERE id = ?`,
		ref.SHA256, docID); err != nil {
		log.Warn("post-ingest.thumb.write", "err", err.Error())
		return
	}
	log.Info("post-ingest.thumb.written", "doc_id", docID, "sha", ref.SHA256, "size", len(res.PNG))
}

// The dispatcher supplies raw JSON; in-process callers can pass decoded fields.
// Reject partial decodes rather than silently changing OCR selection.
func decodePostIngestPayload(p map[string]any) (postIngestPayload, error) {
	var job postIngestPayload
	if len(p) == 0 {
		return job, nil
	}
	if raw, ok := p["raw"].(string); ok {
		if err := json.Unmarshal([]byte(raw), &job); err != nil || len(p) == 1 {
			return job, err
		}
	}
	fields, err := json.Marshal(p)
	if err == nil {
		err = json.Unmarshal(fields, &job)
	}
	return job, err
}

// documentInput is the immutable row state needed to route one ingest job.
// Content and ContentSource distinguish provisional device OCR from prior extractions.
type documentInput struct {
	OriginalBlob  string
	MIME          string
	OwnerEmail    string
	Content       string
	ContentSource string
}

// loadDoc reads the fields needed to start processing. The trashed_at guard means
// a race between soft-delete and post-ingest gets us "not found" and
// the retry loop eventually parks the job dead — better than doing OCR
// on a document the user already trashed.
func (h *Handler) loadDoc(ctx context.Context, id int64) (documentInput, error) {
	var input documentInput
	err := h.db.Read.QueryRowContext(ctx, `
		SELECT d.original_blob, COALESCE(d.mime_type, ''), u.email,
		       COALESCE(d.content, ''), d.content_source
		FROM documents d
		JOIN users u ON u.id = d.owner_id
		WHERE d.id = ? AND d.trashed_at IS NULL
	`, id).Scan(
		&input.OriginalBlob, &input.MIME, &input.OwnerEmail,
		&input.Content, &input.ContentSource,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return documentInput{}, fmt.Errorf("doc %d not found or trashed", id)
	}
	if err != nil {
		return documentInput{}, err
	}
	return input, nil
}

// readBlob loads one pipeline input into memory.
func (h *Handler) readBlob(sha string) ([]byte, error) {
	rc, err := h.cas.Get(sha)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// updateDoc writes server-authoritative output. A blank rescan must not erase
// the current device or server text, even if it landed while OCR was running.
func (h *Handler) updateDoc(ctx context.Context, id int64, content, note, archBlob string, archSize int64) error {
	_, err := h.storeOCR(ctx, id, ocrOutput{Text: content, Note: note, ArchiveBlob: archBlob, ArchiveSize: archSize}, "server")
	return err
}

// Check the live text inside the write transaction: an editor may have
// accepted another result while the provider was transcribing the pages.
// A pending replacement must not reclassify the unchanged document.
func (h *Handler) storeOCR(ctx context.Context, id int64, out ocrOutput, contentSource string) (bool, error) {
	content, note := out.Text, out.Note
	// note explains why content is empty; it is cleared whenever text lands.
	if strings.TrimSpace(content) == "" {
		content = ""
		contentSource = ""
	} else {
		note = ""
	}
	if contentSource != "" && contentSource != "device_ocr" && contentSource != "server" {
		return false, fmt.Errorf("post-ingest: invalid content source %q", contentSource)
	}
	var pending bool
	err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if out.Engine == OCREngineVision {
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(octet_length(content), 0) > 0
				FROM documents WHERE id=? AND trashed_at IS NULL`, id).Scan(&pending); err != nil {
				return err
			}
			if pending {
				if !out.ManualVision {
					return nil
				}
				_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO ocr_reviews(document_id, content) VALUES (?, ?)`, id, content)
				return err
			}
		}
		var archBlobArg any
		var archSizeArg any
		if out.ArchiveBlob != "" {
			archBlobArg = out.ArchiveBlob
			archSizeArg = out.ArchiveSize
		}
		emptyOutput := content == ""
		_, err := tx.ExecContext(ctx, `
			UPDATE documents
			SET content = CASE
			        WHEN ? AND octet_length(content) > 0 THEN content
			        ELSE ?
			    END,
			    content_source = CASE
			        WHEN ? AND octet_length(content) > 0 THEN content_source
			        ELSE ?
			    END,
			    extraction_note = CASE
			        WHEN ? AND octet_length(content) > 0 THEN ''
			        ELSE ?
			    END,
			    archive_blob = ?, archive_size = ?,
			    pipeline_version_content = ?, pipeline_version_ocr = ?,
			    updated_at = ?
			WHERE id = ?
		`, emptyOutput, content, emptyOutput, contentSource, emptyOutput, note,
			archBlobArg, archSizeArg, PipelineVersionContent, PipelineVersionOCR,
			time.Now().Unix(), id)
		return err
	})
	return pending, err
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// detectLanguages performs optional detector work outside the writer and records
// a source-bound suggestion. Errors never prevent preserving the original.
func (h *Handler) detectLanguages(ctx context.Context, log *slog.Logger, docID int64) {
	if h.langChain == nil || h.langChain.Len() == 0 {
		return
	}
	readTx, err := h.db.Read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		log.Warn("post-ingest.lang.load", "err", err.Error())
		return
	}
	var content sql.NullString
	var locked int
	err = readTx.QueryRowContext(ctx,
		`SELECT content, languages_locked FROM documents WHERE id = ? AND trashed_at IS NULL`,
		docID).Scan(&content, &locked)
	if err != nil {
		_ = readTx.Rollback()
		log.Warn("post-ingest.lang.load", "err", err.Error())
		return
	}
	baseline, err := documentstate.Load(ctx, readTx, docID)
	_ = readTx.Rollback()
	if err != nil {
		log.Warn("post-ingest.lang.load", "err", err.Error())
		return
	}
	if locked != 0 || !content.Valid || content.String == "" {
		return
	}
	const threshold = 0.5
	result, ok := h.langChain.BestAbove(content.String, threshold)
	if !ok {
		return
	}
	code := lang.Format(result.Code)
	if code == "" {
		return
	}
	value := strings.Trim(code, ",")
	floor := threshold
	if err := h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		return approvals.ProposeDocumentChangeInTx(ctx, tx, docID, approvals.DocumentChange{
			Field: "language", Value: value, Confidence: result.Confidence,
			Threshold: &floor, Source: "language-detector", Baseline: &baseline,
		})
	}); err != nil {
		log.Warn("post-ingest.lang.propose", "err", err.Error())
	}
}
