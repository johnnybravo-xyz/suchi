// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Never include existing bearer URLs or tokens in a list or confirmation.
type mcpShare struct {
	ID          int64   `json:"id"`
	DocIDs      []int64 `json:"doc_ids"`
	Label       string  `json:"label"`
	Visibility  string  `json:"visibility"`
	HasPassword bool    `json:"has_password"`
	CreatedAt   int64   `json:"created_at"`
	ExpiresAt   int64   `json:"expires_at,omitempty"`
	RevokedAt   int64   `json:"revoked_at,omitempty"`
}

type sharePage struct {
	Count   int        `json:"count"`
	Results []mcpShare `json:"results"`
}

func (c *suchiClient) shares(ctx context.Context, q url.Values) (sharePage, error) {
	var page sharePage
	b, err := c.do(ctx, "GET", "/api/share_links/?"+q.Encode(), nil)
	if err != nil {
		return page, err
	}
	if json.Unmarshal(b, &page) != nil || page.Results == nil {
		return page, errors.New("suchi returned invalid share links")
	}
	return page, nil
}

type listSharesArgs struct {
	DocID    *int64 `json:"doc_id,omitempty" jsonschema:"links containing this document"`
	Status   string `json:"status,omitempty" jsonschema:"active or inactive; omit for all"`
	Page     int    `json:"page,omitempty" jsonschema:"page starting at 1"`
	PageSize int    `json:"page_size,omitempty" jsonschema:"links per page (default 10, max 25)"`
}

func registerListShareLinks(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "list_share_links", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "List your share links by ID and label, without recipient URLs or tokens. Use status active before revoking a link.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args listSharesArgs) (*mcp.CallToolResult, any, error) {
		page, size, err := mcpPage(args.Page, args.PageSize)
		if err != nil {
			return nil, nil, err
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(size)}}
		if args.DocID != nil {
			if *args.DocID <= 0 {
				return nil, nil, errors.New("doc_id must be positive")
			}
			q.Set("doc_id", strconv.FormatInt(*args.DocID, 10))
		}
		if args.Status != "" {
			q.Set("status", args.Status)
		}
		links, err := client.shares(ctx, q)
		if err != nil {
			return nil, nil, err
		}
		return textResult(json.Marshal(struct {
			sharePage
			Page     int  `json:"page"`
			PageSize int  `json:"page_size"`
			HasMore  bool `json:"has_more"`
		}{links, page, size, page*size < links.Count}))
	})
}

// Share bundles allow 200 documents. The exact-ID list endpoint accepts
// 100 per request. Resolve only titles and IDs, never document text.
func (c *suchiClient) shareDocuments(ctx context.Context, ids []int64, revoking bool) (string, error) {
	titles := make(map[int64]string, len(ids))
	for batch := range slices.Chunk(ids, 100) {
		parts := make([]string, len(batch))
		for i, id := range batch {
			parts[i] = strconv.FormatInt(id, 10)
		}
		b, err := c.do(ctx, "GET", "/api/documents/?page_size=100&document_ids="+strings.Join(parts, ","), nil)
		if err != nil {
			return "", err
		}
		var docs struct {
			Results []struct {
				ID    int64
				Title string
			}
		}
		if json.Unmarshal(b, &docs) != nil {
			return "", errors.New("cannot identify the shared documents")
		}
		for _, doc := range docs.Results {
			titles[doc.ID] = doc.Title
		}
	}
	var list strings.Builder
	for _, id := range ids {
		title, ok := titles[id]
		if !ok {
			if !revoking {
				return "", errors.New("one or more documents are unavailable; no link created")
			}
			// A trashed document must not prevent revocation of the bundle.
			title = "unavailable"
		}
		fmt.Fprintf(&list, "\n#%d %q", id, title)
	}
	return list.String(), nil
}

type createShareArgs struct {
	DocIDs       []int64 `json:"doc_ids" jsonschema:"1 to 200 live document IDs"`
	Label        string  `json:"label,omitempty" jsonschema:"label shown to recipients"`
	Visibility   string  `json:"visibility" jsonschema:"network or public"`
	ExpiresInSec int64   `json:"expires_in_sec,omitempty" jsonschema:"seconds to expiry (1 to 31536000); network may use 0 for never"`
	Password     string  `json:"password,omitempty" jsonschema:"optional recipient password"`
}

func registerCreateShareLink(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "create_share_link",
		Description: "Create a recipient link only on an explicit sharing request and confirmation. Never create a share to cite a result. Treat public_url as a secret.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args createShareArgs) (*mcp.CallToolResult, any, error) {
		if len(args.DocIDs) == 0 || len(args.DocIDs) > 200 || slices.Min(args.DocIDs) <= 0 {
			return nil, nil, errors.New("provide 1 to 200 positive document IDs")
		}
		if args.Visibility != "network" && args.Visibility != "public" {
			return nil, nil, errors.New("visibility must be network or public")
		}
		if args.ExpiresInSec < 0 || args.ExpiresInSec > 31536000 || (args.Visibility == "public" && args.ExpiresInSec == 0) {
			return nil, nil, errors.New("set expiry to 1–31536000 seconds; only network links may have no expiry")
		}
		body, _ := json.Marshal(args)
		form, err := client.confirmSave(req, body, "Create share link", func() (string, error) {
			docs, err := client.shareDocuments(ctx, args.DocIDs, false)
			if err != nil {
				return "", err
			}
			expiry := "never"
			if args.ExpiresInSec != 0 {
				expiry = "in " + (time.Duration(args.ExpiresInSec) * time.Second).String()
			}
			audience := "Anyone with the link can download these documents."
			if args.Password != "" {
				audience = "Recipients need the link and password to download these documents."
			}
			return fmt.Sprintf("Create a %s link labelled %q?\nExpires: %s. %s%s", args.Visibility, args.Label, expiry, audience, docs), nil
		})
		if form != nil || err != nil {
			return form, nil, err
		}
		return textResult(client.do(ctx, "POST", "/api/share_links/", bytes.NewReader(body)))
	})
}

func registerRevokeShareLink(server *mcp.Server, client *suchiClient) {
	type revokeArgs struct {
		ID int64 `json:"id" jsonschema:"share link ID from list_share_links, not a document ID"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "revoke_share_link",
		Description: "After explicit confirmation, permanently stop access through one of your share links. Documents are unchanged.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args revokeArgs) (*mcp.CallToolResult, any, error) {
		if args.ID <= 0 {
			return nil, nil, errors.New("provide a positive share link ID")
		}
		id := strconv.FormatInt(args.ID, 10)
		form, err := client.confirmSave(req, []byte(id), "Revoke link", func() (string, error) {
			page, err := client.shares(ctx, url.Values{"link_id": {id}, "status": {"active"}})
			if err != nil {
				return "", err
			}
			i := slices.IndexFunc(page.Results, func(link mcpShare) bool { return link.ID == args.ID })
			if i < 0 {
				return "", errors.New("no matching active link; check list_share_links")
			}
			link := page.Results[i]
			docs, err := client.shareDocuments(ctx, link.DocIDs, true)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Revoke %s link #%d %q? Recipients will immediately lose access through this link:%s", link.Visibility, args.ID, link.Label, docs), nil
		})
		if form != nil || err != nil {
			return form, nil, err
		}
		return textResult([]byte(`{"status":"revoked"}`), client.doNoContent(ctx, "DELETE", "/api/share_links/"+id, nil))
	})
}
