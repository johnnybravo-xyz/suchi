// SPDX-License-Identifier: AGPL-3.0-or-later

// Package netutil contains shared network-boundary checks.
package netutil

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// IsLocalHost reports whether host names loopback, private, or link-local
// infrastructure. host may include a port.
func IsLocalHost(host string) bool {
	host = hostname(host)
	// An IPv6 zone is not a DNS suffix, even if it ends in ".local".
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()
	}
	return host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local")
}

func hostname(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		return strings.Trim(parsed, "[]")
	}
	return strings.Trim(host, "[]")
}

var (
	ErrLLMHTTPSRequired     = errors.New("non-local endpoint requires HTTPS")
	ErrLLMEgressAckRequired = errors.New("non-local endpoint requires LLM_EGRESS_ACK=true")
)

// ValidateLLMEndpoint checks a model base URL without contacting the provider.
// A policy refusal returns only the hostname for the administrator's log.
func ValidateLLMEndpoint(raw string, ack bool) (host string, local bool, err error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", false, errors.New("endpoint_url must be an http(s):// URL without credentials")
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return "", false, errors.New("endpoint_url must be a base URL without a query string or fragment")
	}
	host = u.Hostname()
	if IsLocalHost(host) {
		return host, true, nil
	}
	if u.Scheme != "https" {
		return host, false, ErrLLMHTTPSRequired
	}
	if !ack {
		return host, false, ErrLLMEgressAckRequired
	}
	return host, false, nil
}
