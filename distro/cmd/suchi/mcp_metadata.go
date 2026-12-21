// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johnnybravo-xyz/suchi/core/api"
	"github.com/johnnybravo-xyz/suchi/core/searchquery"
)

// Only read the metadata needed for document and custom-field confirmations.
type editDocument struct {
	ID             int64
	Title          string
	TrashedAt      *int64 `json:"trashed_at"`
	CategoryCode   int64  `json:"jd_category_code"`
	CategoryName   string `json:"jd_category_name"`
	Correspondents []api.DocCorrespondent
	Fields         []struct {
		ID      int64 `json:"field_id"`
		Name    string
		Display string `json:"display_value"`
	} `json:"custom_fields"`
}

func (c *suchiClient) documentForEdit(ctx context.Context, id int64) (editDocument, error) {
	var doc editDocument
	b, err := c.do(ctx, "GET", fmt.Sprintf("/api/documents/%d?include_content=0", id), nil)
	if err != nil {
		return doc, err
	}
	if json.Unmarshal(b, &doc) != nil || doc.ID != id || doc.TrashedAt != nil {
		return doc, errors.New("cannot identify a live document; nothing changed")
	}
	return doc, nil
}

type editMetadataArgs struct {
	DocumentID int64  `json:"document_id" jsonschema:"one document ID"`
	Action     string `json:"action" jsonschema:"rename, refile, set_primary_sender, add_tag or remove_tag"`
	Value      string `json:"value" jsonschema:"new title for rename; otherwise the exact value from complete_query (jd: for categories, sender: for senders, tag: for tags)"`
}

func registerEditDocumentMetadata(server *mcp.Server, client *suchiClient) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "edit_document_metadata",
		Description: "Make one explicitly requested, confirmed change to one document. Renaming pins the title. Use existing categories, senders and tags only. Setting the primary sender keeps other senders. Never batch changes or act on a suggestion alone.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args editMetadataArgs) (*mcp.CallToolResult, any, error) {
		args.Value = strings.TrimSpace(args.Value)
		if args.DocumentID <= 0 || args.Value == "" {
			return nil, nil, errors.New("provide a positive document_id and a nonempty value")
		}
		var filter, method, parameter, prompt string
		switch args.Action {
		case "rename":
			prompt = "Rename and pin the title to %q?"
		case "refile":
			filter, method, parameter, prompt = "jd", "set_jd_category", "jd_category_id", "File in %q?"
		case "set_primary_sender":
			filter, method, parameter, prompt = "sender", "set_correspondent", "correspondent_id", "Make %q the primary sender and keep the other senders?"
		case "add_tag":
			filter, method, parameter, prompt = "tag", "add_tag", "tag_id", "Add tag %q?"
		case "remove_tag":
			filter, method, parameter, prompt = "tag", "remove_tag", "tag_id", "Remove tag %q?"
		default:
			return nil, nil, errors.New("action must be rename, refile, set_primary_sender, add_tag or remove_tag")
		}

		// Resolve on both passes: a name reassigned to another ID while the
		// form is open must not redirect the confirmed edit.
		var targetID int64
		if filter != "" {
			if err := requireMCPForm(req); err != nil {
				return nil, nil, err
			}
			var err error
			targetID, err = client.metadataID(ctx, filter, args.Value)
			if err != nil {
				return nil, nil, err
			}
		}
		target, _ := json.Marshal([]any{args, targetID})
		form, err := client.confirmSave(req, target, "Apply change", func() (string, error) {
			doc, err := client.documentForEdit(ctx, args.DocumentID)
			if err != nil {
				return "", err
			}
			message := fmt.Sprintf("Document #%d %q", doc.ID, doc.Title)
			if filter == "jd" && doc.CategoryName != "" {
				message += fmt.Sprintf("\nCurrent category: %d %q", doc.CategoryCode, doc.CategoryName)
			}
			if filter == "sender" {
				for _, party := range doc.Correspondents {
					if party.Role == "sender" {
						message += fmt.Sprintf("\nCurrent primary sender: %q", party.Name)
						break
					}
				}
			}
			return message + "\n" + fmt.Sprintf(prompt, args.Value), nil
		})
		if form != nil || err != nil {
			return form, nil, err
		}
		if args.Action == "rename" {
			body, _ := json.Marshal(map[string]string{"title": args.Value})
			b, err := client.do(ctx, "PATCH", fmt.Sprintf("/api/documents/%d", args.DocumentID), bytes.NewReader(body))
			if err != nil {
				return nil, nil, err
			}
			var result struct{ ID int64 }
			if json.Unmarshal(b, &result) != nil || result.ID != args.DocumentID {
				return nil, nil, errors.New("could not verify the rename; check the document before retrying")
			}
		} else {
			body, _ := json.Marshal(api.BulkEditRequest{
				Documents: []int64{args.DocumentID}, Method: method, Parameters: map[string]any{parameter: targetID},
			})
			b, err := client.do(ctx, "POST", "/api/documents/bulk_edit", bytes.NewReader(body))
			if err != nil {
				return nil, nil, err
			}
			// A permission refusal is an item result, even on HTTP 200.
			var result api.BulkEditResponse
			if json.Unmarshal(b, &result) != nil || len(result.Results) != 1 || result.Results[0].ID != args.DocumentID || !result.Results[0].OK || result.Applied != 1 {
				return nil, nil, errors.New("edit not confirmed by Suchi; check the document and your edit permission")
			}
		}
		return textResult(json.Marshal(map[string]any{"document_id": args.DocumentID, "status": "updated", "url": client.documentURL(args.DocumentID)}))
	})
}

func (c *suchiClient) metadataID(ctx context.Context, filter, value string) (int64, error) {
	b, err := c.completeQuery(ctx, searchquery.FormatFilter(filter, value))
	if err != nil {
		return 0, err
	}
	var matches struct{ Results []api.AutocompleteSuggestion }
	if json.Unmarshal(b, &matches) != nil {
		return 0, errors.New("invalid suggestions from Suchi")
	}
	for _, item := range matches.Results {
		if item.Kind == filter && item.Value == value && item.ID > 0 {
			return item.ID, nil
		}
	}
	return 0, fmt.Errorf("no exact match; use the value from complete_query with the %s: prefix", filter)
}
