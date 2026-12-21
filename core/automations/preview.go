// SPDX-License-Identifier: AGPL-3.0-or-later

package automations

import (
	"context"
	"database/sql"
	"encoding/json"
)

type PreviewMatch struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type PreviewResult struct {
	Checked    int            `json:"checked"`
	Matches    []PreviewMatch `json:"matches"`
	Untestable int            `json:"untestable"`
}

// Preview tests current document state, not the events that led to it. where
// must be the document list's trusted live, latest-visible predicate for d.
func (s *Store) Preview(ctx context.Context, systemID int64, triggers []Trigger, where string, args []any) (PreviewResult, error) {
	out := PreviewResult{Matches: []PreviewMatch{}}
	patterns := triggerPatterns{}
	if err := validateTriggers(triggers, patterns); err != nil {
		return out, &TriggerError{err}
	}
	eligible := make([]*Trigger, 0, len(triggers))
	var content, sender, tags bool
	for i := range triggers {
		tr := &triggers[i]
		if normalizedTriggerType(*tr) == TriggerConsumption || tr.needsSource() {
			out.Untestable++
			continue
		}
		eligible = append(eligible, tr)
		content = content || tr.FilterContentRE != ""
		sender = sender || tr.FilterCorrID != 0
		tags = tags || tr.FilterTagID != 0
	}

	tx, err := s.DB.Read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := validateTriggerReferences(ctx, tx, systemID, triggers); err != nil {
		return out, err
	}
	if len(eligible) == 0 {
		return out, nil
	}

	// SQLite evaluates CASE lazily. Stream one snapshot per document, without
	// reading OCR text or joining metadata that no testable trigger needs.
	rows, err := tx.QueryContext(ctx, `
		SELECT d.id, COALESCE(d.title, ''),
		       CASE WHEN ? THEN COALESCE(d.content, '') ELSE '' END,
		       CASE WHEN ? THEN `+snapshotSender+` END,
		       CASE WHEN ? THEN (
		           SELECT json_group_object(CAST(tag_id AS TEXT), json('true'))
		           FROM document_tags WHERE document_id = d.id AND classifier_owned = 0
		       ) END
		FROM documents d WHERE `+where+`
		ORDER BY d.created_at DESC, d.id DESC LIMIT 100`, append([]any{content, sender, tags}, args...)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var snap docSnapshot
	for rows.Next() {
		var id int64
		var tagIDs sql.RawBytes
		if err := rows.Scan(&id, &snap.Title, &snap.Content, &snap.CorrespondentID, &tagIDs); err != nil {
			return out, err
		}
		if tags {
			clear(snap.TagIDs)
			if err := json.Unmarshal(tagIDs, &snap.TagIDs); err != nil {
				return out, err
			}
		}
		out.Checked++
		for _, tr := range eligible {
			if matchesTrigger(*tr, &snap, Context{DocID: id}, patterns) {
				out.Matches = append(out.Matches, PreviewMatch{ID: id, Title: snap.Title})
				break
			}
		}
	}
	return out, rows.Err()
}
