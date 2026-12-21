// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johnnybravo-xyz/suchi/core/intelligence"
)

type documentDatesArgs struct {
	From       string `json:"from,omitempty" jsonschema:"inclusive start date YYYY-MM-DD"`
	To         string `json:"to,omitempty" jsonschema:"inclusive end date YYYY-MM-DD"`
	Role       string `json:"role,omitempty" jsonschema:"one or more comma-separated roles: issued, due, start, end, expiry, renewal, service, other"`
	Query      string `json:"query,omitempty" jsonschema:"search_documents query to filter source documents"`
	ViewID     *int64 `json:"view_id,omitempty" jsonschema:"saved View ID instead of query or document_id"`
	DocumentID *int64 `json:"document_id,omitempty" jsonschema:"limit to this document ID"`
	Page       int    `json:"page,omitempty" jsonschema:"page number starting at 1"`
	PageSize   int    `json:"page_size,omitempty" jsonschema:"dates per page before stale entries are removed (default 10, max 25)"`
}

func (a documentDatesArgs) filters() (url.Values, error) {
	q := url.Values{"type": {intelligence.TypeDate}, "status": {"accepted"}}
	if intelligence.ValidateSortValue(intelligence.TypeDate, a.From) != nil || intelligence.ValidateSortValue(intelligence.TypeDate, a.To) != nil {
		return nil, errors.New("from and to must be valid YYYY-MM-DD dates")
	}
	if a.From != "" {
		q.Set("sort_from", a.From)
	}
	if a.To != "" {
		if a.From > a.To {
			return nil, errors.New("from must not be after to")
		}
		q.Set("sort_to", a.To)
		if a.From == a.To {
			q.Set("precision", "day")
		}
	}
	if a.Role != "" {
		for role := range strings.SplitSeq(a.Role, ",") {
			if !intelligence.ValidRole(intelligence.TypeDate, strings.TrimSpace(role)) {
				return nil, errors.New("invalid date role")
			}
		}
		q.Set("role", a.Role)
	}
	if query := strings.TrimSpace(a.Query); query != "" {
		q.Set("q", query)
	}
	if a.DocumentID != nil {
		if *a.DocumentID <= 0 {
			return nil, errors.New("document_id must be positive")
		}
		q.Set("document_ids", strconv.FormatInt(*a.DocumentID, 10))
	}
	if a.ViewID != nil {
		if *a.ViewID <= 0 || q.Has("q") || a.DocumentID != nil {
			return nil, errors.New("provide a positive view_id without query or document_id")
		}
		q.Set("view_id", strconv.FormatInt(*a.ViewID, 10))
	}
	return q, nil
}

type documentDate struct {
	DocumentID    int64  `json:"document_id"`
	DocumentTitle string `json:"document_title"`
	Role          string `json:"role"`
	intelligence.DateValue
	URL string `json:"url"`
}

func registerDocumentDates(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_document_dates",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "List accepted Calendar dates with current sources, not document creation dates. " +
			"Equal from and to select an exact day. Wider ranges match partial dates by the first day of the month or year; never report these as exact days. " +
			"Report skipped_stale dates on each page: recurring Views still count them. Follow next_page even on an empty page.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args documentDatesArgs) (*mcp.CallToolResult, any, error) {
		q, err := args.filters()
		if err != nil {
			return nil, nil, err
		}
		page, size, err := mcpPage(args.Page, args.PageSize)
		if err != nil {
			return nil, nil, err
		}
		q.Set("page", strconv.Itoa(page))
		q.Set("page_size", strconv.Itoa(size))
		b, err := client.do(ctx, "GET", "/api/intelligence/?"+q.Encode(), nil)
		if err != nil {
			return nil, nil, err
		}
		var dates struct {
			Next    string `json:"next"`
			Results []struct {
				Type          string                 `json:"type"`
				Status        string                 `json:"status"`
				SourceCurrent bool                   `json:"source_current"`
				DocumentID    int64                  `json:"document_id"`
				DocumentTitle string                 `json:"document_title"`
				Role          string                 `json:"role"`
				Value         intelligence.DateValue `json:"value"`
			} `json:"results"`
		}
		if json.Unmarshal(b, &dates) != nil || dates.Results == nil {
			return nil, nil, errors.New("suchi returned invalid document dates")
		}
		// Source currency is computed after pagination. The REST count includes
		// stale dates, and the next URL can contain the original search query.
		out := struct {
			Page         int            `json:"page"`
			PageSize     int            `json:"page_size"`
			NextPage     int            `json:"next_page,omitempty"`
			SkippedStale int            `json:"skipped_stale,omitempty"`
			Results      []documentDate `json:"results"`
		}{Page: page, PageSize: size, Results: make([]documentDate, 0, len(dates.Results))}
		if dates.Next != "" {
			out.NextPage = page + 1
		}
		for _, row := range dates.Results {
			if row.Type != intelligence.TypeDate || row.Status != "accepted" {
				continue
			}
			if !row.SourceCurrent {
				out.SkippedStale++
				continue
			}
			value := row.Value
			if value.Date == "" || intelligence.ValidateSortValue(row.Type, value.Date) != nil {
				return nil, nil, errors.New("suchi returned an invalid date")
			}
			switch value.Precision {
			case "year":
				value.Date = value.Date[:4]
			case "month":
				value.Date = value.Date[:7]
			case "day", "": // Calendar treats legacy dates without precision as exact days.
				value.Precision = "day"
			default:
				return nil, nil, errors.New("suchi returned an invalid date precision")
			}
			out.Results = append(out.Results, documentDate{
				DocumentID: row.DocumentID, DocumentTitle: row.DocumentTitle, Role: row.Role,
				DateValue: value, URL: client.documentURL(row.DocumentID),
			})
		}
		return textResult(json.Marshal(out))
	})
}
