// Package filesystem — direct connection path.
//
// When no HTTP proxy is configured, the full execution path for a download is:
//
//  1. getBytesFromURL calls pinOriginDirect, which resolves the initial origin's
//     hostname and stores the IPs in pinnedAddrs. This prevents DNS rebinding for
//     same-origin redirects that force a new connection (e.g. after Connection: close).
//
//  2. The transport calls dialContext for every connection. dialContext looks up the
//     hostname in pinnedAddrs:
//     - Found: dials only from the validated IP set — no second DNS lookup, no
//       rebinding window.
//     - Not found: dials normally (should not occur after pinOriginDirect, but
//       handles edge cases like IP-literal URLs).
//
//  3. If the server redirects, checkRedirect runs:
//     - Same-origin redirects are allowed; pinnedAddrs already has the IPs.
//     - Cross-origin redirects are resolved and validated against the private-range
//       blocklist; validated IPs are stored in pinnedAddrs for dialContext to use.

package filesystem

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"time"
)

type tcpDialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// dialContext returns a DialContext function for the HTTP transport.
// It dials only from pinnedAddrs for known hostnames, preventing DNS rebinding.
func (fs *TempFileSystem) dialContext(dialer tcpDialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid address %s: %w", addr, err)
		}
		// IP literals need no resolution.
		if net.ParseIP(host) != nil {
			return dialer.DialContext(ctx, network, addr)
		}
		// Normalize to punycode so the pin lookup matches the key written by
		// checkRedirect — the transport may preserve the original hostname case.
		host = toASCIIHost(host)
		fs.mu.Lock()
		pinned, ok := fs.pinnedAddrs[host]
		fs.mu.Unlock()
		if !ok {
			return dialer.DialContext(ctx, network, addr)
		}
		// Pinned entry: dial only from the already-validated IP set.
		// The remaining context budget is split evenly across the remaining
		// addresses so that stalling connections cannot exhaust the full timeout.
		// A minimum floor ensures each attempt gets at least minDialAttemptTimeout
		// regardless of how many addresses were returned.
		deadline, ok := ctx.Deadline()
		var lastErr error
		for i, ipAddr := range pinned {
			var perAttempt time.Duration
			if ok {
				remaining := time.Until(deadline)
				left := len(pinned) - i
				perAttempt = max(remaining/time.Duration(left), minDialAttemptTimeout)
			} else {
				perAttempt = dialAttemptTimeout
			}
			dialCtx, cancel := context.WithTimeout(ctx, perAttempt)
			conn, dialErr := dialer.DialContext(dialCtx, network, net.JoinHostPort(ipAddr, port))
			cancel()
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
			if ctx.Err() != nil {
				break
			}
		}
		return nil, fmt.Errorf("all addresses for %s failed: %w", host, lastErr)
	}
}

// pinOriginDirect resolves the initial request URL's hostname and stores the
// validated IPs in pinnedAddrs so dialContext uses them for all connections to
// that host during this download chain — including same-origin redirects that
// force a new connection (e.g. after Connection: close).
func (fs *TempFileSystem) pinOriginDirect(ctx context.Context, reqURL *url.URL) error {
	host := reqURL.Hostname()
	if net.ParseIP(host) != nil {
		return nil // IP literal — no resolution needed
	}
	host = toASCIIHost(host)
	addrs, err := fs.resolver.LookupHost(ctx, host)
	if err != nil {
		return fmt.Errorf("failed to resolve origin host %s: %w", host, err)
	}
	fs.mu.Lock()
	fs.pinnedAddrs[host] = addrs
	fs.mu.Unlock()
	return nil
}

// pinOriginProxy is a no-op: when a proxy is in use, the proxy resolves the
// CONNECT target itself — no local DNS lookup is needed or possible (split-DNS
// environments may not resolve the hostname locally at all).
// checkRedirect's DNS validation covers redirect destinations in this path.
func pinOriginProxy(_ context.Context, _ *url.URL) error {
	return nil
}
