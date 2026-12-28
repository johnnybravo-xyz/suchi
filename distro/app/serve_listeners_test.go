// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/config"
)

func TestListenerPinUsesServedLeafOnlyWhenRequested(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	key, err := x509.MarshalPKCS8PrivateKey(server.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := &config.Config{TLSCertFile: filepath.Join(dir, "cert.pem"), TLSKeyFile: filepath.Join(dir, "key.pem")}
	leaf := server.Certificate().Raw
	for path, block := range map[string]*pem.Block{
		cfg.TLSCertFile: {Type: "CERTIFICATE", Bytes: leaf},
		cfg.TLSKeyFile:  {Type: "PRIVATE KEY", Bytes: key},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, pin, err := listenerTLS(cfg); err != nil || pin != "" {
		t.Fatalf("unexpected default pin %q, error %v", pin, err)
	}
	cfg.MobilePairingCertSHA256 = "auto"
	if _, pin, err := listenerTLS(cfg); err != nil || pin != fmt.Sprintf("%x", sha256.Sum256(leaf)) {
		t.Fatalf("wrong leaf pin %q, error %v", pin, err)
	}
}

func TestBindHTTPEndpointsRejectsAliasedAddressesAtomically(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		ListenAddr:      addr,
		PublicURL:       "http://" + addr,
		ShareListenAddr: addr,
		SharePublicURL:  "https://share.example.test",
	}
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if _, err := bindHTTPEndpoints(t.Context(), cfg, nil, handler, handler); err == nil || !strings.Contains(err.Error(), "bind share listener") {
		t.Fatalf("bind error=%v", err)
	}

	// The failed second bind must release the already-bound main socket.
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("main listener leaked after atomic bind failure: %v", err)
	}
	_ = listener.Close()
}

func TestRunHTTPEndpointsStopsSiblingOnListenerFailure(t *testing.T) {
	cfg := &config.Config{
		ListenAddr:      "127.0.0.1:0",
		PublicURL:       "http://archive.example.test",
		ShareListenAddr: "127.0.0.1:0",
		SharePublicURL:  "https://share.example.test",
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	ctx, cancel := context.WithCancel(t.Context())
	endpoints, err := bindHTTPEndpoints(ctx, cfg, nil, handler, handler)
	if err != nil {
		t.Fatal(err)
	}
	if len(endpoints) != 2 {
		t.Fatalf("endpoints=%d", len(endpoints))
	}
	mainAddr := endpoints[0].listener.Addr().String()
	result := make(chan error, 1)
	go func() { result <- runHTTPEndpoints(ctx, cancel, endpoints, testLogger()) }()
	if err := endpoints[1].listener.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "share listener") {
			t.Fatalf("serve error=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listener failure did not stop sibling")
	}

	conn, err := net.DialTimeout("tcp", mainAddr, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Fatal("main listener still accepts after share listener failure")
	}
}
