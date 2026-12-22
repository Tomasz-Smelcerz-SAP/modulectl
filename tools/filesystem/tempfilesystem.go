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
	"sync"
	"time"
)

const (
	httpGetTimeout        = 20 * time.Second
	minDialAttemptTimeout = 2 * time.Second
	maxRedirects          = 10
)

var (
	errBadHTTPStatus    = errors.New("bad http status")
	errSSRFRedirect     = errors.New("redirect blocked: destination is a private or non-https address")
	errTooManyRedirects = errors.New("redirect blocked: too many redirects")
)

type TempFileSystem struct {
	files      []*os.File
	httpClient *http.Client
	resolver   hostResolver
	// pinnedAddrs stores the validated IP set for each hostname in the current
	// download chain. Written by pinOriginDirect (initial origin) and checkRedirect
	// (cross-origin redirects); consumed by dialContext to prevent DNS rebinding.
	pinnedAddrs map[string][]string
	mu          sync.Mutex
}

func NewTempFileSystem() *TempFileSystem {
	return newTempFileSystemWithDialer(&net.Resolver{PreferGo: true})
}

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

// IsSymlink reports whether filePath is a symbolic link.
func (fs *TempFileSystem) IsSymlink(filePath string) (bool, error) {
	info, err := os.Lstat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to lstat file %s: %w", filePath, err)
	}
	return info.Mode()&os.ModeSymlink != 0, nil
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

func (fs *TempFileSystem) getBytesFromURL(url *url.URL) ([]byte, error) {
	// Clear pinned addresses from any previous download chain so stale IPs
	// are not reused if DNS has changed between sequential downloads.
	fs.mu.Lock()
	fs.pinnedAddrs = make(map[string][]string)
	fs.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), httpGetTimeout)
	defer cancel()

	// Pin the initial origin so same-origin redirects that force a new connection
	// (e.g. after Connection: close) cannot reach a different IP via DNS rebinding.
	// In direct mode pinOriginDirect resolves and stores the IPs; in proxy mode
	// pinOriginProxy is a no-op (the proxy resolves the CONNECT target itself).
	pinFn := fs.pinOriginDirect
	if proxyForRequest(url) != nil {
		pinFn = pinOriginProxy
	}
	if err := pinFn(ctx, url); err != nil {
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
