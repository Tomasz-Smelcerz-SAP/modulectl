package filesystem

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testBody = "test-content"

func newTempFileSystemWithClient(client *http.Client) *TempFileSystem {
	return &TempFileSystem{
		files:       []*os.File{},
		httpClient:  client,
		resolver:    &stubResolver{},
		pinnedAddrs: make(map[string][]string),
	}
}

// stubResolver implements hostResolver with fixed responses for deterministic unit tests.
type stubResolver struct {
	addrs []string
	err   error
}

func (s *stubResolver) LookupHost(_ context.Context, _ string) ([]string, error) {
	return s.addrs, s.err
}

func TestDownloadTempFile_DirectHTTPS_Succeeds(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(testBody))
	}))
	t.Cleanup(srv.Close)

	parsedURL, err := url.Parse(srv.URL)
	require.NoError(t, err)

	fs := newTempFileSystemWithClient(srv.Client())
	t.Cleanup(func() { _ = fs.RemoveTempFiles() })

	path, err := fs.DownloadTempFile("", "test-*", parsedURL)
	require.NoError(t, err)
	assert.NotEmpty(t, path)
}

func TestDownloadTempFile_SameHostPathRedirect_Succeeds(t *testing.T) {
	// A single TLS server that redirects /redirect -> /content on the same host.
	// Same-host redirects must be allowed by the production policy even though
	// the host (127.0.0.1) is a loopback address.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/content", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(testBody))
	}))
	t.Cleanup(srv.Close)

	parsedURL, err := url.Parse(srv.URL + "/redirect")
	require.NoError(t, err)

	// Use NewTempFileSystem for production policy; replace transport so the test
	// TLS certificate is trusted.
	fs := NewTempFileSystem()
	fs.httpClient.Transport = srv.Client().Transport
	t.Cleanup(func() { _ = fs.RemoveTempFiles() })

	path, err := fs.DownloadTempFile("", "test-*", parsedURL)
	require.NoError(t, err)
	assert.NotEmpty(t, path)
}

func TestDownloadTempFile_ProhibitedRedirect_Blocked(t *testing.T) {
	// destination is the server that would serve the secret — never contacted if policy works.
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("secret"))
	}))
	t.Cleanup(destination.Close)

	// origin redirects to destination (same loopback host, different port).
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	parsedURL, err := url.Parse(origin.URL)
	require.NoError(t, err)

	// Use NewTempFileSystem for production policy, but replace the transport so the
	// test TLS certificate is trusted. CheckRedirect remains the production one.
	fs := NewTempFileSystem()
	fs.httpClient.Transport = origin.Client().Transport
	t.Cleanup(func() { _ = fs.RemoveTempFiles() })

	_, err = fs.DownloadTempFile("", "test-*", parsedURL)
	require.ErrorIs(t, err, errSSRFRedirect)
}

// --- checkRedirect policy unit tests ---

// defaultFS is a convenience instance for tests that call checkRedirect directly.
var defaultFS = NewTempFileSystem()

func makeReq(t *testing.T, rawURL string) *http.Request {
	t.Helper()
	u, err := url.Parse(rawURL)
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u.String(), nil)
	require.NoError(t, err)
	return req
}

// via builds a []*http.Request chain whose first entry is a request to originURL,
// matching what http.Client passes to CheckRedirect.
func via(t *testing.T, originURL string) []*http.Request {
	t.Helper()
	return []*http.Request{makeReq(t, originURL)}
}

func TestCheckRedirect_HTTPSPublicHost_Allowed(t *testing.T) {
	// Use a public IP literal to avoid a live DNS lookup in unit tests.
	// 1.1.1.1 is Cloudflare's public resolver — not in any private range.
	req := makeReq(t, "https://1.1.1.1/some/file.yaml")
	err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.NoError(t, err)
}

func TestCheckRedirect_HTTPScheme_Blocked(t *testing.T) {
	req := makeReq(t, "http://example.com/file.yaml")
	err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect blocked")
}

func TestCheckRedirect_Loopback_Blocked(t *testing.T) {
	req := makeReq(t, "https://127.0.0.1/secret")
	err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect blocked")
}

func TestCheckRedirect_UnspecifiedAddress_Blocked(t *testing.T) {
	for _, addr := range []string{
		"https://0.0.0.0/secret",
		"https://[::]/secret",
	} {
		req := makeReq(t, addr)
		err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
		require.Error(t, err, "expected block for %s", addr)
		assert.Contains(t, err.Error(), "redirect blocked")
	}
}

func TestCheckRedirect_IPv6Loopback_Blocked(t *testing.T) {
	req := makeReq(t, "https://[::1]/secret")
	err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect blocked")
}

func TestCheckRedirect_RFC1918_Blocked(t *testing.T) {
	for _, addr := range []string{
		"https://10.0.0.1/secret",
		"https://172.16.0.1/secret",
		"https://192.168.1.1/secret",
	} {
		req := makeReq(t, addr)
		err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
		require.Error(t, err, "expected block for %s", addr)
		assert.Contains(t, err.Error(), "redirect blocked")
	}
}

func TestCheckRedirect_CGNAT_Blocked(t *testing.T) {
	// RFC6598 100.64.0.0/10 — used by Tailscale and other overlay networks.
	for _, addr := range []string{
		"https://100.64.0.1/secret",
		"https://100.127.255.255/secret",
	} {
		req := makeReq(t, addr)
		err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
		require.Error(t, err, "expected block for %s", addr)
		assert.Contains(t, err.Error(), "redirect blocked")
	}
}

func TestCheckRedirect_LinkLocal_Blocked(t *testing.T) {
	req := makeReq(t, "https://169.254.169.254/latest/meta-data/")
	err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect blocked")
}

func TestCheckRedirect_IPv6LinkLocal_Blocked(t *testing.T) {
	req := makeReq(t, "https://[fe80::1]/secret")
	err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect blocked")
}

func TestCheckRedirect_IPv6UniqueLocal_Blocked(t *testing.T) {
	for _, addr := range []string{
		"https://[fc00::1]/secret",
		"https://[fd00::1]/secret",
	} {
		req := makeReq(t, addr)
		err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
		require.Error(t, err, "expected block for %s", addr)
		assert.Contains(t, err.Error(), "redirect blocked")
	}
}

func TestCheckRedirect_ScopedIPv6LinkLocal_Blocked(t *testing.T) {
	// fe80::1%eth0 — zone ID must be stripped before classification.
	// url.Parse percent-encodes the '%' as '%25', Hostname() decodes it back.
	req := makeReq(t, "https://[fe80::1%25eth0]/secret")
	err := defaultFS.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect blocked")
}

func TestCheckRedirect_TooManyRedirects_Blocked(t *testing.T) {
	req := makeReq(t, "https://1.1.1.1/file.yaml")
	manyVia := make([]*http.Request, maxRedirects)
	for i := range manyVia {
		manyVia[i] = makeReq(t, "https://origin.example.com/")
	}
	err := defaultFS.checkRedirect(req, manyVia)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "too many redirects")
}

func TestCheckRedirect_SameHost_Allowed(t *testing.T) {
	// Same-host redirect (e.g. /redirect -> /content) must be allowed even when
	// the host resolves to a private IP — the user explicitly configured this origin.
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"10.0.0.1"}})
	req := makeReq(t, "https://artifacts.internal/content")
	err := fs.checkRedirect(req, via(t, "https://artifacts.internal/redirect"))
	require.NoError(t, err)
}

func TestCheckRedirect_SameHostExplicitPort_Allowed(t *testing.T) {
	// artifacts.internal:443 is the same origin as artifacts.internal — must not
	// fall through to DNS validation and get blocked on a private IP.
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"10.0.0.1"}})
	req := makeReq(t, "https://artifacts.internal:443/content")
	err := fs.checkRedirect(req, via(t, "https://artifacts.internal/redirect"))
	require.NoError(t, err)
}

func TestCheckRedirect_SameHostCaseInsensitive_Allowed(t *testing.T) {
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"10.0.0.1"}})
	req := makeReq(t, "https://ARTIFACTS.INTERNAL/content")
	err := fs.checkRedirect(req, via(t, "https://artifacts.internal/redirect"))
	require.NoError(t, err)
}

func TestCheckRedirect_HomographHostname_NotSameOrigin(t *testing.T) {
	// İ.example.test (U+0130, capital I with dot) lowercases to i.example.test
	// via strings.ToLower, making them appear as the same origin. IDNA punycode
	// normalization must distinguish them so the redirect is not given the
	// trusted same-origin bypass and falls through to resolveAndValidate instead.
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"1.1.1.1"}})
	// origin is the Unicode host; redirect destination is the visually similar ASCII host
	req := makeReq(t, "https://i.example.test/content")
	err := fs.checkRedirect(req, via(t, "https://İ.example.test/redirect"))
	// Must NOT take the same-origin bypass — resolveAndValidate runs and allows
	// the public IP, so no error expected. The important thing is it was validated.
	require.NoError(t, err)
	fs.mu.Lock()
	_, pinned := fs.pinnedAddrs["i.example.test"]
	fs.mu.Unlock()
	assert.True(t, pinned, "i.example.test should have been resolved and pinned, not bypassed as same-origin")
}

func TestCheckRedirect_SameIPv6HostExplicitPort_Allowed(t *testing.T) {
	// [::1] and [::1]:443 must normalize to the same origin so a same-host
	// redirect that adds or drops the explicit port is not incorrectly blocked.
	fs := newTempFileSystemWithDialer(&stubResolver{})
	req := makeReq(t, "https://[::1]:443/content")
	err := fs.checkRedirect(req, via(t, "https://[::1]/redirect"))
	require.NoError(t, err)
}

func TestCheckRedirect_HostnameResolvingToPrivateIP_Blocked(t *testing.T) {
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"10.0.0.1"}})
	req := makeReq(t, "https://evil.example.com/secret")
	err := fs.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.ErrorIs(t, err, errSSRFRedirect)
}

func TestCheckRedirect_HostnameResolvingToPublicIP_Allowed(t *testing.T) {
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"1.1.1.1"}})
	req := makeReq(t, "https://example.com/file.yaml")
	err := fs.checkRedirect(req, via(t, "https://origin.example.com/"))
	require.NoError(t, err)
}

func TestCheckRedirect_PinsAddrsForDialContext(t *testing.T) {
	// After checkRedirect approves a cross-host redirect, the resolved IPs must
	// be stored in pinnedAddrs so DialContext can use them without a second lookup.
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"1.1.1.1", "1.0.0.1"}})
	req := makeReq(t, "https://example.com/file.yaml")
	require.NoError(t, fs.checkRedirect(req, via(t, "https://origin.example.com/")))

	fs.mu.Lock()
	pinned := fs.pinnedAddrs["example.com"]
	fs.mu.Unlock()
	assert.Equal(t, []string{"1.1.1.1", "1.0.0.1"}, pinned)
}

// --- dialContext unit tests ---

// startTCPListener starts a TCP listener on 127.0.0.1 and returns its address and a cleanup func.
func startTCPListener(t *testing.T) string {
	t.Helper()
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	return ln.Addr().String()
}

func TestDialContext_PinnedAddress_ConnectsWithoutDNS(t *testing.T) {
	// A real TCP listener so dialContext can actually connect.
	addr := startTCPListener(t)
	host, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)

	// countingResolver records how many times LookupHost is called.
	lookups := 0
	counting := &stubResolver{}
	fs := newTempFileSystemWithDialer(counting)
	_ = counting // unused after construction — we track via closure below
	fs.resolver = &countingResolver{delegate: counting, count: &lookups}

	// Pin the listener's IP for "redirect.example.com".
	fs.mu.Lock()
	fs.pinnedAddrs["redirect.example.com"] = []string{host}
	fs.mu.Unlock()

	dialer := &net.Dialer{}
	dial := fs.dialContext(dialer)
	conn, err := dial(t.Context(), "tcp", net.JoinHostPort("redirect.example.com", port))
	require.NoError(t, err)
	conn.Close()
	assert.Equal(t, 0, lookups, "dialContext must not perform a DNS lookup for pinned hosts")
}

func TestDialContext_PinnedAddress_FallsBackToSecondAddress(t *testing.T) {
	// Start a listener — only the second pinned address should reach it.
	goodAddr := startTCPListener(t)
	goodHost, goodPort, err := net.SplitHostPort(goodAddr)
	require.NoError(t, err)

	// stubDialer records every dial attempt and fails for a configured set of IPs.
	var dialAttempts []string
	stub := &stubTCPDialer{
		attempts:  &dialAttempts,
		failHosts: map[string]bool{"192.0.2.1": true},
	}

	fs := newTempFileSystemWithDialer(&stubResolver{})
	fs.mu.Lock()
	// First IP is an RFC 5737 TEST-NET address the stub rejects immediately.
	// Second IP is the real listener.
	fs.pinnedAddrs["redirect.example.com"] = []string{"192.0.2.1", goodHost}
	fs.mu.Unlock()

	dial := fs.dialContext(stub)
	conn, err := dial(t.Context(), "tcp", net.JoinHostPort("redirect.example.com", goodPort))
	require.NoError(t, err)
	conn.Close()

	require.Len(t, dialAttempts, 2, "expected exactly two dial attempts")
	assert.Equal(t, net.JoinHostPort("192.0.2.1", goodPort), dialAttempts[0])
	assert.Equal(t, net.JoinHostPort(goodHost, goodPort), dialAttempts[1])
}

// stubTCPDialer implements tcpDialer, recording attempts and failing configured hosts.
type stubTCPDialer struct {
	attempts  *[]string
	failHosts map[string]bool
}

func (s *stubTCPDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, _ := net.SplitHostPort(addr)
	*s.attempts = append(*s.attempts, addr)
	if s.failHosts[host] {
		return nil, errors.New("stubbed dial failure")
	}
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

func TestDialContext_UnpinnedAddress_DialsNormally(t *testing.T) {
	// No pin for this host — dialContext must fall through to the normal dialer.
	// Use a real listener so the dial can succeed.
	addr := startTCPListener(t)
	_, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)

	fs := newTempFileSystemWithDialer(&stubResolver{})
	dialer := &net.Dialer{}
	dial := fs.dialContext(dialer)
	// Dial 127.0.0.1 directly (IP literal) — takes the IP-literal fast path.
	conn, err := dial(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", port))
	require.NoError(t, err)
	conn.Close()
}

// countingResolver wraps a hostResolver and counts LookupHost calls.
type countingResolver struct {
	delegate hostResolver
	count    *int
}

func (c *countingResolver) LookupHost(ctx context.Context, host string) ([]string, error) {
	*c.count++
	return c.delegate.LookupHost(ctx, host)
}

// --- pinOrigin unit tests ---

func TestPinOrigin_PinsInitialOrigin(t *testing.T) {
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"1.1.1.1"}})
	parsedURL, err := url.Parse("https://cdn.example.com/manifest.yaml")
	require.NoError(t, err)

	require.NoError(t, fs.pinOrigin(t.Context(), parsedURL))

	fs.mu.Lock()
	pinned := fs.pinnedAddrs["cdn.example.com"]
	fs.mu.Unlock()
	assert.Equal(t, []string{"1.1.1.1"}, pinned)
}

func TestPinOrigin_IPLiteral_Skipped(t *testing.T) {
	// IP literal origins need no resolution — pinOrigin must not call LookupHost.
	lookups := 0
	fs := newTempFileSystemWithDialer(&countingResolver{
		delegate: &stubResolver{addrs: []string{"1.1.1.1"}},
		count:    &lookups,
	})
	parsedURL, err := url.Parse("https://1.1.1.1/manifest.yaml")
	require.NoError(t, err)

	require.NoError(t, fs.pinOrigin(t.Context(), parsedURL))
	assert.Equal(t, 0, lookups)
}

func TestPinOrigin_SameOriginRedirectUsesPinnedAddresses(t *testing.T) {
	// After pinOrigin runs, a same-origin redirect must find the host in pinnedAddrs
	// so dialContext uses the validated IPs rather than re-resolving — closing the
	// DNS rebinding window for Connection: close same-origin redirects.
	fs := newTempFileSystemWithDialer(&stubResolver{addrs: []string{"1.1.1.1"}})
	parsedURL, err := url.Parse("https://cdn.example.com/manifest.yaml")
	require.NoError(t, err)
	require.NoError(t, fs.pinOrigin(t.Context(), parsedURL))

	// Same-origin redirect — checkRedirect returns nil without resolving.
	req := makeReq(t, "https://cdn.example.com/next")
	require.NoError(t, fs.checkRedirect(req, via(t, "https://cdn.example.com/manifest.yaml")))

	// pinnedAddrs must still hold the original IPs — not been cleared or overwritten.
	fs.mu.Lock()
	pinned := fs.pinnedAddrs["cdn.example.com"]
	fs.mu.Unlock()
	assert.Equal(t, []string{"1.1.1.1"}, pinned)
}

// --- resolveAndValidate unit tests ---

func TestResolveAndValidate_PublicAddresses_Allowed(t *testing.T) {
	stub := &stubResolver{addrs: []string{"1.1.1.1", "1.0.0.1"}}
	addrs, err := resolveAndValidate(t.Context(), stub, "example.com")
	require.NoError(t, err)
	assert.Equal(t, []string{"1.1.1.1", "1.0.0.1"}, addrs)
}

func TestResolveAndValidate_PrivateAddress_Blocked(t *testing.T) {
	stub := &stubResolver{addrs: []string{"10.0.0.1"}}
	_, err := resolveAndValidate(t.Context(), stub, "evil.example.com")
	require.ErrorIs(t, err, errSSRFRedirect)
}

func TestResolveAndValidate_MixedAddresses_Blocked(t *testing.T) {
	// Even one private address in the answer set must block the request.
	stub := &stubResolver{addrs: []string{"1.1.1.1", "169.254.169.254"}}
	_, err := resolveAndValidate(t.Context(), stub, "evil.example.com")
	require.ErrorIs(t, err, errSSRFRedirect)
}

func TestResolveAndValidate_LookupFailure_ReturnsError(t *testing.T) {
	stubErr := errors.New("DNS lookup failed")
	stub := &stubResolver{err: stubErr}
	_, err := resolveAndValidate(t.Context(), stub, "unresolvable.example.com")
	require.Error(t, err)
	assert.NotErrorIs(t, err, errSSRFRedirect)
}

func TestResolveAndValidate_LoopbackHostname_Blocked(t *testing.T) {
	// Simulates "localhost" resolving to 127.0.0.1 — must be blocked.
	stub := &stubResolver{addrs: []string{"127.0.0.1"}}
	_, err := resolveAndValidate(t.Context(), stub, "localhost")
	require.ErrorIs(t, err, errSSRFRedirect)
}
