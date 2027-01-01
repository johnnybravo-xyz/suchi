// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Keep the REST metadata intact while adding links. In particular, a round
// trip through float64 would silently change large IDs and custom fields.
func readMCPObject(b []byte, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&obj) != nil || obj == nil {
		return nil, errors.New("suchi returned an invalid object")
	}
	return obj, nil
}

func mcpInteger(v any) int64 {
	n, _ := v.(json.Number)
	id, err := n.Int64()
	if err != nil {
		return 0
	}
	return id
}

func (c *suchiClient) linkDocumentResults(page map[string]any, snippets bool) error {
	rows, ok := page["results"].([]any)
	if !ok {
		return errors.New("suchi returned invalid document results")
	}
	for _, item := range rows {
		row, _ := item.(map[string]any)
		id := mcpInteger(row["id"])
		if id <= 0 {
			return errors.New("suchi returned an invalid document ID")
		}
		row["url"] = c.documentURL(id)
		if !snippets {
			delete(row, "snippet")
		}
	}
	return nil
}

func mcpPage(page, size int) (int, int, error) {
	if page == 0 {
		page = 1
	}
	if size == 0 {
		size = 10
	}
	if page < 1 || size < 1 || size > 25 || page > math.MaxInt/size {
		return 0, 0, errors.New("provide a positive page and page_size from 1 to 25 within the supported result range")
	}
	return page, size, nil
}

type searchArgs struct {
	Query           string `json:"query" jsonschema:"free text and filters such as is:inbox, field:Person=Ritesh, has-field:Person, tag:\"type:passport\", jd:11, and sensitivity:restricted"`
	Page            int    `json:"page,omitempty" jsonschema:"page starting at 1 (default 1)"`
	PageSize        int    `json:"page_size,omitempty" jsonschema:"results per page (default 10, max 25)"`
	IncludeSnippets bool   `json:"include_snippets,omitempty" jsonschema:"include excerpts of document text when needed (default false)"`
}

func registerSearch(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_documents",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "Search visible documents. For the document Inbox use query is:inbox. Use complete_query for exact filter names; never guess. " +
			"For documents that arrived in a period, use added:>=YYYY-MM-DD added:<YYYY-MM-DD (UTC), not Calendar dates. " +
			"Returns ranked hits with signed-in URLs, count and total_pages. Keep query and page_size unchanged between pages. Confidential and restricted hits have no excerpts.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args searchArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.Query) == "" {
			return nil, nil, errors.New("provide a nonempty query")
		}
		page, size, err := mcpPage(args.Page, args.PageSize)
		if err != nil {
			return nil, nil, err
		}
		q := url.Values{"q": {args.Query}, "page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(size)}}
		if !args.IncludeSnippets {
			q.Set("include_snippets", "0")
		}
		out, err := readMCPObject(client.do(ctx, "GET", "/api/search/?"+q.Encode(), nil))
		if err != nil {
			return nil, nil, err
		}
		if err := client.linkDocumentResults(out, args.IncludeSnippets); err != nil {
			return nil, nil, err
		}
		// REST links repeat the query; clients page by number.
		delete(out, "next")
		delete(out, "previous")
		out["page"], out["page_size"] = page, size
		count := mcpInteger(out["count"])
		pages := count / int64(size)
		if count%int64(size) != 0 {
			pages++
		}
		out["total_pages"] = pages
		return textResult(json.Marshal(out))
	})
}

type getDocArgs struct {
	ID      int64  `json:"id" jsonschema:"document ID from a result or the user"`
	Content string `json:"content,omitempty" jsonschema:"metadata (default), preview (up to 4096 characters), or full"`
}

func registerGetDocument(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_document",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "Get one document's metadata and signed-in URL. Request preview or full only when the user intends to share extracted text with the agent.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args getDocArgs) (*mcp.CallToolResult, any, error) {
		if args.ID <= 0 {
			return nil, nil, errors.New("id must be > 0")
		}
		path := "/api/documents/" + strconv.FormatInt(args.ID, 10)
		switch args.Content {
		case "", "metadata":
			path += "?include_content=0"
		case "preview":
			path += "?include_content=preview"
		case "full":
		default:
			return nil, nil, errors.New("content must be metadata, preview or full")
		}
		doc, err := readMCPObject(client.do(ctx, "GET", path, nil))
		if err != nil {
			return nil, nil, err
		}
		// Older servers may ignore include_content. Enforce the chosen
		// disclosure boundary here too, without splitting UTF-8 characters.
		switch args.Content {
		case "", "metadata":
			delete(doc, "content")
		case "preview":
			const previewRunes = 4096
			text, _ := doc["content"].(string)
			if len(text) > previewRunes {
				n := 0
				for i := range text {
					if n == previewRunes {
						doc["content"], doc["content_truncated"] = text[:i], true
						break
					}
					n++
				}
			}
		}
		delete(doc, "original_blob")
		delete(doc, "archive_blob")
		delete(doc, "thumb_sha")
		doc["url"] = client.documentURL(args.ID)
		return textResult(json.Marshal(doc))
	})
}

type listApprovalsArgs struct {
	Limit *int `json:"limit,omitempty" jsonschema:"maximum pending decisions (default 50, max 200)"`
}

func registerListApprovals(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_approvals",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "List open and claimed decisions assigned to you, with choices and a link to Approvals. " +
			"A document-change review_conflict means this connection cannot apply it, including when read-only. For Inbox documents use search_documents with is:inbox.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args listApprovalsArgs) (*mcp.CallToolResult, any, error) {
		return client.listTasks(ctx, url.Values{"include": {"approvals"}}, args.Limit)
	})
}

type listJobsArgs struct {
	State string `json:"state,omitempty" jsonschema:"pending, running, dead (failed), or done; omit for all except done"`
	Limit *int   `json:"limit,omitempty" jsonschema:"maximum jobs (default 50, max 200)"`
	DocID *int64 `json:"doc_id,omitempty" jsonschema:"only jobs for this document ID"`
	Kind  string `json:"kind,omitempty" jsonschema:"job kind prefix"`
}

func registerListJobs(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_jobs",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "List background processing jobs and counts by state. Use state dead for failed jobs. For human decisions use list_approvals.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args listJobsArgs) (*mcp.CallToolResult, any, error) {
		q := url.Values{"include": {"jobs"}}
		if args.State != "" {
			q.Set("state", args.State)
		}
		if args.DocID != nil {
			if *args.DocID < 1 {
				return nil, nil, errors.New("doc_id must be positive")
			}
			q.Set("doc_id", strconv.FormatInt(*args.DocID, 10))
		}
		if args.Kind != "" {
			q.Set("kind", args.Kind)
		}
		return client.listTasks(ctx, q, args.Limit)
	})
}

func (c *suchiClient) listTasks(ctx context.Context, q url.Values, limit *int) (*mcp.CallToolResult, any, error) {
	if limit != nil {
		if *limit < 1 || *limit > 200 {
			return nil, nil, errors.New("limit must be from 1 to 200")
		}
		q.Set("limit", strconv.Itoa(*limit))
	}
	out, err := readMCPObject(c.do(ctx, "GET", "/api/tasks/?"+q.Encode(), nil))
	if err != nil {
		return nil, nil, err
	}
	counts, _ := out["counts"].(map[string]any)
	key := "results"
	if q.Get("include") == "approvals" {
		key = "approval_tasks"
		delete(out, "results")
		out["counts"] = map[string]any{"approvals_open": mcpInteger(counts["approvals_open"])}
		out["url"] = c.appURL("tasks", nil)
		if out[key] == nil { // REST omits an empty approval list.
			out[key] = []any{}
		}
	} else {
		delete(out, "approval_tasks")
		delete(counts, "approvals_open")
	}
	rows, ok := out[key].([]any)
	if !ok {
		return nil, nil, errors.New("suchi returned invalid task results")
	}
	for _, item := range rows {
		row, ok := item.(map[string]any)
		if !ok {
			return nil, nil, errors.New("suchi returned an invalid task")
		}
		if id := mcpInteger(row["doc_id"]); id > 0 {
			row["document_url"] = c.documentURL(id)
		}
	}
	return textResult(json.Marshal(out))
}
