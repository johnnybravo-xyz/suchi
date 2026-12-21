// SPDX-License-Identifier: AGPL-3.0-or-later

// Store — CRUD over automations / automation_triggers / automation_actions.
// All writes happen in the write pool; reads use the read pool.

package automations

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/db"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
)

// Store is the DB façade. Constructed once at boot.
type Store struct {
	DB      *db.DB
	actions *Registry
}

func New(d *db.DB, actions *Registry) *Store { return &Store{DB: d, actions: actions} }

// List returns every automation with its triggers and actions inlined.
func (s *Store) List(ctx context.Context, systemID int64) ([]Automation, error) {
	tx, err := s.DB.Read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return ListTx(ctx, tx, systemID)
}

// ListTx reads rules and their children from the caller's consistent snapshot.
func ListTx(ctx context.Context, tx *sql.Tx, systemID int64) ([]Automation, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, name, order_index, enabled, suspended,
		       created_at, updated_at
		FROM automations WHERE system_id = ?
		ORDER BY order_index, id
	`, systemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Automation
	for rows.Next() {
		var a Automation
		var enabled, suspended int
		if err := rows.Scan(&a.ID, &a.Name, &a.OrderIndex, &enabled, &suspended,
			&a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		a.Enabled = enabled == 1
		a.Suspended = suspended == 1
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(out) == 0 {
		return nil, nil
	}

	// Index only after the slice has stopped growing so pointers stay valid.
	byID := make(map[int64]*Automation, len(out))
	for i := range out {
		byID[out[i].ID] = &out[i]
	}
	const scope = `automation_id IN (SELECT id FROM automations WHERE system_id = ?)`
	if err := loadChildren(ctx, tx, scope, systemID, byID); err != nil {
		return nil, err
	}
	return out, nil
}

// AutomationNamesAssigningRenderedLayout lists automations in the layout's
// filing system whose "Assign folder layout" action points at it.
func AutomationNamesAssigningRenderedLayout(
	ctx context.Context,
	q systems.Queryer,
	layoutID int64,
) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT DISTINCT a.name
		  FROM automation_actions aa
		  JOIN automations a ON a.id = aa.automation_id
		  JOIN storage_paths sp ON sp.id = ? AND sp.system_id = a.system_id
		 WHERE aa.kind = 'assign_storage_path'
		   AND json_type(aa.params_json, '$.storage_path_id') = 'integer'
		   AND json_extract(aa.params_json, '$.storage_path_id') = sp.id
		 ORDER BY a.name`, layoutID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// Get returns one automation by ID or sql.ErrNoRows.
func (s *Store) Get(ctx context.Context, systemID, id int64) (*Automation, error) {
	var a Automation
	var enabled, suspended int
	err := s.DB.Read.QueryRowContext(ctx, `
		SELECT id, name, order_index, enabled, suspended,
		       created_at, updated_at
		FROM automations WHERE system_id = ? AND id = ?
	`, systemID, id).Scan(&a.ID, &a.Name, &a.OrderIndex, &enabled, &suspended,
		&a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return nil, err
	}
	a.Enabled = enabled == 1
	a.Suspended = suspended == 1
	if err := loadChildren(ctx, s.DB.Read, `automation_id = ?`, id, map[int64]*Automation{id: &a}); err != nil {
		return nil, err
	}
	return &a, nil
}

type rowQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Read each child table separately to avoid multiplying triggers by actions.
func loadChildren(ctx context.Context, q rowQuery, scope string, arg int64, byID map[int64]*Automation) error {
	rows, err := q.QueryContext(ctx, `
		SELECT automation_id, id, type,
		       COALESCE(filter_path, ''), COALESCE(filter_filename, ''),
		       COALESCE(filter_mailrule_id, 0),
		       COALESCE(filter_tag_id, 0), COALESCE(filter_corr_id, 0),
		       COALESCE(filter_title_re, ''),
		       COALESCE(filter_content_re, ''),
		       COALESCE(filter_email_from, ''),
		       COALESCE(filter_email_subject, ''),
		       COALESCE(filter_email_folder, ''),
		       filter_email_has_attachment
		FROM automation_triggers WHERE `+scope+` ORDER BY automation_id, id
	`, arg)
	if err != nil {
		return err
	}
	defer rows.Close()

	var atmID int64
	for rows.Next() {
		var t Trigger
		var hasAtt sql.NullInt64
		if err := rows.Scan(&atmID, &t.ID, &t.Type,
			&t.FilterPath, &t.FilterFilename, &t.FilterMailRuleID,
			&t.FilterTagID, &t.FilterCorrID, &t.FilterTitleRE,
			&t.FilterContentRE,
			&t.FilterEmailFrom, &t.FilterEmailSubject, &t.FilterEmailFolder,
			&hasAtt); err != nil {
			return err
		}
		if hasAtt.Valid {
			b := hasAtt.Int64 != 0
			t.FilterEmailHasAttachment = &b
		}
		t.TypeCode = TriggerToCode(t.Type)
		rule := byID[atmID]
		rule.Triggers = append(rule.Triggers, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	rows, err = q.QueryContext(ctx, `
		SELECT automation_id, question, answer_type, choices
		FROM automation_asks WHERE `+scope, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ask Ask
		var choicesJSON string
		if err := rows.Scan(&atmID, &ask.Question, &ask.Answer.Type, &choicesJSON); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(choicesJSON), &ask.Answer.Choices); err != nil {
			return fmt.Errorf("decode automation ask %d: %w", atmID, err)
		}
		byID[atmID].Ask = &ask
	}
	if err := rows.Err(); err != nil {
		return err
	}

	rows, err = q.QueryContext(ctx, `
		SELECT automation_id, id, order_index, kind, COALESCE(when_answer, ''), params_json
		FROM automation_actions WHERE `+scope+` ORDER BY automation_id, order_index, id
	`, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a Action
		var raw string
		if err := rows.Scan(&atmID, &a.ID, &a.OrderIndex, &a.Kind, &a.When, &raw); err != nil {
			return err
		}
		a.Params = map[string]any{}
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &a.Params); err != nil {
				return fmt.Errorf("decode automation action %d: %w", a.ID, err)
			}
		}
		rule := byID[atmID]
		rule.Actions = append(rule.Actions, a)
	}
	return rows.Err()
}

// Create inserts an automation + its triggers + actions in one write tx.
// The caller-supplied ID fields on triggers/actions are ignored;
// DB-generated IDs come back on the returned Automation.
//
// Refuses when the triggers + actions content-match an existing rule
// (any owner, any enabled state) — see findMatching. Returns
// *ErrDuplicateRule; the API surface maps it to 409 duplicate_rule so
// the SPA can steer the operator to the existing row.
func (s *Store) Create(ctx context.Context, systemID int64, a Automation) (*Automation, error) {
	var id int64
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.CreateInTx(ctx, tx, systemID, a)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, systemID, id)
}

func (s *Store) CreateInTx(ctx context.Context, tx *sql.Tx, systemID int64, a Automation) (int64, error) {
	if a.Name == "" {
		return 0, errors.New("automations: name required")
	}
	if err := normalizeAsk(ctx, tx, systemID, &a); err != nil {
		return 0, err
	}
	if err := ValidateTriggers(a.Triggers); err != nil {
		return 0, err
	}
	if err := s.validateActions(ctx, tx, systemID, a.Actions); err != nil {
		return 0, err
	}
	if match, err := s.findMatching(ctx, systemID, &a, 0); err != nil {
		return 0, err
	} else if match != nil {
		return 0, match
	}
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx, `
			INSERT INTO automations(system_id, name, order_index, enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
		`, systemID, a.Name, a.OrderIndex, boolInt(a.Enabled), now, now)
	if err != nil {
		return 0, err
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := writeTriggers(ctx, tx, newID, a.Triggers, now); err != nil {
		return 0, err
	}
	if err := writeAsk(ctx, tx, newID, a.Ask); err != nil {
		return 0, err
	}
	if err := s.writeActions(ctx, tx, newID, a.Actions, now); err != nil {
		return 0, err
	}
	if err := validateAskLimit(ctx, tx, systemID); err != nil {
		return 0, err
	}
	return newID, nil
}

// Update applies a sparse patch — only the non-nil fields of `p` are
// written. An empty Name (`*p.Name == ""`) is rejected; every other
// field can be independently updated. `Triggers`/`Actions` replace the
// child rows wholesale when set (an empty slice clears them). Leave
// the pointer nil to keep the existing rows untouched — this is what
// lets the SPA send `{enabled:false}` without a full automation body.
//
// Refuses when the post-patch shape would content-match a different
// row (see findMatching); returns *ErrDuplicateRule which the API
// surface maps to 409.
func (s *Store) Update(ctx context.Context, systemID, id int64, p AutomationPatch) (*Automation, error) {
	var resultID int64
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		resultID, err = s.UpdateInTx(ctx, tx, systemID, id, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, systemID, resultID)
}

func (s *Store) UpdateInTx(ctx context.Context, tx *sql.Tx, systemID, id int64, p AutomationPatch) (int64, error) {
	if p.Name != nil && *p.Name == "" {
		return 0, errors.New("automations: name cannot be empty")
	}
	orig, err := s.Get(ctx, systemID, id)
	if err != nil {
		return 0, err
	}
	ask, askSet, err := decodeAskPatch(p.Ask)
	if err != nil {
		return 0, err
	}
	post := applyPatch(orig, p)
	if askSet {
		post.Ask = ask
	}
	if err := normalizeAsk(ctx, tx, systemID, post); err != nil {
		return 0, err
	}
	if p.Actions != nil || askSet {
		actions := post.Actions
		p.Actions = &actions
	}
	if err := ValidateTriggers(post.Triggers); err != nil {
		return 0, err
	}
	if err := s.validateActions(ctx, tx, systemID, post.Actions); err != nil {
		return 0, err
	}
	if match, err := s.findMatching(ctx, systemID, post, id); err != nil {
		return 0, err
	} else if match != nil {
		return 0, match
	}
	if err := s.applyFieldUpdate(ctx, tx, id, p); err != nil {
		return 0, err
	}
	if err := validateAskLimit(ctx, tx, systemID); err != nil {
		return 0, err
	}
	return id, nil
}

// applyPatch returns a new Automation with the patch's non-nil fields
// applied over orig. Used to build the post-patch shape for the
// dedup check without mutating orig.
func applyPatch(orig *Automation, p AutomationPatch) *Automation {
	out := *orig
	if p.Name != nil {
		out.Name = *p.Name
	}
	if p.OrderIndex != nil {
		out.OrderIndex = *p.OrderIndex
	}
	if p.Enabled != nil {
		out.Enabled = *p.Enabled
	}
	if p.Triggers != nil {
		out.Triggers = *p.Triggers
	}
	if p.Actions != nil {
		out.Actions = *p.Actions
	}
	return &out
}

// applyFieldUpdate runs the SQL for an in-place patch on a single
// automation row. Handles the sparse-field UPDATE plus the wholesale
// child-row replacement for Triggers / Actions.
func (s *Store) applyFieldUpdate(ctx context.Context, tx *sql.Tx, id int64, p AutomationPatch) error {
	now := time.Now().Unix()
	if err := patchFields(ctx, tx, id, p, now); err != nil {
		return err
	}
	if p.Triggers != nil {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM automation_triggers WHERE automation_id = ?`, id); err != nil {
			return err
		}
		if err := writeTriggers(ctx, tx, id, *p.Triggers, now); err != nil {
			return err
		}
	}
	if ask, set, err := decodeAskPatch(p.Ask); err != nil {
		return err
	} else if set {
		if err := writeAsk(ctx, tx, id, ask); err != nil {
			return err
		}
	}
	if p.Actions != nil {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM automation_actions WHERE automation_id = ?`, id); err != nil {
			return err
		}
		if err := s.writeActions(ctx, tx, id, *p.Actions, now); err != nil {
			return err
		}
	}
	return nil
}

// patchFields runs the sparse UPDATE against automations. Composed
// from the non-nil fields of p; updated_at is always set.
func patchFields(ctx context.Context, tx *sql.Tx, id int64, p AutomationPatch, now int64) error {
	sets := []string{"updated_at = ?"}
	args := []any{now}
	if p.Name != nil {
		sets = append(sets, "name = ?")
		args = append(args, *p.Name)
	}
	if p.OrderIndex != nil {
		sets = append(sets, "order_index = ?")
		args = append(args, *p.OrderIndex)
	}
	if p.Enabled != nil {
		sets = append(sets, "enabled = ?")
		args = append(args, boolInt(*p.Enabled))
	}
	args = append(args, id)
	res, err := tx.ExecContext(ctx,
		"UPDATE automations SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// findMatching scans existing automations for one whose triggers +
// actions content-match a's. Returns *ErrDuplicateRule on hit, nil on
// no match. excludeID skips the self-match case: when Update is
// checking whether a's post-patch shape collides with a DIFFERENT
// row, pass a's own id so a in-place update isn't blocked.
func (s *Store) findMatching(ctx context.Context, systemID int64, a *Automation, excludeID int64) (*ErrDuplicateRule, error) {
	targetSig, err := signatureOf(a)
	if err != nil {
		return nil, err
	}
	rows, err := s.List(ctx, systemID)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].ID == excludeID {
			continue
		}
		sig, err := signatureOf(&rows[i])
		if err != nil {
			return nil, err
		}
		if sig == targetSig {
			return &ErrDuplicateRule{
				ExistingID:      rows[i].ID,
				ExistingName:    rows[i].Name,
				ExistingEnabled: rows[i].Enabled,
			}, nil
		}
	}
	return nil, nil
}

// Delete removes an automation; children cascade via FK.
func (s *Store) Delete(ctx context.Context, systemID, id int64) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.DeleteInTx(ctx, tx, systemID, id) })
}

func (s *Store) DeleteInTx(ctx context.Context, tx *sql.Tx, systemID, id int64) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM automations WHERE system_id = ? AND id = ?`, systemID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ByTrigger returns enabled, active automations whose triggers include the given
// type, ordered for evaluation. Used by the postingest hook.
func (s *Store) ByTrigger(ctx context.Context, systemID int64, t TriggerType) ([]Automation, error) {
	rows, err := s.DB.Read.QueryContext(ctx, `
		SELECT DISTINCT a.id
		FROM automations a
		JOIN automation_triggers t ON t.automation_id = a.id
		WHERE a.system_id = ? AND a.enabled = 1 AND a.suspended = 0 AND t.type = ?
		ORDER BY a.order_index, a.id
	`, systemID, string(t))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Automation, 0, len(ids))
	for _, id := range ids {
		a, err := s.Get(ctx, systemID, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, nil
}

func writeTriggers(ctx context.Context, tx *sql.Tx, atmID int64, trs []Trigger, now int64) error {
	var systemID int64
	if err := tx.QueryRowContext(ctx, `SELECT system_id FROM automations WHERE id = ?`, atmID).Scan(&systemID); err != nil {
		return err
	}
	if err := validateTriggerReferences(ctx, tx, systemID, trs); err != nil {
		return err
	}
	for _, t := range trs {
		t.Type = normalizedTriggerType(t)
		var hasAtt any
		if t.FilterEmailHasAttachment != nil {
			if *t.FilterEmailHasAttachment {
				hasAtt = int64(1)
			} else {
				hasAtt = int64(0)
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO automation_triggers(
				automation_id, type,
				filter_path, filter_filename, filter_mailrule_id,
				filter_tag_id, filter_corr_id, filter_title_re,
				filter_content_re,
				filter_email_from, filter_email_subject, filter_email_folder,
				filter_email_has_attachment,
				created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, atmID, string(t.Type),
			nullIfEmpty(t.FilterPath), nullIfEmpty(t.FilterFilename),
			nullIfZero(t.FilterMailRuleID),
			nullIfZero(t.FilterTagID), nullIfZero(t.FilterCorrID),
			nullIfEmpty(t.FilterTitleRE),
			nullIfEmpty(t.FilterContentRE),
			nullIfEmpty(t.FilterEmailFrom), nullIfEmpty(t.FilterEmailSubject),
			nullIfEmpty(t.FilterEmailFolder), hasAtt,
			now)
		if err != nil {
			return err
		}
	}
	return nil
}

// TriggerError identifies invalid rule input separately from a failed DB read.
type TriggerError struct{ error }

// Check all filter references in at most two queries, even for a long rule.
func validateTriggerReferences(ctx context.Context, q systems.Queryer, systemID int64, triggers []Trigger) error {
	var tags, correspondents []int64
	for _, tr := range triggers {
		if tr.FilterTagID != 0 {
			tags = append(tags, tr.FilterTagID)
		}
		if tr.FilterCorrID != 0 {
			correspondents = append(correspondents, tr.FilterCorrID)
		}
	}
	for _, ref := range []struct {
		table string
		ids   []int64
	}{{"tags", tags}, {"correspondents", correspondents}} {
		if len(ref.ids) == 0 {
			continue
		}
		raw, err := json.Marshal(ref.ids)
		if err != nil {
			return err
		}
		var missing int64
		err = q.QueryRowContext(ctx, `
			SELECT requested.value FROM json_each(?) requested
			WHERE NOT EXISTS (
				SELECT 1 FROM `+ref.table+` WHERE system_id = ? AND id = requested.value
			) LIMIT 1`, string(raw), systemID).Scan(&missing)
		if err == nil {
			return &TriggerError{fmt.Errorf("unknown %s id %d", ref.table, missing)}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func ValidateTriggers(triggers []Trigger) error {
	return validateTriggers(triggers, nil)
}

func validateTriggers(triggers []Trigger, patterns triggerPatterns) error {
	for i, trigger := range triggers {
		kind := normalizedTriggerType(trigger)
		if TriggerToCode(kind) == 0 {
			return fmt.Errorf("automations: trigger %d: unsupported type", i+1)
		}
		globs := []struct{ name, pattern string }{
			{"path", trigger.FilterPath},
			{"filename", trigger.FilterFilename},
			{"email_from", trigger.FilterEmailFrom},
			{"email_subject", trigger.FilterEmailSubject},
		}
		for _, glob := range globs {
			name, pattern := glob.name, glob.pattern
			if pattern != "" {
				if _, err := filepath.Match(pattern, ""); err != nil {
					return fmt.Errorf("automations: trigger %d: invalid %s glob: %w", i+1, name, err)
				}
			}
		}
		regexes := []struct{ name, pattern string }{
			{"title", trigger.FilterTitleRE},
			{"content", trigger.FilterContentRE},
		}
		for _, regex := range regexes {
			name, pattern := regex.name, regex.pattern
			if pattern != "" {
				if _, err := patterns.compile(pattern); err != nil {
					return fmt.Errorf("automations: trigger %d: invalid %s regex: %w", i+1, name, err)
				}
			}
		}
	}
	return nil
}

func normalizedTriggerType(trigger Trigger) TriggerType {
	if trigger.Type != "" {
		return trigger.Type
	}
	return TriggerFromCode(trigger.TypeCode)
}

func (a Action) orderAt(index int) int {
	if a.OrderIndex == 0 {
		return index
	}
	return a.OrderIndex
}

// SortDraftActions fills in default orders and sorts the proposal in place.
// Ties keep insertion order, just like loading saved actions by order_index, id.
func SortDraftActions(actions []Action) {
	for i := range actions {
		actions[i].OrderIndex = actions[i].orderAt(i)
	}
	slices.SortStableFunc(actions, func(a, b Action) int {
		return cmp.Compare(a.OrderIndex, b.OrderIndex)
	})
}

func (s *Store) writeActions(ctx context.Context, tx *sql.Tx, atmID int64, acts []Action, now int64) error {
	var systemID int64
	if err := tx.QueryRowContext(ctx, `SELECT system_id FROM automations WHERE id = ?`, atmID).Scan(&systemID); err != nil {
		return err
	}
	for i, a := range acts {
		if err := s.actions.validate(ctx, tx, systemID, a); err != nil {
			return err
		}
		if a.Kind == "" {
			return fmt.Errorf("automations: action kind required")
		}
		params := a.Params
		if params == nil {
			params = map[string]any{}
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO automation_actions(automation_id, order_index, kind, when_answer, params_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?)
		`, atmID, a.orderAt(i), a.Kind, nullIfEmpty(a.When), string(raw), now); err != nil {
			return err
		}
	}
	return nil
}

func writeAsk(ctx context.Context, tx *sql.Tx, atmID int64, ask *Ask) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM automation_asks WHERE automation_id = ?`, atmID); err != nil {
		return err
	}
	if ask == nil {
		return nil
	}
	choicesList := ask.Answer.Choices
	if choicesList == nil {
		choicesList = []string{}
	}
	choices, err := json.Marshal(choicesList)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO automation_asks(automation_id, question, answer_type, choices)
		VALUES (?, ?, ?, ?)
	`, atmID, ask.Question, ask.Answer.Type, string(choices))
	return err
}

func validateAskLimit(ctx context.Context, tx *sql.Tx, systemID int64) error {
	var count int
	if err := tx.QueryRowContext(ctx, `
		SELECT count(*)
		FROM automation_asks q
		JOIN automations a ON a.id = q.automation_id
		WHERE a.system_id = ? AND a.enabled = 1 AND a.suspended = 0
	`, systemID).Scan(&count); err != nil {
		return err
	}
	if count > MaxEnabledAsks {
		return fmt.Errorf("automations: at most %d enabled asks are allowed per filing system", MaxEnabledAsks)
	}
	return nil
}

func (s *Store) validateActions(ctx context.Context, tx *sql.Tx, systemID int64, actions []Action) error {
	for i, action := range actions {
		if err := s.actions.validate(ctx, tx, systemID, action); err != nil {
			return fmt.Errorf("automations: action %d (%q): %w", i+1, action.Kind, err)
		}
	}
	return nil
}

func validateActionReference(ctx context.Context, d systems.Queryer, systemID int64, params map[string]any, key, table string) error {
	id, err := requiredActionID(params, key)
	if err != nil {
		return err
	}
	return validateReferences(ctx, d, systemID, table, []int64{id})
}

func validateReferences(ctx context.Context, d systems.Queryer, systemID int64, table string, ids []int64) error {
	for _, id := range ids {
		if table == "users" {
			ok, err := systems.CanEnter(ctx, d, id, systemID)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("owner cannot enter system")
			}
			continue
		}
		var exists int
		query := "SELECT 1 FROM " + table + " WHERE system_id = ? AND id = ?"
		if table == "documents" {
			query += " AND trashed_at IS NULL"
		}
		if err := d.QueryRowContext(ctx, query, systemID, id).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("unknown %s id %d", table, id)
			}
			return err
		}
	}
	return nil
}

func requiredActionID(params map[string]any, key string) (int64, error) {
	id, ok := positiveInteger(params[key])
	if !ok {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return id, nil
}

func requiredActionIDs(params map[string]any, key string) ([]int64, error) {
	ids, err := actionIDs(params[key])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s requires at least one id", key)
	}
	return ids, nil
}

func actionIDs(value any) ([]int64, error) {
	var values []any
	switch typed := value.(type) {
	case []any:
		values = typed
	case []int64:
		values = make([]any, len(typed))
		for i, id := range typed {
			values[i] = id
		}
	case []int:
		values = make([]any, len(typed))
		for i, id := range typed {
			values[i] = id
		}
	default:
		return nil, errors.New("must be an array of positive integers")
	}
	ids := make([]int64, 0, len(values))
	for _, value := range values {
		id, ok := positiveInteger(value)
		if !ok {
			return nil, errors.New("must contain only positive integers")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func positiveInteger(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		id := int64(typed)
		return id, typed == float64(id) && id > 0
	case json.Number:
		id, err := typed.Int64()
		return id, err == nil && id > 0
	case int:
		return int64(typed), typed > 0
	case int64:
		return typed, typed > 0
	default:
		return 0, false
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullIfZero(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}
