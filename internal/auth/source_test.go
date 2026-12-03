package auth_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/lestrrat-go/jwx/v3/jwk"

	"github.com/lablabs/cost-collector/internal/auth"
	"github.com/lablabs/cost-collector/internal/auth/authtest"
)

// fakeClock is a clock for the Now hook that moves only when the test calls Advance.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// testOptions returns source options with a long reload interval, so that only the test triggers loads.
func testOptions(clock *fakeClock) auth.SourceOptions {
	return auth.SourceOptions{
		RefreshInterval:    time.Hour,
		MinRefreshInterval: time.Minute,
		HTTPTimeout:        5 * time.Second,
		Now:                clock.Now,
	}
}

// setJSON returns the JSON form of the public keys of the issuers.
func setJSON(t *testing.T, issuers ...*authtest.Issuer) []byte {
	t.Helper()
	set := jwk.NewSet()
	for _, iss := range issuers {
		key, ok := iss.Public.LookupKeyID(iss.KeyID)
		if !ok {
			t.Fatalf("issuer has no public key %q", iss.KeyID)
		}
		if err := set.AddKey(key); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// privateSetJSON returns the JSON form of the private keys of the issuer.
func privateSetJSON(t *testing.T, iss *authtest.Issuer) []byte {
	t.Helper()
	b, err := json.Marshal(iss.Private)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// replaceFile writes data to a new file and renames it over path, like the kubelet swaps a Secret mount.
func replaceFile(t *testing.T, path string, data []byte) {
	t.Helper()
	tmp := filepath.Join(filepath.Dir(path), ".tmp-"+filepath.Base(path))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func hasKey(t *testing.T, src auth.KeySource, kid string) bool {
	t.Helper()
	set, err := src.Keys(t.Context())
	if err != nil {
		t.Fatalf("Keys: %v", err)
	}
	_, ok := set.LookupKeyID(kid)
	return ok
}

func TestFileSourceStartFails(t *testing.T) {
	dir := t.TempDir()
	priv := filepath.Join(dir, "private.json")
	if err := os.WriteFile(priv, privateSetJSON(t, authtest.NewIssuer(t, "ES256")), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"missing file": filepath.Join(dir, "missing.json"),
		"private key":  priv,
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			src := auth.NewFileSource(path, testOptions(newFakeClock()), logr.Discard())
			if err := src.Start(t.Context()); err == nil {
				t.Fatal("expected an error")
			}
			if src.Ready() {
				t.Fatal("source is ready after a failed load")
			}
			if _, err := src.Keys(t.Context()); err == nil {
				t.Fatal("Keys: expected an error")
			}
		})
	}
}

func TestFileSourceReloadLoopPicksUpNewKey(t *testing.T) {
	oldIss, newIss := authtest.NewIssuer(t, "ES256"), authtest.NewIssuer(t, "EdDSA")
	path := filepath.Join(t.TempDir(), "jwks.json")
	if err := os.WriteFile(path, setJSON(t, oldIss), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := auth.SourceOptions{RefreshInterval: 10 * time.Millisecond, MinRefreshInterval: time.Millisecond}
	src := auth.NewFileSource(path, opts, logr.Discard())
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !src.Ready() || !hasKey(t, src, oldIss.KeyID) {
		t.Fatal("first load did not give the old key")
	}
	if err := os.WriteFile(path, setJSON(t, newIss), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !hasKey(t, src, newIss.KeyID) {
		if time.Now().After(deadline) {
			t.Fatal("reload loop did not pick up the new key")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFileSourceBadWriteKeepsOldSet(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	path := filepath.Join(t.TempDir(), "jwks.json")
	if err := os.WriteFile(path, setJSON(t, iss), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	var logs logBuffer
	src := auth.NewFileSource(path, testOptions(clock), logs.logger())
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"not json":    []byte("{not json"),
		"private key": privateSetJSON(t, authtest.NewIssuer(t, "ES256")),
	} {
		t.Run(name, func(t *testing.T) {
			replaceFile(t, path, data)
			clock.Advance(2 * time.Minute)
			src.Refresh(t.Context())
			if !src.Ready() || !hasKey(t, src, iss.KeyID) {
				t.Fatal("old set is lost after a bad write")
			}
		})
	}
	if !strings.Contains(logs.String(), path) {
		t.Fatalf("log has no error for %s:\n%s", path, logs.String())
	}
}

func TestFileSourceReadsRenamedFile(t *testing.T) {
	oldIss, newIss := authtest.NewIssuer(t, "ES256"), authtest.NewIssuer(t, "ES256")
	path := filepath.Join(t.TempDir(), "jwks.json")
	replaceFile(t, path, setJSON(t, oldIss))
	clock := newFakeClock()
	src := auth.NewFileSource(path, testOptions(clock), logr.Discard())
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	replaceFile(t, path, setJSON(t, newIss))
	clock.Advance(2 * time.Minute)
	src.Refresh(t.Context())
	if !hasKey(t, src, newIss.KeyID) || hasKey(t, src, oldIss.KeyID) {
		t.Fatal("source did not read the renamed file")
	}
}

func TestFileSourceKeyRotation(t *testing.T) {
	oldIss, newIss := authtest.NewIssuer(t, "ES256"), authtest.NewIssuer(t, "RS256")
	path := filepath.Join(t.TempDir(), "jwks.json")
	replaceFile(t, path, setJSON(t, oldIss, newIss))
	clock := newFakeClock()
	src := auth.NewFileSource(path, testOptions(clock), logr.Discard())
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewJWTVerifier(auth.DefaultConfig(), src, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour)
	oldTok, newTok := oldIss.AgentToken(t, "acme", exp), newIss.AgentToken(t, "acme", exp)
	for name, tok := range map[string]string{"old": oldTok, "new": newTok} {
		if _, err := v.Verify(t.Context(), tok); err != nil {
			t.Fatalf("overlap: %s token rejected: %v", name, err)
		}
	}

	replaceFile(t, path, setJSON(t, newIss))
	clock.Advance(2 * time.Minute)
	src.Refresh(t.Context())
	if _, err := v.Verify(t.Context(), newTok); err != nil {
		t.Fatalf("after rotation: new token rejected: %v", err)
	}
	if _, err := v.Verify(t.Context(), oldTok); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("after rotation: old token error = %v, want ErrInvalidToken", err)
	}
}

// jwksServer is a TLS test server that serves a JWK set and counts the requests.
type jwksServer struct {
	*httptest.Server
	hits     atomic.Int64
	status   atomic.Int64
	body     atomic.Pointer[[]byte]
	block    atomic.Pointer[chan struct{}]
	redirect atomic.Pointer[string]
	caFile   string
	// aborted gets a value when the client cancels a blocked request.
	aborted chan struct{}
}

func newJWKSServer(t *testing.T, body []byte) *jwksServer {
	t.Helper()
	s := &jwksServer{aborted: make(chan struct{}, 16)}
	s.status.Store(http.StatusOK)
	s.body.Store(&body)
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		if to := s.redirect.Load(); to != nil {
			http.Redirect(w, r, *to, http.StatusFound)
			return
		}
		if ch := s.block.Load(); ch != nil {
			select {
			case <-*ch:
			case <-r.Context().Done():
				s.aborted <- struct{}{}
				return
			}
		}
		w.WriteHeader(int(s.status.Load()))
		_, _ = w.Write(*s.body.Load())
	}))
	t.Cleanup(s.Close)
	s.caFile = filepath.Join(t.TempDir(), "ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	if err := os.WriteFile(s.caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

func newURLSource(t *testing.T, rawURL, caFile string, opts auth.SourceOptions) *auth.ReloadingSource {
	t.Helper()
	src, err := auth.NewURLSource(rawURL, caFile, opts, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func TestURLSourceWithCAFile(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	srv := newJWKSServer(t, setJSON(t, iss))
	src := newURLSource(t, srv.URL+"/jwks.json", srv.caFile, testOptions(newFakeClock()))
	if src.Ready() {
		t.Fatal("source is ready before the first fetch")
	}
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !src.Ready() || !hasKey(t, src, iss.KeyID) {
		t.Fatal("first fetch did not give the key")
	}
}

func TestURLSourceWithoutCAFileFails(t *testing.T) {
	srv := newJWKSServer(t, setJSON(t, authtest.NewIssuer(t, "ES256")))
	src := newURLSource(t, srv.URL, "", testOptions(newFakeClock()))
	err := src.Start(t.Context())
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("Start error = %v, want an unknown authority error", err)
	}
	if src.Ready() {
		t.Fatal("source is ready after a failed fetch")
	}
}

func TestNewURLSourceRejects(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(notPEM, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ url, ca string }{
		"http url":        {url: "http://example.com/jwks.json"},
		"no host":         {url: "https:///jwks.json"},
		"bad url":         {url: "https://exa mple.com/"},
		"missing CA file": {url: "https://example.com/jwks.json", ca: filepath.Join(dir, "missing.pem")},
		"CA file not PEM": {url: "https://example.com/jwks.json", ca: notPEM},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := auth.NewURLSource(tc.url, tc.ca, auth.SourceOptions{}, logr.Discard()); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestURLSourceBodyOverLimitFails(t *testing.T) {
	body := setJSON(t, authtest.NewIssuer(t, "ES256"))
	srv := newJWKSServer(t, body)
	opts := testOptions(newFakeClock())
	opts.MaxBytes = int64(len(body) - 1)
	src := newURLSource(t, srv.URL, srv.caFile, opts)
	if err := src.Start(t.Context()); err == nil {
		t.Fatal("expected an error for a body over MaxBytes")
	}
	opts.MaxBytes = int64(len(body))
	src = newURLSource(t, srv.URL, srv.caFile, opts)
	if err := src.Start(t.Context()); err != nil {
		t.Fatalf("body of exactly MaxBytes: %v", err)
	}
}

func TestURLSourceServerErrorKeepsSet(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	srv := newJWKSServer(t, setJSON(t, iss))
	clock := newFakeClock()
	src := newURLSource(t, srv.URL, srv.caFile, testOptions(clock))
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv.status.Store(http.StatusInternalServerError)
	clock.Advance(2 * time.Minute)
	src.Refresh(t.Context())
	if got := srv.hits.Load(); got != 2 {
		t.Fatalf("hits = %d, want 2", got)
	}
	if !src.Ready() || !hasKey(t, src, iss.KeyID) {
		t.Fatal("set is lost after a 500")
	}
}

func TestURLSourceReadyAfterFirstGoodFetch(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	srv := newJWKSServer(t, setJSON(t, iss))
	srv.status.Store(http.StatusServiceUnavailable)
	clock := newFakeClock()
	src := newURLSource(t, srv.URL, srv.caFile, testOptions(clock))
	if err := src.Start(t.Context()); err == nil {
		t.Fatal("expected an error for a 503")
	}
	if src.Ready() {
		t.Fatal("source is ready after a 503")
	}
	srv.status.Store(http.StatusOK)
	clock.Advance(2 * time.Minute)
	src.Refresh(t.Context())
	if !src.Ready() || !hasKey(t, src, iss.KeyID) {
		t.Fatal("source is not ready after a good fetch")
	}
}

func TestURLSourceUnknownKidRateLimit(t *testing.T) {
	known := authtest.NewIssuer(t, "ES256")
	srv := newJWKSServer(t, setJSON(t, known))
	clock := newFakeClock()
	src := newURLSource(t, srv.URL, srv.caFile, testOptions(clock))
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewJWTVerifier(auth.DefaultConfig(), src, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour)

	clock.Advance(2 * time.Minute)
	if _, err := v.Verify(t.Context(), authtest.NewIssuer(t, "ES256").AgentToken(t, "acme", exp)); err == nil {
		t.Fatal("unknown kid accepted")
	}
	if got := srv.hits.Load(); got != 2 {
		t.Fatalf("hits after the first unknown kid = %d, want 2", got)
	}
	clock.Advance(30 * time.Second)
	if _, err := v.Verify(t.Context(), authtest.NewIssuer(t, "ES256").AgentToken(t, "acme", exp)); err == nil {
		t.Fatal("unknown kid accepted")
	}
	if got := srv.hits.Load(); got != 2 {
		t.Fatalf("hits after the second unknown kid = %d, want 2", got)
	}
}

func TestURLSourceConcurrentRefreshSharesOneFetch(t *testing.T) {
	srv := newJWKSServer(t, setJSON(t, authtest.NewIssuer(t, "ES256")))
	clock := newFakeClock()
	src := newURLSource(t, srv.URL, srv.caFile, testOptions(clock))
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	srv.block.Store(&release)
	clock.Advance(2 * time.Minute)

	const callers = 8
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src.Refresh(t.Context())
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for srv.hits.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("no refresh fetch arrived")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := srv.hits.Load(); got != 2 {
		t.Fatalf("hits = %d, want 2", got)
	}
}

func TestURLSourceRedirectToHTTPFails(t *testing.T) {
	var plainHits atomic.Int64
	body := setJSON(t, authtest.NewIssuer(t, "ES256"))
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(plain.Close)
	srv := newJWKSServer(t, body)
	to := plain.URL + "/jwks.json"
	srv.redirect.Store(&to)

	src := newURLSource(t, srv.URL, srv.caFile, testOptions(newFakeClock()))
	if err := src.Start(t.Context()); err == nil {
		t.Fatal("expected an error for a redirect to http")
	}
	if src.Ready() {
		t.Fatal("source is ready after a redirect to http")
	}
	if got := plainHits.Load(); got != 0 {
		t.Fatalf("http server hits = %d, want 0", got)
	}
}

func TestURLSourceRefreshHonoursCallerContext(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	srv := newJWKSServer(t, setJSON(t, iss))
	clock := newFakeClock()
	src := newURLSource(t, srv.URL, srv.caFile, testOptions(clock))
	if err := src.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	srv.block.Store(&release)
	t.Cleanup(func() { close(release) })
	clock.Advance(2 * time.Minute)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		src.Refresh(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Refresh did not return after the caller context expired")
	}
	if !hasKey(t, src, iss.KeyID) {
		t.Fatal("set is lost")
	}
}

func TestURLSourceShutdownStopsRunningLoad(t *testing.T) {
	srv := newJWKSServer(t, setJSON(t, authtest.NewIssuer(t, "ES256")))
	clock := newFakeClock()
	src := newURLSource(t, srv.URL, srv.caFile, testOptions(clock))
	startCtx, stop := context.WithCancel(t.Context())
	defer stop()
	if err := src.Start(startCtx); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	srv.block.Store(&release)
	t.Cleanup(func() { close(release) })
	clock.Advance(2 * time.Minute)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	src.Refresh(ctx)
	stop()
	select {
	case <-srv.aborted:
	case <-time.After(time.Second):
		t.Fatal("the running fetch did not stop after the Start context was cancelled")
	}
}

func TestURLSourceRetriesSoonWhileNotReady(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	srv := newJWKSServer(t, setJSON(t, iss))
	srv.status.Store(http.StatusServiceUnavailable)
	opts := auth.SourceOptions{RefreshInterval: time.Hour, MinRefreshInterval: 10 * time.Millisecond}
	src := newURLSource(t, srv.URL, srv.caFile, opts)
	if err := src.Start(t.Context()); err == nil {
		t.Fatal("expected an error for a 503")
	}
	srv.status.Store(http.StatusOK)
	deadline := time.Now().Add(5 * time.Second)
	for !src.Ready() {
		if time.Now().After(deadline) {
			t.Fatal("source did not retry within MinRefreshInterval while not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !hasKey(t, src, iss.KeyID) {
		t.Fatal("key is missing after the retry")
	}
}
