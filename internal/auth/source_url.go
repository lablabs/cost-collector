package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"

	"github.com/go-logr/logr"
)

// maxRedirects is the maximum number of redirects that the URL source follows.
const maxRedirects = 10

// NewURLSource returns a source that fetches the JWK set from an https URL.
// With caFile, the client trusts only the CA certificates in that PEM file. Without it, the client uses the system roots.
func NewURLSource(rawURL, caFile string, opts SourceOptions, log logr.Logger) (*ReloadingSource, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("JWK set URL: %w", err)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("JWK set URL %q: scheme must be https", rawURL)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("JWK set URL %q: host is missing", rawURL)
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pemData, err := os.ReadFile(caFile) //nolint:gosec // The operator sets the path with a flag.
		if err != nil {
			return nil, fmt.Errorf("JWK set CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("JWK set CA file %s: no PEM certificate found", caFile)
		}
		tlsConfig.RootCAs = pool
	}

	opts = opts.withDefaults()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	client := &http.Client{
		Timeout:   opts.HTTPTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to %s: scheme must be https", req.URL.Redacted())
			}
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
	target := u.String()
	load := func(ctx context.Context) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return nil, fmt.Errorf("unexpected HTTP status %s", resp.Status)
		}
		return readLimited(resp.Body, opts.MaxBytes)
	}
	return newReloadingSource("URL "+u.Redacted(), load, opts, log), nil
}
