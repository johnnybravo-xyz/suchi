// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func localMCPSession(ctx context.Context, server *mcp.Server, opts *mcp.ClientOptions) (*mcp.ClientSession, error) {
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		return nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "suchi-check", Version: "1"}, opts)
	session, err := client.Connect(ctx, b, nil)
	if err != nil {
		_ = ss.Close()
	}
	return session, err // Closing the client also closes its in-memory peer.
}

// Discover the actual tools without hitting any API beyond /api/whoami.
func (c *suchiClient) checkMCP(ctx context.Context, server *mcp.Server, out io.Writer) error {
	session, err := localMCPSession(ctx, server, nil)
	if err != nil {
		return err
	}
	defer session.Close()

	var names []string
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return err
		}
		names = append(names, tool.Name)
	}
	fmt.Fprintf(out, "Connected to Suchi %s\nFiling system: %q\n", c.version, strings.TrimSpace(c.systemCode+" "+c.systemName))
	fmt.Fprintln(out, "Scopes:", strings.Join(c.scopes, ", "))
	if len(names) == 0 {
		return errors.New("no MCP tools available; check access in Settings → API tokens")
	}
	fmt.Fprintln(out, "Available tools:", strings.Join(names, ", "))
	if !c.canRead {
		fmt.Fprintln(out, "Reading documents and testing rules require documents:read.")
	} else if !c.canWrite {
		fmt.Fprintln(out, "Read-only document access. Cannot share, edit documents, resolve approvals or save Views.")
	}
	if c.canWrite || c.canDraft {
		fmt.Fprintln(out, "Changes require a client that can show confirmation forms.")
	}
	return nil
}
