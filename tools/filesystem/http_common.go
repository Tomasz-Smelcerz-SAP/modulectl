package filesystem

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/idna"
)

type hostResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// customBlockedRanges lists ranges not covered by net.IP's stdlib classification
// methods (IsPrivate, IsLoopback, IsLinkLocalUnicast, IsUnspecified, IsMulticast).
func customBlockedRanges() []*net.IPNet {
	cidrs := []string{
		"100.64.0.0/10", // RFC6598 CGNAT / overlay networks (e.g. Tailscale)
	}
	ranges := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, ipNet, _ := net.ParseCIDR(cidr)
		ranges = append(ranges, ipNet)
	}
	return ranges
}

func isPrivateIP(host string) bool {
	// Strip zone identifier from scoped IPv6 literals (e.g. "fe80::1%eth0") so
	// net.ParseIP can classify them; zone IDs are not part of the routable address.
	if i := strings.IndexByte(host, '%'); i != -1 {
		host = host[:i]
	}
	parsed := net.ParseIP(host)
	if parsed == nil {
		return false
	}
	if parsed.IsLoopback() || parsed.IsPrivate() ||
		parsed.IsLinkLocalUnicast() || parsed.IsUnspecified() || parsed.IsMulticast() {
		return true
	}
	return slices.ContainsFunc(customBlockedRanges(), func(r *net.IPNet) bool {
		return r.Contains(parsed)
	})
}

// resolveAndValidate resolves host and checks every returned IP against the
// private-range blocklist. Returns the validated address slice on success.
func resolveAndValidate(ctx context.Context, resolver hostResolver, host string) ([]string, error) {
	addrs, err := resolver.LookupHost(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve host %s: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no addresses resolved for %s", host) //nolint:err113 // one-off diagnostic error
	}
	if slices.ContainsFunc(addrs, isPrivateIP) {
		return nil, errSSRFRedirect
	}
	return addrs, nil
}

// sameOrigin reports whether two HTTPS URL.Host values refer to the same
// effective origin. URL.Host may or may not include the port, so we normalise
// both sides: lowercase the hostname and default the port to 443.
func sameOrigin(a, b string) bool {
	return normalizeHTTPSHost(a) == normalizeHTTPSHost(b)
}

func normalizeHTTPSHost(host string) string {
	hostname, port, err := net.SplitHostPort(host)
	if err != nil {
		// No port present — host is a bare hostname or bracketed IPv6 literal.
		// SplitHostPort strips brackets; replicate that by using it as the hostname.
		hostname = strings.Trim(host, "[]")
		port = "443"
	} else if port == "" {
		port = "443"
	}
	// Use IDNA punycode normalization so that Unicode variants of the same
	// hostname (e.g. İ.example.test vs i.example.test) are never confused.
	// Fall back to the raw hostname if IDNA conversion fails (e.g. IP literals).
	if ascii, idnaErr := idna.Lookup.ToASCII(hostname); idnaErr == nil {
		hostname = ascii
	} else {
		hostname = strings.ToLower(hostname)
	}
	return net.JoinHostPort(hostname, port)
}

// checkRedirect enforces the redirect policy for both direct and proxied connections:
//   - redirects exceeding maxRedirects are blocked
//   - non-HTTPS redirects are blocked
//   - same-origin redirects are allowed without further validation
//   - cross-origin redirect destinations are resolved and checked against the
//     private-range blocklist; validated IPs are stored in pinnedAddrs
//
// In direct connections, pinnedAddrs are used by dialContext to prevent DNS
// rebinding. In proxied connections, the proxy dials the destination itself so
// dialContext never sees redirect hostnames — this DNS check is the only
// validation covering that path (a rebinding race remains on the proxy side,
// but that is the proxy's responsibility to prevent).
func (fs *TempFileSystem) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errTooManyRedirects
	}
	if req.URL.Scheme != "https" {
		return errSSRFRedirect
	}
	// Same-host redirects stay on the origin the user explicitly configured, so
	// no further validation is needed — the host was already trusted.
	if sameOrigin(req.URL.Host, via[0].URL.Host) {
		return nil
	}
	host := req.URL.Hostname()
	if isPrivateIP(host) {
		return errSSRFRedirect
	}
	// Normalise to punycode so the DNS lookup and pin key match what the
	// transport uses when dialing — raw Unicode hostnames may not resolve.
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	// Cross-host redirect: resolve and reject if any IP is private. Store the
	// validated set so dialContext can pin the connection without a second lookup.
	addrs, err := resolveAndValidate(req.Context(), fs.resolver, host)
	if err != nil {
		return err
	}
	fs.mu.Lock()
	fs.pinnedAddrs[host] = addrs
	fs.mu.Unlock()
	return nil
}

// toASCIIHost normalises a URL hostname to its punycode form for use as a DNS
// lookup key and pinnedAddrs map key, matching what the transport uses when dialing.
func toASCIIHost(host string) string {
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		return ascii
	}
	return host
}

// proxyForRequest returns the proxy URL for the given request URL, or nil if
// the request should be made directly.
func proxyForRequest(reqURL *url.URL) *url.URL {
	req, err := http.NewRequest(http.MethodGet, reqURL.String(), nil) //nolint:noctx // proxy check only, no I/O
	if err != nil {
		return nil
	}
	proxyURL, _ := http.ProxyFromEnvironment(req)
	return proxyURL
}
