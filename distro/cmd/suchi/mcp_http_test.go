// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPHTTPBind(t *testing.T) {
	apiToken := strings.Repeat("t", 32)
	for _, tc := range []struct {
		addr, secret string
		allowed      bool
	}{
		{"127.0.0.1:7000", "", true}, {"localhost:7000", "", true}, {"[::1]:7000", "", true},
		{":7000", "", false}, {"[::]:7000", "", false}, {"0.0.0.0:7000", "", false},
		{"archive.local:7000", "", false}, {":7000", apiToken, false}, {":7000", apiToken + " ", false},
		{"0.0.0.0:7000", "a", false}, {":7000", strings.Repeat("s", 31), false},
		{":7000", strings.Repeat("s", 32), true},
	} {
		_, err := mcpHTTPServer(tc.addr, tc.secret, apiToken, nil)
		if (err == nil) != tc.allowed {
			t.Errorf("%s (allowed=%v): %v", tc.addr, tc.allowed, err)
		}
	}
}

func TestMCPHTTPAccess(t *testing.T) {
	for _, secret := range []string{"", strings.Repeat("s", 32)} {
		server := mcp.NewServer(&mcp.Implementation{Name: "suchi", Version: "test"}, nil)
		srv, err := mcpHTTPServer("127.0.0.1:0", secret, "api-token", server)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv.Handler)
		t.Cleanup(ts.Close)
		var auth string
		if secret != "" {
			auth = "Bearer " + secret
		}
		call := func(host, origin, authorization string, want int) {
			t.Helper()
			req, err := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if host != "" {
				req.Host = host
			}
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("host %q origin %q: got %d, want %d", host, origin, resp.StatusCode, want)
			}
		}
		call("", "", auth, 200)
		call("", ts.URL, auth, 200)
		call("", "https://other.example", auth, 403)
		call("", "null", auth, 403)
		call("other.example", "", auth, 403)
		if secret != "" {
			call("", "", "", 401)
			call("", "", "Bearer api-token", 401)
			call("", "", "Basic "+secret, 401)
		}
	}
}
