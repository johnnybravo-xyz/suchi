// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mcpHTTPServer(addr, secret, apiToken string, server *mcp.Server) (*http.Server, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	// Never rely on DNS to keep an unauthenticated listener on loopback.
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
		addr = net.JoinHostPort(host, port)
	}
	ip, _ := netip.ParseAddr(host)
	if secret == "" && !ip.IsLoopback() {
		return nil, errors.New("set SUCHI_MCP_LISTEN_TOKEN for non-loopback HTTP or bind to 127.0.0.1")
	}
	if secret != "" && (len(secret) < 32 || secret == apiToken || strings.ContainsAny(secret, " \t\n\r")) {
		return nil, errors.New("SUCHI_MCP_LISTEN_TOKEN must be a separate random secret of at least 32 bytes without whitespace")
	}

	// Keep the SDK's loopback Host check. Validate Origin on every method,
	// including SSE reads, which also carry the token owner's data.
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origins := r.Header.Values("Origin"); len(origins) != 0 && (len(origins) != 1 ||
			(!strings.EqualFold(origins[0], "http://"+r.Host) && !strings.EqualFold(origins[0], "https://"+r.Host))) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if secret != "" {
			scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
			if !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(token), []byte(secret)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="suchi-mcp"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		transport.ServeHTTP(w, r)
	})
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}, nil
}
