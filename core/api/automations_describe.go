// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/automations"
)

// DescribeAutomation resolves only the rule's metadata, never document text or
// account details. The description is for review; creation still validates it.
func (s *Server) DescribeAutomation(w http.ResponseWriter, r *http.Request) {
	systemID, ok := s.automationDraftSystem(w, r)
	if !ok {
		return
	}
	var rule automations.Automation
	if err := decodeJSON(r, &rule); err != nil || len(rule.Triggers) == 0 || len(rule.Actions) == 0 {
		s.writeError(w, http.StatusBadRequest, "invalid_rule", "provide valid triggers and actions")
		return
	}
	if err := automations.ValidateTriggers(rule.Triggers); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid_trigger", err.Error())
		return
	}
	tx, err := s.DB.Read.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.serverErr(w, "automations.describe", err)
		return
	}
	defer tx.Rollback()
	description, err := describeAutomation(r.Context(), tx, systemID, rule)
	if errors.Is(err, errMissingTagIDs) {
		s.writeError(w, http.StatusBadRequest, "invalid_action", err.Error())
		return
	}
	if errors.Is(err, errTooManyRuleReferences) {
		s.writeError(w, http.StatusBadRequest, "too_many_references", err.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, http.StatusBadRequest, "unknown_reference", "check metadata IDs in this filing system")
		return
	}
	if err != nil {
		s.serverErr(w, "automations.describe", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"description": description})
}

var (
	errTooManyRuleReferences = errors.New("a review can include up to 100 metadata references")
	errMissingTagIDs         = errors.New("tag_ids requires at least one id")
)

func describeAutomation(ctx context.Context, tx *sql.Tx, systemID int64, rule automations.Automation) (string, error) {
	// Resolve only referenced IDs. A foreign ID is indistinguishable from
	// a missing one; neither can produce a misleading confirmation.
	var err error
	references := 0
	label := func(table string, id any) string {
		if err != nil {
			return ""
		}
		references++
		if references > 100 {
			err = errTooManyRuleReferences
			return ""
		}
		switch id.(type) {
		case int64, json.Number:
		default:
			err = sql.ErrNoRows
			return ""
		}
		column := "name"
		if table == "jd_categories" {
			column = "code || ' ' || name"
		}
		var name string
		err = tx.QueryRowContext(ctx, "SELECT "+column+" FROM "+table+" WHERE system_id=? AND id=?", systemID, id).Scan(&name)
		return fmt.Sprintf("%q", name)
	}
	var lines []string
	for i, t := range rule.Triggers {
		event := "When "
		if i > 0 {
			event = "Or when "
		}
		switch t.TypeCode {
		case automations.CodeConsumption:
			event += "a document arrives, before extraction"
		case automations.CodeDocumentAdded:
			event += "a new document has been read"
		case automations.CodeDocumentUpdated:
			event += "document metadata changes"
		}
		conditions := []string{event}
		if t.FilterCorrID != 0 {
			conditions = append(conditions, "the sender is "+label("correspondents", t.FilterCorrID))
		}
		if t.FilterTagID != 0 {
			conditions = append(conditions, "it has tag "+label("tags", t.FilterTagID))
		}
		for _, filter := range []struct{ name, pattern string }{
			{"title matches", t.FilterTitleRE}, {"text matches", t.FilterContentRE},
			{"path matches", t.FilterPath}, {"filename matches", t.FilterFilename},
			{"email from matches", t.FilterEmailFrom}, {"subject matches", t.FilterEmailSubject}, {"mail folder is", t.FilterEmailFolder},
		} {
			if filter.pattern != "" {
				conditions = append(conditions, fmt.Sprintf("%s %q", filter.name, filter.pattern))
			}
		}
		if t.FilterMailRuleID != 0 {
			conditions = append(conditions, fmt.Sprintf("mail rule is #%d", t.FilterMailRuleID))
		}
		if t.FilterEmailHasAttachment != nil {
			conditions = append(conditions, fmt.Sprintf("email has attachments: %t", *t.FilterEmailHasAttachment))
		}
		lines = append(lines, strings.Join(conditions, " and "))
	}
	if ask := rule.Ask; ask != nil {
		answers := "yes/no"
		if ask.Answer.Type == "choice" {
			answers = fmt.Sprintf("%q", ask.Answer.Choices)
		}
		lines = append(lines, fmt.Sprintf("Ask the classifier: %q (%s)", ask.Question, answers))
	}
	automations.SortDraftActions(rule.Actions)
	for i, action := range rule.Actions {
		params := action.Params
		var effect string
		switch action.Kind {
		case "assign_title":
			effect = fmt.Sprintf("Set title to %q", params["template"])
		case "assign_tags", "remove_tags", "remove_correspondents":
			table, key := "tags", "tag_ids"
			effect = "Add tags "
			if action.Kind == "remove_tags" {
				effect = "Remove tags "
			} else if action.Kind == "remove_correspondents" {
				table, key = "correspondents", "correspondent_ids"
				effect = "Remove correspondents "
			}
			ids, _ := params[key].([]any)
			if len(ids) == 0 {
				if table == "tags" {
					return "", errMissingTagIDs
				}
				effect = "Remove all correspondents"
				break
			}
			var names []string
			for _, id := range ids {
				names = append(names, label(table, id))
				if err != nil {
					return "", err
				}
			}
			effect += strings.Join(names, ", ")
		case "assign_correspondent":
			effect = "Set sender to " + label("correspondents", params["correspondent_id"])
		case "assign_jd_category":
			effect = "File in " + label("jd_categories", params["jd_category_id"])
		case "assign_storage_path":
			effect = "Use folder layout " + label("storage_paths", params["storage_path_id"])
		case "remove_storage_path":
			effect = "Use the default folder layout"
		case "assign_owner":
			id, ok := params["owner_id"].(json.Number)
			if !ok {
				return "", sql.ErrNoRows
			}
			effect = "Assign owner account #" + id.String()
		case "assign_custom_field":
			value, _ := json.Marshal(params["value"])
			effect = "Set " + label("custom_fields", params["field_id"]) + " to " + string(value)
		case "remove_custom_field":
			effect = "Clear " + label("custom_fields", params["field_id"])
		case "discard":
			effect = "Move to Trash"
		default:
			// Preserve parameters for compiled actions outside the visual editor.
			raw, _ := json.Marshal(params)
			effect = fmt.Sprintf("Run %q with %s", action.Kind, raw)
		}
		if action.When != "" {
			effect = fmt.Sprintf("If %q: %s", action.When, effect)
		}
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, effect))
	}
	return strings.Join(lines, "\n"), err
}
