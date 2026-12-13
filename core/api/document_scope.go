// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/lang"
	"github.com/johnnybravo-xyz/suchi/core/searchquery"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
)

const maxDocumentScopeIDs = 100

type documentScope struct {
	Query                string
	Version              searchquery.VersionMode
	VersionExplicit      bool
	DocumentIDs          []int64
	JDCategoryID         int64
	Sensitivity          string
	TagIDs               []int64
	CorrespondentIDs     []int64
	CorrespondentMissing bool
	CreatedAtGTE         *int64
	CreatedAtLTE         *int64
	Language             string
	ShareLink            string
}

type documentScopeError struct {
	Code    string
	Message string
}

func (e *documentScopeError) Error() string { return e.Message }

func documentScopeFromQuery(values url.Values) (documentScope, error) {
	scope := documentScope{Query: strings.TrimSpace(values.Get("q"))}
	var err error
	if rawVersion := strings.TrimSpace(values.Get("version")); rawVersion != "" {
		scope.Version, err = parseVersionMode(rawVersion)
		if err != nil {
			return documentScope{}, &documentScopeError{
				Code: "bad_version", Message: "version must be latest, all, or older",
			}
		}
		scope.VersionExplicit = true
	}
	if scope.DocumentIDs, err = parseBoundedCSVIDs(values.Get("document_ids"), maxDocumentScopeIDs); err != nil {
		return documentScope{}, &documentScopeError{
			Code: "bad_document_ids", Message: fmt.Sprintf("document_ids must contain at most %d positive integers", maxDocumentScopeIDs),
		}
	}
	if scope.JDCategoryID, err = optionalPositiveID(values.Get("jd_category_id")); err != nil {
		return documentScope{}, &documentScopeError{Code: "bad_jd_category_id", Message: "jd_category_id must be a positive integer"}
	}
	scope.Sensitivity = values.Get("sensitivity")
	if scope.Sensitivity != "" && !SensitivityLevels[scope.Sensitivity] {
		return documentScope{}, &documentScopeError{Code: "bad_sensitivity", Message: "sensitivity must be one of \"\", public, internal, confidential, restricted"}
	}
	if scope.TagIDs, err = parseBoundedCSVIDs(values.Get("tags__id__in"), maxDocumentScopeIDs); err != nil {
		return documentScope{}, &documentScopeError{Code: "bad_tags", Message: "tags__id__in " + err.Error()}
	}
	if scope.CorrespondentIDs, err = parseBoundedCSVIDs(values.Get("correspondents__id__in"), maxDocumentScopeIDs); err != nil {
		return documentScope{}, &documentScopeError{Code: "bad_correspondents", Message: "correspondents__id__in " + err.Error()}
	}
	switch raw := strings.TrimSpace(values.Get("correspondents__isnull")); raw {
	case "":
	case "true", "1":
		scope.CorrespondentMissing = true
	default:
		return documentScope{}, &documentScopeError{Code: "bad_correspondents", Message: "correspondents__isnull must be true"}
	}
	if scope.CorrespondentMissing && len(scope.CorrespondentIDs) > 0 {
		return documentScope{}, &documentScopeError{Code: "bad_correspondents", Message: "correspondents__isnull cannot be combined with correspondents__id__in"}
	}
	if scope.CreatedAtGTE, err = optionalNonNegativeInt(values.Get("created_at__gte")); err != nil {
		return documentScope{}, &documentScopeError{Code: "bad_created_at_gte", Message: "created_at__gte must be a non-negative unix seconds integer"}
	}
	if scope.CreatedAtLTE, err = optionalNonNegativeInt(values.Get("created_at__lte")); err != nil {
		return documentScope{}, &documentScopeError{Code: "bad_created_at_lte", Message: "created_at__lte must be a non-negative unix seconds integer"}
	}
	if scope.Language, err = normalizedScopeLanguage(values.Get("lang")); err != nil {
		return documentScope{}, &documentScopeError{Code: "bad_lang", Message: "lang must be a 2 or 3 letter language code"}
	}
	scope.ShareLink = strings.TrimSpace(values.Get("share_link"))
	if scope.ShareLink != "" && scope.ShareLink != "active" {
		return documentScope{}, &documentScopeError{Code: "bad_share_link", Message: `share_link must be "active"`}
	}
	return scope, nil
}

func documentScopeFromSavedViewJSON(raw string) (documentScope, error) {
	normalized, err := NormalizeSavedViewFilterJSON(raw)
	if err != nil {
		return documentScope{}, err
	}
	decoder := json.NewDecoder(strings.NewReader(normalized))
	decoder.UseNumber()
	var values map[string]any
	if err := decoder.Decode(&values); err != nil {
		return documentScope{}, err
	}
	scope := documentScope{}
	if value, ok := values["q"].(string); ok {
		scope.Query = value
	}
	if value, exists := values["version"]; exists && value != nil {
		raw, ok := value.(string)
		if !ok {
			return documentScope{}, &savedViewFilterError{message: "filter key version must be latest, all, or older"}
		}
		scope.Version, err = parseVersionMode(raw)
		if err != nil {
			return documentScope{}, &savedViewFilterError{message: "filter key version must be latest, all, or older"}
		}
		scope.VersionExplicit = true
	}
	if scope.DocumentIDs, err = scopeIDs(values["document_ids"]); err != nil || len(scope.DocumentIDs) > maxDocumentScopeIDs {
		return documentScope{}, &savedViewFilterError{message: "filter key document_ids must contain 1 to 100 ids"}
	}
	if scope.JDCategoryID, err = scopeID(values["jd_category_id"]); err != nil {
		return documentScope{}, &savedViewFilterError{message: "filter key jd_category_id must be a positive integer"}
	}
	if value, exists := values["sensitivity"]; exists && value != nil {
		scope.Sensitivity, _ = value.(string)
		if !SensitivityLevels[scope.Sensitivity] {
			return documentScope{}, &savedViewFilterError{message: "filter key sensitivity is invalid"}
		}
	}
	if scope.TagIDs, err = scopeIDs(values["tags__id__in"]); err != nil || len(scope.TagIDs) > maxDocumentScopeIDs {
		return documentScope{}, &savedViewFilterError{message: "filter key tags__id__in must contain at most 100 unique positive integers"}
	}
	if scope.CorrespondentIDs, err = scopeIDs(values["correspondents__id__in"]); err != nil || len(scope.CorrespondentIDs) > maxDocumentScopeIDs {
		return documentScope{}, &savedViewFilterError{message: "filter key correspondents__id__in must contain at most 100 unique positive integers"}
	}
	return scope, nil
}

func appendDocumentScopePredicates(ctx context.Context, where []string, args []any, scope documentScope, principal *pluginapi.Principal) ([]string, []any) {
	if scope.JDCategoryID > 0 {
		where = append(where, "d.jd_category_id = ?")
		args = append(args, scope.JDCategoryID)
	}
	if len(scope.DocumentIDs) > 0 {
		where = append(where, "d.id IN ("+placeholders(len(scope.DocumentIDs))+")")
		for _, id := range scope.DocumentIDs {
			args = append(args, id)
		}
	}
	if scope.Sensitivity != "" {
		where = append(where, "d.sensitivity = ?")
		args = append(args, scope.Sensitivity)
	}
	if len(scope.TagIDs) > 0 {
		where = append(where, `(
			SELECT COUNT(DISTINCT dt.tag_id)
			FROM document_tags dt
			WHERE dt.document_id = d.id AND dt.tag_id IN (`+placeholders(len(scope.TagIDs))+`)
		) = ?`)

		for _, id := range scope.TagIDs {
			args = append(args, id)
		}
		args = append(args, len(scope.TagIDs))
	}
	if len(scope.CorrespondentIDs) > 0 {
		where = append(where, `EXISTS (
			SELECT 1 FROM document_correspondents dc
			WHERE dc.document_id = d.id
			  AND dc.correspondent_id IN (`+placeholders(len(scope.CorrespondentIDs))+`)
		)`)
		for _, id := range scope.CorrespondentIDs {
			args = append(args, id)
		}
	}
	if scope.CorrespondentMissing {
		where = append(where, `NOT EXISTS (
			SELECT 1 FROM document_correspondents dc
			WHERE dc.document_id = d.id
		)`)
	}
	if scope.CreatedAtGTE != nil {
		where = append(where, "d.created_at >= ?")
		args = append(args, *scope.CreatedAtGTE)
	}
	if scope.CreatedAtLTE != nil {
		where = append(where, "d.created_at <= ?")
		args = append(args, *scope.CreatedAtLTE)
	}
	if scope.Language != "" {
		p := searchquery.LanguagePredicate(scope.Language)
		where = append(where, p.SQL)
		args = append(args, p.Args...)
	}
	if scope.ShareLink == "active" {
		where = append(where, "d.trashed_at IS NULL")
		where = append(where, `d.id IN (
			SELECT CAST(shared.value AS INTEGER)
			FROM share_links sl
			JOIN json_each(sl.doc_ids_json) shared
			WHERE sl.system_id = ? AND sl.created_by = ?
			  AND sl.revoked_at IS NULL
			  AND (sl.expires_at IS NULL OR sl.expires_at > unixepoch())
		)`)
		args = append(args, collectionSystemID(ctx, principal), principal.UserID)
		if principal.Role != "admin" {
			where = append(where, "d.owner_id = ?")
			args = append(args, principal.UserID)
		}
	}
	return where, args
}

func resolveDocumentVersionMode(scope documentScope, plan searchquery.Plan, exactRows bool) (searchquery.VersionMode, error) {
	if scope.VersionExplicit {
		switch scope.Version {
		case searchquery.VersionLatest, searchquery.VersionAll, searchquery.VersionOlder:
		default:
			return "", &documentScopeError{
				Code: "bad_version", Message: "version must be latest, all, or older",
			}
		}
	}
	if exactRows {
		if scope.VersionExplicit || plan.VersionExplicit {
			return "", &documentScopeError{
				Code: "incompatible_version", Message: "version cannot be combined with exact document or Trash scopes",
			}
		}
		return searchquery.VersionAll, nil
	}
	if scope.VersionExplicit && plan.VersionExplicit && scope.Version != plan.VersionMode {
		return "", &documentScopeError{
			Code: "conflicting_version", Message: "structured and query version selectors must match",
		}
	}
	if plan.VersionExplicit {
		return plan.VersionMode, nil
	}
	if scope.VersionExplicit {
		return scope.Version, nil
	}
	return searchquery.VersionLatest, nil
}

func parseVersionMode(value string) (searchquery.VersionMode, error) {
	switch mode := searchquery.VersionMode(strings.TrimSpace(value)); mode {
	case searchquery.VersionLatest, searchquery.VersionAll, searchquery.VersionOlder:
		return mode, nil
	default:
		return "", fmt.Errorf("invalid version mode")
	}
}

func normalizedScopeLanguage(value string) (string, error) {
	code := lang.Code(value)
	if code == "" && strings.TrimSpace(value) != "" {
		return "", fmt.Errorf("invalid language code")
	}
	return code, nil
}

func (s *Server) loadSavedViewScope(ctx context.Context, principal *pluginapi.Principal, viewID int64) (documentScope, error) {
	var filterJSON string
	err := s.DB.Read.QueryRowContext(ctx, `
		SELECT filter_json FROM saved_views
		WHERE id = ? AND system_id = ? AND (owner_id = ? OR shared = 1)
	`, viewID, collectionSystemID(ctx, principal), principal.UserID).Scan(&filterJSON)
	if err != nil {
		if err == sql.ErrNoRows {
			return documentScope{}, errNotFound
		}
		return documentScope{}, err
	}
	return documentScopeFromSavedViewJSON(filterJSON)
}

func optionalPositiveID(value string) (int64, error) {
	if strings.TrimSpace(value) == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("not a positive integer")
	}
	return id, nil
}

func optionalNonNegativeInt(value string) (*int64, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number < 0 {
		return nil, fmt.Errorf("not a non-negative integer")
	}
	return &number, nil
}

func scopeID(value any) (int64, error) {
	if value == nil {
		return 0, nil
	}
	var raw string
	switch typed := value.(type) {
	case string:
		raw = typed
	case json.Number:
		raw = typed.String()
	default:
		return 0, fmt.Errorf("not an integer")
	}
	return optionalPositiveID(raw)
}

func scopeIDs(value any) ([]int64, error) {
	if value == nil {
		return nil, nil
	}
	items, ok := value.([]any)
	if !ok {
		if text, ok := value.(string); ok {
			return parseCSVIDs(text)
		}
		items = []any{value}
	}
	ids := make([]int64, 0, len(items))
	seen := make(map[int64]bool, len(items))
	for _, item := range items {
		id, err := scopeID(item)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("not a positive integer list")
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}
