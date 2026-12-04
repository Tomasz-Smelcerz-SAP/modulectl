package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
)

const (
	httpGetTimeout        = 20 * time.Second
	dialAttemptTimeout    = httpGetTimeout / 2
	minDialAttemptTimeout = 2 * time.Second
	maxRedirects          = 10
)

var (
	errBadHTTPStatus    = errors.New("bad http status")
	errSSRFRedirect     = errors.New("redirect blocked: destination is a private or non-https address")
	errTooManyRedirects = errors.New("redirect blocked: too many redirects")
)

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

type hostResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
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

type TempFileSystem struct {
	files      []*os.File
	httpClient *http.Client
	resolver   hostResolver
	// pinnedAddrs stores the validated IP set resolved by checkRedirect for each
	// redirect hostname. DialContext uses these IPs to pin the connection — dialing
	// only addresses from the already-validated set closes the DNS-rebinding window.
	// Entries are written by checkRedirect and consumed by DialContext; the mutex
	// protects concurrent redirect handling by the http.Client.
	pinnedAddrs map[string][]string
	mu          sync.Mutex
}

func NewTempFileSystem() *TempFileSystem {
	return newTempFileSystemWithDialer(&net.Resolver{PreferGo: true})
}

// newTempFileSystemWithDialer wires up an HTTP client with the following design:
//
//   - checkRedirect validates every redirect destination: scheme must be HTTPS,
//     IP literals must not be private, and hostname-based destinations are resolved
//     and checked against the private-range blocklist. Validated IPs are stored in
//     pinnedAddrs so DialContext can reuse them without a second lookup.
//
//   - DialContext checks pinnedAddrs for the hostname being dialed. If a pinned
//     entry exists (i.e. this is a redirect destination), it dials only from that
//     validated set — no second DNS lookup, no rebinding window. If no entry exists
//     (initial request, or proxy address), it dials normally without validation,
//     so internal URLs and proxy hostnames are unaffected.
//
// # Proxy environments
//
// modulectl only fetches HTTPS URLs (enforced upstream in the module-config reader
// and in checkRedirect). HTTPS traffic through a proxy always uses HTTP CONNECT:
// the client asks the proxy to open a raw TCP tunnel to the target host, then
// performs the TLS handshake through that tunnel. A non-CONNECT ("plain HTTP")
// proxy cannot be used for HTTPS — it would need to terminate TLS, which itself
// requires CONNECT.
//
// Because Go's Transport calls DialContext with the proxy's address (not the
// target's), DialContext never sees redirect destination hostnames in the proxied
// path — the proxy dials the destination itself. checkRedirect's DNS check is
// therefore the only validation that covers redirect destinations via a proxy.
// A DNS rebinding race remains (the proxy does its own lookup independently), but
// that is the proxy's responsibility to prevent via egress policy.
func newTempFileSystemWithDialer(resolver hostResolver) *TempFileSystem {
	tfs := &TempFileSystem{
		files:       []*os.File{},
		resolver:    resolver,
		pinnedAddrs: make(map[string][]string),
	}
	dialer := &net.Dialer{}
	//nolint:forcetypeassert // http.DefaultTransport is always *http.Transport
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = tfs.dialContext(dialer)
	tfs.httpClient = &http.Client{
		Timeout:       httpGetTimeout,
		CheckRedirect: tfs.checkRedirect,
		Transport:     transport,
	}
	return tfs
}

func (fs *TempFileSystem) DownloadTempFile(dir, pattern string, url *url.URL) (string, error) {
	bytes, err := fs.getBytesFromURL(url)
	if err != nil {
		return "", fmt.Errorf("failed to download file from %s: %w", url, err)
	}

	tmpFile, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fmt.Errorf("failed to create temp file with pattern %s: %w", pattern, err)
	}
	defer tmpFile.Close()
	fs.files = append(fs.files, tmpFile)
	if _, err := tmpFile.Write(bytes); err != nil {
		return "", fmt.Errorf("failed to write to temp file %s: %w", tmpFile.Name(), err)
	}
	return tmpFile.Name(), nil
}

// FileExists checks if a file exists at the given filePath and is a regular file.
func (fs *TempFileSystem) FileExists(filePath string) (bool, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil // File does not exist
		}
		return false, fmt.Errorf("failed to stat file %s: %w", filePath, err)
	}
	return info.Mode().IsRegular(), nil
}

func (fs *TempFileSystem) RemoveTempFiles() []error {
	var errs []error
	for _, file := range fs.files {
		err := os.Remove(file.Name())
		if err != nil {
			errs = append(errs, err)
		}
	}
	fs.files = []*os.File{}
	return errs
}

type tcpDialer interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// dialContext returns a DialContext function for the HTTP transport.
//
// For redirect destinations, checkRedirect resolves and validates the hostname
// and stores the approved IPs in pinnedAddrs. dialContext then dials only from
// that set — no second DNS lookup, closing the DNS-rebinding window.
//
// For the initial request or proxy addresses (no pinnedAddrs entry), it dials
// normally so internal URLs and proxy hostnames are unaffected.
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
		if ascii, idnaErr := idna.Lookup.ToASCII(host); idnaErr == nil {
			host = ascii
		}
		fs.mu.Lock()
		pinned, ok := fs.pinnedAddrs[host]
		fs.mu.Unlock()
		if !ok {
			// No pinned entry: initial request or proxy address — dial normally.
			return dialer.DialContext(ctx, network, addr)
		}
		// Pinned entry: redirect destination validated by checkRedirect.
		// Dial only from the already-validated IP set — no second DNS lookup.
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
	// validated set so DialContext can pin the connection without a second lookup.
	// For proxied connections DialContext receives the proxy address and never dials
	// the redirect destination directly, so this check is the only validation that
	// covers that path (a DNS rebinding race remains, but preventing that is the
	// proxy's responsibility).
	addrs, err := resolveAndValidate(req.Context(), fs.resolver, host)
	if err != nil {
		return err
	}
	fs.mu.Lock()
	fs.pinnedAddrs[host] = addrs
	fs.mu.Unlock()
	return nil
}

// pinOrigin resolves the initial request URL's hostname and stores the validated
// IPs in pinnedAddrs so dialContext uses them for all connections to that host
// during this download chain — including same-origin redirects that force a new
// connection. This closes the DNS rebinding window for the initial origin.
//
// Pinning is skipped for proxied requests: an HTTPS proxy resolves the CONNECT
// target itself and the hostname need not resolve locally. checkRedirect's DNS
// validation still covers redirect destinations in that path.
func (fs *TempFileSystem) pinOrigin(ctx context.Context, reqURL *url.URL) error {
	host := reqURL.Hostname()
	if net.ParseIP(host) != nil {
		return nil // IP literal — no resolution needed
	}
	// Skip pinning if the request will be routed through a proxy.
	proxyReq, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return fmt.Errorf("failed to build proxy-check request for %s: %w", reqURL, err)
	}
	if proxyURL, _ := http.ProxyFromEnvironment(proxyReq); proxyURL != nil {
		return nil
	}
	if ascii, idnaErr := idna.Lookup.ToASCII(host); idnaErr == nil {
		host = ascii
	}
	addrs, err := fs.resolver.LookupHost(ctx, host)
	if err != nil {
		return fmt.Errorf("failed to resolve origin host %s: %w", host, err)
	}
	fs.mu.Lock()
	fs.pinnedAddrs[host] = addrs
	fs.mu.Unlock()
	return nil
}

func (fs *TempFileSystem) getBytesFromURL(url *url.URL) ([]byte, error) {
	// Clear pinned addresses from any previous download chain so stale IPs
	// are not reused if DNS has changed between sequential downloads.
	fs.mu.Lock()
	fs.pinnedAddrs = make(map[string][]string)
	fs.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), httpGetTimeout)
	defer cancel()

	// Pin the initial origin so same-origin redirects that force a new connection
	// (e.g. after Connection: close) cannot be redirected to a private IP via DNS
	// rebinding. Cross-origin redirect destinations are pinned by checkRedirect.
	if err := fs.pinOrigin(ctx, url); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP GET request for %s: %w", url, err)
	}

	resp, err := fs.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("HTTP GET request failed for %s: %w", url, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			err = fmt.Errorf("failed to close response body: %w", closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"received status code %d for GET request to %s: %w",
			resp.StatusCode,
			url,
			errBadHTTPStatus,
		)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body from %s: %w", url, err)
	}

	return data, nil
}
