// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/intelligence"
)

type viewCoverage struct {
	StartMonth int     `json:"start_month"`
	Months     [12]int `json:"months"`
	Unknown    int     `json:"unknown"`
}

type coverageDocument struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

func validCoverageBasis(basis string) bool {
	return basis == "document" || basis == "any" || intelligence.ValidRole(intelligence.TypeDate, basis)
}

func (s *Server) documentCoverage(w http.ResponseWriter, r *http.Request) {
	if !auth.RequireScope(w, r, auth.ScopeDocumentsRead) {
		return
	}
	p := auth.FromContext(r.Context())
	if _, ok := s.requireSystem(w, r, p); !ok {
		return
	}
	q := r.URL.Query()
	start := 1
	if q.Has("start_month") {
		n, err := strconv.Atoi(q.Get("start_month"))
		if err != nil || n < 1 || n > 12 {
			s.writeError(w, http.StatusBadRequest, "bad_start_month", "start_month must be 1 to 12")
			return
		}
		start = n
	}
	year, err := strconv.Atoi(q.Get("year"))
	if err != nil || year < 1000 || year > 9999 {
		s.writeError(w, http.StatusBadRequest, "bad_year", "year must be between 1000 and 9999")
		return
	}
	basis := q.Get("basis")
	if !validCoverageBasis(basis) {
		s.writeError(w, http.StatusBadRequest, "bad_basis", "basis must be document, any or a date role")
		return
	}
	month := q.Get("month")
	bucket := 0
	if month != "" && month != "unknown" {
		bucket, err = strconv.Atoi(month)
		if err != nil || bucket < 1 || bucket > 12 {
			s.writeError(w, http.StatusBadRequest, "bad_month", "month must be 1 to 12 or unknown")
			return
		}
	}
	scope := documentScope{Query: strings.TrimSpace(q.Get("q"))}
	if r.PathValue("id") != "" {
		id, err := parseIDPath(r)
		if err != nil || id <= 0 {
			s.writeError(w, http.StatusBadRequest, "bad_view_id", "view id must be a positive integer")
			return
		}
		if q.Has("q") {
			s.writeError(w, http.StatusBadRequest, "bad_query", "a saved view already defines the query")
			return
		}
		scope, err = s.loadSavedViewScope(r.Context(), p, id)
		if errors.Is(err, errNotFound) {
			s.writeError(w, http.StatusNotFound, "view_not_found", "saved view not found")
			return
		}
		if err != nil {
			s.serverErr(w, "coverage.load_view", err)
			return
		}
	} else if scope.Query == "" {
		s.writeError(w, http.StatusBadRequest, "bad_query", "q is required for a one-time coverage check")
		return
	}
	where, args, ok := s.documentListWhere(w, r, scope, false)
	if !ok {
		return
	}

	// Only use a source timestamp when it is distinguishable from ingestion.
	period := `CASE WHEN d.created_at != d.added_at AND d.created_at != 0
		THEN strftime('%Y%m', d.created_at, 'unixepoch') END`
	join := ""
	if basis != "document" {
		// Join across all years: a date outside the requested year is known,
		// not undated. Year-only facts use January 1 as a storage placeholder.
		period = `strftime('%Y%m', di.sort_value)`
		join = ` LEFT JOIN document_intelligence di ON di.document_id = d.id
			AND di.status = 'accepted' AND di.intelligence_type = 'date'
			AND COALESCE(json_extract(di.value_json, '$.precision'), 'day') IN ('month','day')`
		if basis != "any" {
			join += " AND di.role = ?"
			args = append([]any{basis}, args...)
		}
		if isDemoCorpusKind(p.Kind) {
			join += " AND di.extractor = 'demo-corpus'"
		}
	}
	from := ` FROM documents d` + join + ` WHERE ` + where
	period = `COALESCE(CAST(` + period + ` AS INTEGER), 0)`
	if month != "" {
		pp := ParsePageParams(r, 20, 100)
		if bucket != 0 {
			if bucket < start {
				year++
			}
			bucket += year * 100
		}
		// Page the matching documents directly. Several dates can place the
		// same document in a bucket, so deduplicate before applying the limit.
		rows, err := s.DB.Read.QueryContext(r.Context(), `SELECT DISTINCT d.id, d.title`+from+`
			AND `+period+` = ?
			ORDER BY d.id DESC LIMIT ? OFFSET ?`, append(args, bucket, pp.PageSize+1, pp.Offset())...)
		if err != nil {
			s.serverErr(w, "coverage.documents", err)
			return
		}
		defer rows.Close()
		results := []coverageDocument{}
		for rows.Next() {
			var doc coverageDocument
			if err := rows.Scan(&doc.ID, &doc.Title); err != nil {
				s.serverErr(w, "coverage.document", err)
				return
			}
			results = append(results, doc)
		}
		if err := rows.Err(); err != nil {
			s.serverErr(w, "coverage.documents", err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{
			"start_month": start,
			"results":     results[:min(len(results), pp.PageSize)],
			"has_more":    len(results) > pp.PageSize,
		})
		return
	}
	rows, err := s.DB.Read.QueryContext(r.Context(), `
		WITH coverage AS (SELECT d.id, `+period+` AS period`+from+`)
		SELECT period % 100, COUNT(DISTINCT id) FROM coverage
		WHERE period = 0 OR (period >= ? AND period < ?) GROUP BY period`, append(args, year*100+start, (year+1)*100+start)...)
	if err != nil {
		s.serverErr(w, "coverage.count", err)
		return
	}
	defer rows.Close()
	result := viewCoverage{StartMonth: start}
	for rows.Next() {
		var index, count int
		if err := rows.Scan(&index, &count); err != nil {
			s.serverErr(w, "coverage.scan", err)
			return
		}
		if index == 0 {
			result.Unknown = count
		} else {
			result.Months[(index-start+12)%12] = count
		}
	}
	if err := rows.Err(); err != nil {
		s.serverErr(w, "coverage.count", err)
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}
