// SPDX-License-Identifier: AGPL-3.0-or-later

package llmclassifier

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/authz"
	"github.com/johnnybravo-xyz/suchi/core/automations"
	"github.com/johnnybravo-xyz/suchi/core/customfield"
	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/documentstate"
	"github.com/johnnybravo-xyz/suchi/core/intelligence"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/lang"
	"github.com/johnnybravo-xyz/suchi/core/render/view"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	"github.com/johnnybravo-xyz/suchi/core/similar"
	"github.com/johnnybravo-xyz/suchi/core/slug"
	"github.com/johnnybravo-xyz/suchi/core/taxonomy"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

// PipelineVersionLLM is the "when did this doc last see the LLM
// classifier?" marker. Bump when the prompt template, validation contract, or
// result schema changes so `suchi rescan --stale llm` picks the doc
// up. Exported so main.go can read it into the version snapshot
// it hands to core/rescan (which doesn't import this plugin to
// keep the dep graph flat).
const PipelineVersionLLM = 5

// Handler is the durable-outbox Subscriber that runs the classifier on
// `post-classify` jobs. Main registers it in a disabled state at boot so the
// first settings save can activate classification without restarting.
//
// The plumbing is deliberately thin. Everything the Plugin needs to
// know about a doc is loaded here before Classify(). Source-bound inferences
// apply only under the current application mode and confidence threshold.
//
// Everything runs in one write tx so a partial application never
// lands. The plugin's own network call happens outside the tx to
// avoid holding the SQLite writer during a slow LLM call.
type Handler struct {
	plugin *Plugin
	db     *db.DB
	log    *slog.Logger
}

// NewHandler returns nil when the plugin is nil.
func NewHandler(p *Plugin, database *db.DB, log *slog.Logger) *Handler {
	if p == nil {
		return nil
	}
	return &Handler{plugin: p, db: database, log: log.With("component", "llm-classifier.handler")}
}

// Kinds implements pluginapi.Subscriber.
func (h *Handler) Kinds() []string { return []string{Kind} }

// Handle is the Subscriber entrypoint.
func (h *Handler) Handle(ctx context.Context, e pluginapi.Event) error {
	startRuntime := h.plugin.rt.Load()
	if startRuntime == nil {
		return nil
	}
	// Load the revision first and confirm after reading text so the model never
	// receives text from a different generation than the retained baseline.
	baseline, err := documentstate.Load(ctx, h.db.Read, e.DocID)
	if err != nil {
		return err
	}
	title, content, _, err := h.loadDoc(ctx, e.DocID)
	if err != nil {
		return err
	}
	confirmed, err := documentstate.Load(ctx, h.db.Read, e.DocID)
	if err != nil {
		return err
	}
	if baseline != confirmed {
		return errors.New("classifier document changed while loading")
	}
	if e.SystemID != 0 && e.SystemID != baseline.SystemID {
		return errors.New("classifier: mismatched job system")
	}
	if content == "" && title == "" {
		return nil
	}
	suggestions, err := settings.ResolveLLMSuggestions(ctx, h.db.Read)
	if err != nil {
		return err
	}
	matchedQuestions, customFieldBaselines, err := h.loadAutomationQuestionContext(
		ctx, baseline.SystemID, e.DocID,
	)
	if err != nil {
		return err
	}
	if !suggestions && len(matchedQuestions) == 0 {
		return nil
	}
	var jdCats []JDCat
	var vocabulary ClassificationVocabulary
	siblingLimit := 0
	if suggestions {
		jdCats, err = h.loadJDCategories(ctx, baseline.SystemID)
		if err != nil {
			return err
		}
		vocabulary, err = h.loadClassificationVocabulary(ctx, baseline.SystemID)
		if err != nil {
			return err
		}
		siblingLimit = 5
	}
	siblings, supporters, err := h.loadNamingContext(ctx, e.DocID, baseline, siblingLimit)
	if err != nil {
		return err
	}
	questionState, err := documentstate.Load(ctx, h.db.Read, e.DocID)
	if err != nil {
		return err
	}
	if questionState != baseline {
		return errors.New("classifier document changed while loading automation questions")
	}
	questions := make([]automations.ModelQuestion, len(matchedQuestions))
	for i := range matchedQuestions {
		questions[i] = matchedQuestions[i].Question
	}
	if h.plugin.rt.Load() != startRuntime {
		return errors.New("classifier configuration changed before request")
	}
	res, err := h.plugin.classify(ctx, startRuntime, title, content, jdCats, siblings, vocabulary, questions, suggestions)
	if err != nil {
		return fmt.Errorf("classify: %w", err)
	}
	threshold := startRuntime.cfg.ConfidenceThreshold
	dates, err := prepareDateCandidates(content, res.Dates, threshold)
	if err != nil {
		return err
	}
	return h.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if h.plugin.rt.Load() != startRuntime {
			return errors.New("classifier configuration changed during request")
		}
		current, err := documentstate.Load(ctx, tx, e.DocID)
		if err != nil {
			return err
		}
		if !baseline.SameSource(current) {
			return errors.New("classifier source changed during request")
		}
		if err := checkNamingContext(ctx, tx, e.DocID, current, supporters); err != nil {
			return err
		}
		if len(matchedQuestions) > 0 {
			currentQuestions, err := automations.MatchingQuestionsTx(ctx, tx, baseline.SystemID, e.DocID)
			if err != nil {
				return err
			}
			if current.TitleRevision != baseline.TitleRevision ||
				!automations.SameQuestionMatches(matchedQuestions, currentQuestions) {
				res.AutomationAnswers = nil
			}
		}
		autoApply, err := settings.ResolveAutoApply(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		// A queued or in-flight request cannot override a later opt-out.
		if suggestions {
			suggestions, err = settings.ResolveLLMSuggestions(ctx, tx)
			if err != nil {
				return err
			}
		}
		if suggestions {
			if err := replaceDateCandidatesInTx(ctx, tx, e.DocID, baseline, dates, autoApply, now); err != nil {
				return err
			}
		} else {
			if len(matchedQuestions) == 0 {
				return nil
			}
			res = &Result{AutomationAnswers: res.AutomationAnswers}
		}
		applicationBaseline := current
		var pending []approvals.DocumentChange
		propose := func(change approvals.DocumentChange, confidence float64) error {
			if baseline.FieldRevision(change.Field) != current.FieldRevision(change.Field) {
				return nil // A human/rule reassertion wins, including same-value ABA.
			}
			if change.Field == "custom_field" {
				captured, ok := customFieldBaselines[change.ValueID]
				if !ok {
					return nil
				}
				value, present, err := customfield.ReadRenderedValue(ctx, tx, e.DocID, change.ValueID)
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				if value != captured.value || present != captured.present {
					return nil
				}
				change.CustomFieldFingerprint = customfield.ValueFingerprint(captured.value, captured.present)
				change.CustomFieldPresent = captured.present
			}
			change.Confidence, change.Threshold = confidence, &threshold
			change.Source, change.Baseline = "llm", &applicationBaseline
			change.Supporters = supporters
			if autoApply {
				applied, err := approvals.ApplyAutomaticDocumentChangeInTx(ctx, tx, h.log, e.DocID, change)
				if errors.Is(err, approvals.ErrStaleProposal) {
					return nil
				}
				if err != nil {
					return err
				}
				if applied {
					applicationBaseline, err = documentstate.Load(ctx, tx, e.DocID)
					return err
				}
			}
			pending = append(pending, change)
			return nil
		}

		var hasCorrespondent, inInbox, languageLocked bool
		var languages, titleOwner string
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (
			        SELECT 1 FROM document_correspondents dc WHERE dc.document_id=d.id AND dc.role='sender'),
			       COALESCE(d.jd_category_id = js.inbox_category_id, 0), d.languages_locked,
			       COALESCE(d.languages, ''), d.title_owner
			FROM documents d JOIN jd_systems js ON js.id=d.system_id WHERE d.id=?
		`, e.DocID).Scan(&hasCorrespondent, &inInbox, &languageLocked, &languages, &titleOwner); err != nil {
			return err
		}

		answers := make(map[int64]AutomationAnswer, len(res.AutomationAnswers))
		for _, answer := range res.AutomationAnswers {
			answers[answer.AutomationID] = answer
		}
		claimedTags := make(map[int64]bool)
		claimedCustomFields := make(map[int64]bool)
		claimedCorrespondent, claimedCategory := false, false
		for _, match := range matchedQuestions {
			answer, ok := answers[match.Automation.ID]
			if !ok || answer.Answer == "unknown" {
				continue
			}
			for _, action := range match.Automation.Actions {
				if action.When != answer.Answer {
					continue
				}
				change := approvals.DocumentChange{
					AutomationID: match.Automation.ID, AutomationName: match.Automation.Name,
				}
				switch action.Kind {
				case "assign_tags":
					for _, tagID := range automationActionIDs(action.Params["tag_ids"]) {
						if claimedTags[tagID] {
							continue
						}
						exists, err := automationDestinationExists(ctx, tx, baseline.SystemID, "tag", tagID)
						if err != nil {
							return err
						}
						if !exists {
							continue
						}
						var attached bool
						if err := tx.QueryRowContext(ctx,
							`SELECT EXISTS(SELECT 1 FROM document_tags WHERE document_id=? AND tag_id=?)`,
							e.DocID, tagID).Scan(&attached); err != nil {
							return err
						}
						if attached {
							continue
						}
						change.Field, change.ValueID = "tag", tagID
						if err := propose(change, answer.Confidence); err != nil {
							return err
						}
						claimedTags[tagID] = true
					}
				case "assign_correspondent":
					if hasCorrespondent || claimedCorrespondent {
						continue
					}
					change.Field, change.ValueID = "correspondent", automationActionID(action.Params["correspondent_id"])
					if change.ValueID == 0 {
						continue
					}
					exists, err := automationDestinationExists(ctx, tx, baseline.SystemID, "correspondent", change.ValueID)
					if err != nil {
						return err
					}
					if !exists {
						continue
					}
					if err := propose(change, answer.Confidence); err != nil {
						return err
					}
					claimedCorrespondent = true
				case "assign_jd_category":
					if !inInbox || claimedCategory {
						continue
					}
					change.Field, change.ValueID = "jd_category", automationActionID(action.Params["jd_category_id"])
					if change.ValueID == 0 {
						continue
					}
					exists, err := automationDestinationExists(ctx, tx, baseline.SystemID, "jd_category", change.ValueID)
					if err != nil {
						return err
					}
					if !exists {
						continue
					}
					if err := propose(change, answer.Confidence); err != nil {
						return err
					}
					claimedCategory = true
				case "assign_custom_field":
					fieldID := automationActionID(action.Params["field_id"])
					captured, exists := customFieldBaselines[fieldID]
					if fieldID == 0 || !exists || captured.present || claimedCustomFields[fieldID] {
						continue
					}
					value, err := json.Marshal(action.Params["value"])
					if err != nil {
						return err
					}
					change.Field, change.ValueID, change.Value = "custom_field", fieldID, string(value)
					if err := propose(change, answer.Confidence); err != nil {
						return err
					}
					claimedCustomFields[fieldID] = true
				}
			}
		}

		if titleOwner == "auto" && res.Title != "" && res.Title != title {
			if err := propose(approvals.DocumentChange{Field: "title", Value: res.Title}, res.Confidence); err != nil {
				return err
			}
		}
		if !claimedCorrespondent && !hasCorrespondent && res.Correspondent != "" {
			change := approvals.DocumentChange{Field: "correspondent", Value: res.Correspondent}
			entries, err := loadVocabularyEntries(ctx, tx, baseline.SystemID, "correspondents")
			if err != nil {
				return err
			}
			if entry, ok := matchVocabularyEntry(entries, res.Correspondent); ok {
				change.ValueID, change.Value = entry.id, ""
			}
			if err := propose(change, res.Confidence); err != nil {
				return err
			}
		}
		if !claimedCategory && inInbox && res.JDCategory > 0 {
			var catID int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM jd_categories WHERE system_id=? AND code=? AND system=0`, baseline.SystemID, res.JDCategory).Scan(&catID)
			if err == nil {
				if err := propose(approvals.DocumentChange{Field: "jd_category", ValueID: catID}, res.Confidence); err != nil {
					return err
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		modelRequestedReview := false
		var tagVocabulary []vocabularyEntry
		if len(res.Tags) > 0 {
			tagVocabulary, err = loadVocabularyEntries(ctx, tx, baseline.SystemID, "tags")
			if err != nil {
				return err
			}
		}
		for _, tag := range res.Tags {
			if slug.Make(tag) == "needs-review" {
				modelRequestedReview = true
				continue
			}
			change := approvals.DocumentChange{Field: "tag", Value: tag}
			if entry, ok := matchVocabularyEntry(tagVocabulary, tag); ok {
				change.ValueID, change.Value = entry.id, ""
				if claimedTags[entry.id] {
					continue
				}
				var attached bool
				if err := tx.QueryRowContext(ctx,
					`SELECT EXISTS(SELECT 1 FROM document_tags WHERE document_id=? AND tag_id=?)`,
					e.DocID, entry.id).Scan(&attached); err != nil {
					return err
				}
				if attached {
					continue
				}
			}
			if err := propose(change, res.Confidence); err != nil {
				return err
			}
		}
		if code := lang.Format(res.Language); !languageLocked && code != "" && code != languages {
			if err := propose(approvals.DocumentChange{Field: "language", Value: code}, res.Confidence); err != nil {
				return err
			}
		}
		// Bind review fallback after our own writes, not an intermediate tag
		// revision. The captured-vs-entry comparison above still protects humans.
		for _, change := range pending {
			change.Baseline = &applicationBaseline
			if err := approvals.ProposeDocumentChangeInTx(ctx, tx, e.DocID, change); err != nil {
				if errors.Is(err, approvals.ErrStaleProposal) {
					continue
				}
				return err
			}
		}
		var needsReview bool
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM document_intelligence WHERE document_id=? AND status='pending')
			OR EXISTS (SELECT 1 FROM approval_runs r JOIN approval_defs d ON d.id=r.def_id
				WHERE r.doc_id=? AND r.state='running' AND d.slug=?)
		`, e.DocID, e.DocID, approvals.DocumentChangeSlug).Scan(&needsReview); err != nil {
			return err
		}
		// Internal review markers are not model vocabulary and cannot clear a
		// human-owned assignment. A score never resolves outstanding review.
		if needsReview {
			if _, err := upsertTagAndAttach(ctx, tx, "needs-review", e.DocID, now, true); err != nil {
				return err
			}
		} else if suggestions && res.Confidence >= threshold && !modelRequestedReview && baseline.FieldRevision("tag") == current.FieldRevision("tag") {
			if _, err := tx.ExecContext(ctx, `DELETE FROM document_tags
				WHERE document_id=? AND classifier_owned=1 AND tag_id IN (
					SELECT id FROM tags WHERE system_id=? AND slug='needs-review'
				)`, e.DocID, baseline.SystemID); err != nil {
				return err
			}
		}
		if h.plugin.rt.Load() != startRuntime {
			return errors.New("classifier configuration changed while persisting result")
		}
		if suggestions {
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET pipeline_version_llm=?, updated_at=? WHERE id=?`, PipelineVersionLLM, now, e.DocID); err != nil {
				return err
			}
		}
		return view.EnqueueMove(ctx, tx, e.DocID)
	})
}

type customFieldBaseline struct {
	value   string
	present bool
}

func (h *Handler) loadAutomationQuestionContext(
	ctx context.Context, systemID, docID int64,
) ([]automations.MatchedQuestion, map[int64]customFieldBaseline, error) {
	tx, err := h.db.Read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	matches, err := automations.MatchingQuestionsTx(ctx, tx, systemID, docID)
	if err != nil {
		return nil, nil, err
	}
	baselines := make(map[int64]customFieldBaseline)
	for _, match := range matches {
		for _, action := range match.Automation.Actions {
			if action.Kind != "assign_custom_field" {
				continue
			}
			fieldID := automationActionID(action.Params["field_id"])
			if fieldID == 0 {
				continue
			}
			if _, loaded := baselines[fieldID]; loaded {
				continue
			}
			value, present, err := customfield.ReadRenderedValue(ctx, tx, docID, fieldID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			baselines[fieldID] = customFieldBaseline{value: value, present: present}
		}
	}
	return matches, baselines, nil
}

func (h *Handler) loadDoc(ctx context.Context, id int64) (title, content, sourceBlob string, err error) {
	var contentNull sql.NullString
	err = h.db.Read.QueryRowContext(ctx, `
		SELECT title, content, original_blob FROM documents
		WHERE id = ? AND trashed_at IS NULL
	`, id).Scan(&title, &contentNull, &sourceBlob)
	if err != nil {
		return
	}
	if contentNull.Valid {
		content = contentNull.String
	}
	return
}

// loadJDCategories returns the operator's user-facing JD categories in
// code order, with their area and description. System-only rows (Inbox and
// its siblings) are excluded — the LLM should never pick them as a suggested
// classification, and dropping them from the prompt cuts token cost.
func (h *Handler) loadJDCategories(ctx context.Context, systemID int64) ([]JDCat, error) {
	rows, err := h.db.Read.QueryContext(ctx, `
		SELECT c.code, a.name, c.name, COALESCE(c.description, '')
		FROM jd_categories c
		JOIN jd_areas a ON a.system_id = c.system_id AND a.code_start = c.area_start
		WHERE c.system_id = ? AND c.system = 0
		ORDER BY c.code`, systemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JDCat
	for rows.Next() {
		var c JDCat
		if err := rows.Scan(&c.Code, &c.Area, &c.Name, &c.Description); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// The prompt gets the most-used terms first and stays bounded even when an
// archive has accumulated a large catalog.
func (h *Handler) loadClassificationVocabulary(ctx context.Context, systemID int64) (ClassificationVocabulary, error) {
	load := func(query string) ([]string, error) {
		rows, err := h.db.Read.QueryContext(ctx, query, systemID, maxClassificationVocabularyTerms)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		names := make([]string, 0, maxClassificationVocabularyTerms)
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return nil, err
			}
			names = append(names, name)
		}
		return names, rows.Err()
	}
	correspondents, err := load(`
		SELECT c.name
		FROM correspondents c
		WHERE c.system_id = ?
		ORDER BY (
			SELECT count(*) FROM document_correspondents dc
			WHERE dc.correspondent_id = c.id
		) DESC, c.name COLLATE NOCASE, c.id
		LIMIT ?`)
	if err != nil {
		return ClassificationVocabulary{}, err
	}
	tags, err := load(`
		SELECT t.name
		FROM tags t
		WHERE t.system_id = ?
		ORDER BY (
			SELECT count(*) FROM document_tags dt
			WHERE dt.tag_id = t.id
		) DESC, t.name COLLATE NOCASE, t.id
		LIMIT ?`)
	if err != nil {
		return ClassificationVocabulary{}, err
	}
	return ClassificationVocabulary{Correspondents: correspondents, Tags: tags}, nil
}

type vocabularyEntry struct {
	id   int64
	name string
	slug string
}

func loadVocabularyEntries(ctx context.Context, tx *sql.Tx, systemID int64, table string) ([]vocabularyEntry, error) {
	if table != "correspondents" && table != "tags" {
		return nil, errors.New("classifier: invalid vocabulary table")
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT id,name,slug FROM "+table+" WHERE system_id=? ORDER BY id",
		systemID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []vocabularyEntry
	for rows.Next() {
		var entry vocabularyEntry
		if err := rows.Scan(&entry.id, &entry.name, &entry.slug); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func matchVocabularyEntry(entries []vocabularyEntry, value string) (vocabularyEntry, bool) {
	proposed := slug.Make(value)
	if proposed == "" {
		return vocabularyEntry{}, false
	}
	for _, entry := range entries {
		if proposed == entry.slug || strings.EqualFold(strings.Join(strings.Fields(value), " "), strings.Join(strings.Fields(entry.name), " ")) {
			return entry, true
		}
	}
	var match vocabularyEntry
	found := false
	for _, entry := range entries {
		if !simpleVocabularyNearMatch(proposed, entry.slug) {
			continue
		}
		if found {
			return vocabularyEntry{}, false
		}
		match, found = entry, true
	}
	return match, found
}

// Near matching is deliberately narrow: plural variants and a company name
// extended by at most two suffix words. Ambiguous matches remain new proposals.
func simpleVocabularyNearMatch(left, right string) bool {
	if len(left) >= 4 && len(right) >= 4 &&
		strings.TrimSuffix(left, "s") == strings.TrimSuffix(right, "s") {
		return true
	}
	shorter, longer := left, right
	if len(shorter) > len(longer) {
		shorter, longer = longer, shorter
	}
	shortWords := strings.Count(shorter, "-") + 1
	longWords := strings.Count(longer, "-") + 1
	return shortWords >= 2 && longWords-shortWords <= 2 &&
		strings.HasPrefix(longer, shorter+"-")
}

// Keep authorized selection, prompt titles and provenance in one read snapshot.
// Similar titles are scoped to the document owner's ACLs, even for an admin.
func (h *Handler) loadNamingContext(ctx context.Context, docID int64, baseline documentstate.Snapshot, limit int) ([]string, []documentstate.Reference, error) {
	tx, err := h.db.Read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	current, err := documentstate.Load(ctx, tx, docID)
	if err != nil {
		return nil, nil, err
	}
	if current != baseline {
		return nil, nil, errors.New("classifier document changed while loading naming context")
	}
	if limit == 0 {
		return nil, nil, checkNamingContext(ctx, tx, docID, baseline, nil)
	}
	groups, err := authz.LoadGroupsInTx(ctx, tx, baseline.OwnerID)
	if err != nil {
		return nil, nil, err
	}
	docs, err := similar.TopDocsInTx(ctx, tx, docID, limit, &similar.Principal{
		UserID: baseline.OwnerID, Role: "user", Groups: groups, SystemID: baseline.SystemID,
	})
	if err != nil {
		return nil, nil, err
	}
	titles := make([]string, 0, len(docs))
	supporters := make([]documentstate.Reference, 0, len(docs))
	for _, doc := range docs {
		if doc.Title == "" {
			continue
		}
		snapshot, err := documentstate.Load(ctx, tx, doc.ID)
		if err != nil {
			return nil, nil, err
		}
		titles = append(titles, doc.Title)
		supporters = append(supporters, documentstate.Reference{DocumentID: doc.ID, Snapshot: snapshot})
	}
	if err := checkNamingContext(ctx, tx, docID, baseline, supporters); err != nil {
		return nil, nil, err
	}
	return titles, supporters, nil
}

// Recheck all model inputs before persisting even a date-only result. Dates
// still need exact target-text evidence; sibling titles only inform naming.
func checkNamingContext(ctx context.Context, tx *sql.Tx, docID int64, target documentstate.Snapshot, supporters []documentstate.Reference) error {
	allowed, err := systems.CanEnter(ctx, tx, target.OwnerID, target.SystemID)
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("classifier document owner no longer authorized")
	}
	groups, err := authz.LoadGroupsInTx(ctx, tx, target.OwnerID)
	if err != nil {
		return err
	}
	principal := authz.Principal{UserID: target.OwnerID, Role: "user", Groups: groups, SystemID: target.SystemID}
	if err := (authz.ACLAuthorizer{}).CanInTx(ctx, tx, principal, authz.KindDocument, docID, authz.PermView); err != nil {
		return err
	}
	for _, ref := range supporters {
		current, err := documentstate.Load(ctx, tx, ref.DocumentID)
		if err != nil {
			return err
		}
		if current != ref.Snapshot || current.SystemID != target.SystemID {
			return errors.New("classifier naming context changed during request")
		}
		allowed, err := systems.CanEnter(ctx, tx, current.OwnerID, current.SystemID)
		if err != nil {
			return err
		}
		if !allowed {
			return errors.New("classifier naming source owner no longer authorized")
		}
		if err := (authz.ACLAuthorizer{}).CanInTx(ctx, tx, principal, authz.KindDocument, ref.DocumentID, authz.PermView); err != nil {
			return err
		}
	}
	return nil
}

type preparedDateCandidate struct {
	intelligence.Candidate
	evidenceStart sql.NullInt64
	reason        string
	autoEligible  bool
}

func prepareDateCandidates(content string, dates []DateCandidate, threshold float64) ([]preparedDateCandidate, error) {
	prepared := make([]preparedDateCandidate, 0, len(dates))
	for _, date := range dates {
		candidate, err := intelligence.NewDateCandidate(date.Role, date.Value, date.Precision, date.RawText, date.Evidence, date.Confidence)
		if err != nil {
			return nil, err
		}
		start, valid := intelligence.EvidenceStart(content, candidate)
		if !valid {
			continue
		}
		reason := approvals.ReviewReasonImportantFact
		if candidate.Confidence < threshold {
			reason = approvals.ReviewReasonLowConfidence
		}
		prepared = append(prepared, preparedDateCandidate{
			Candidate: candidate, evidenceStart: sql.NullInt64{Int64: start, Valid: true}, reason: reason,
			autoEligible: candidate.Confidence >= threshold,
		})
	}
	return prepared, nil
}

func replaceDateCandidatesInTx(ctx context.Context, tx *sql.Tx, docID int64, source documentstate.Snapshot, dates []preparedDateCandidate, autoApply bool, now int64) error {
	const extractor = "llm-classifier"
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM document_intelligence
		WHERE document_id = ? AND intelligence_type = ? AND extractor = ?
		  AND status = 'pending'
	`, docID, intelligence.TypeDate, extractor); err != nil {
		return err
	}
	for _, date := range dates {
		status, reason, policyVersion := "pending", date.reason, approvals.ReviewPolicyVersion
		if autoApply && date.autoEligible {
			status, reason, policyVersion = "accepted", "confidence_threshold", approvals.AutomaticPolicyVersion
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO document_intelligence(
				document_id, intelligence_type, role, value_json, sort_value,
				raw_text, evidence_text, evidence_start, confidence, status,
				extractor, source_blob, source_revision, gate_reason, gate_policy_version, extraction_version, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(document_id, intelligence_type, role, value_json, evidence_text, extractor)
			DO NOTHING
		`, docID, date.Type, date.Role, date.ValueJSON, date.SortValue,
			date.RawText, date.EvidenceText, date.evidenceStart, date.Confidence, status,
			extractor, source.SourceBlob, source.SourceRevision, reason, policyVersion, PipelineVersionLLM, now, now); err != nil {
			return err
		}
	}
	return nil
}

func upsertTagAndAttach(ctx context.Context, tx *sql.Tx, name string, docID int64, now int64, classifierOwned bool) (int64, error) {
	var systemID int64
	if err := tx.QueryRowContext(ctx, `SELECT system_id FROM documents WHERE id = ?`, docID).Scan(&systemID); err != nil {
		return 0, err
	}
	tagID, err := taxonomy.UpsertByName(ctx, tx, systemID, taxonomy.TableTags, name, now)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO document_tags(document_id, tag_id, classifier_owned) VALUES (?, ?, ?)`,
		docID, tagID, classifierOwned)
	return tagID, err
}

func automationActionID(value any) int64 {
	switch value := value.(type) {
	case float64:
		id := int64(value)
		if value == float64(id) && id > 0 {
			return id
		}
	case int64:
		if value > 0 {
			return value
		}
	case int:
		if value > 0 {
			return int64(value)
		}
	}
	return 0
}

func automationActionIDs(value any) []int64 {
	switch values := value.(type) {
	case []any:
		ids := make([]int64, 0, len(values))
		for _, value := range values {
			if id := automationActionID(value); id > 0 {
				ids = append(ids, id)
			}
		}
		return ids
	case []int64:
		return values
	case []int:
		ids := make([]int64, len(values))
		for i, value := range values {
			ids[i] = int64(value)
		}
		return ids
	default:
		return nil
	}
}

func automationDestinationExists(
	ctx context.Context, q interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}, systemID int64, destination string, id int64,
) (bool, error) {
	table := map[string]string{
		"tag":           "tags",
		"correspondent": "correspondents",
		"jd_category":   "jd_categories",
	}[destination]
	if table == "" || id <= 0 {
		return false, nil
	}
	var exists bool
	err := q.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM "+table+" WHERE system_id=? AND id=?)",
		systemID, id,
	).Scan(&exists)
	return exists, err
}
