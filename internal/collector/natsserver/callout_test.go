package natsserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/lablabs/cost-collector/internal/auth/authtest"
	"github.com/lablabs/cost-collector/internal/identity"
)

// logLines collects log lines in a race-free way.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

// add appends one log line.
func (l *logLines) add(prefix, args string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, prefix+" "+args)
}

// snapshot returns a copy of the log lines.
func (l *logLines) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// contains reports whether a log line contains s.
func (l *logLines) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

// calloutEnv is one embedded node with a running callout service.
type calloutEnv struct {
	e    *Embedded
	logs *logLines
	js   jetstream.JetStream // Collector JetStream context.
	iss  *authtest.Issuer    // Issuer of the tokens that the callout accepts by default.
}

// startCallout starts a node, runs RunCallout with a verifier of a test issuer and creates the stream "DATA".
func startCallout(t *testing.T) *calloutEnv {
	t.Helper()
	c := startCalloutWith(t, signedVerifier)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.js.CreateStream(ctx, jetstream.StreamConfig{Name: "DATA", Subjects: []string{"cost.agent.v1.data.>"}}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	return c
}

// signedVerifier returns the JWT verifier of iss.
func signedVerifier(t testing.TB, iss *authtest.Issuer, _ logr.Logger) identity.Verifier {
	t.Helper()
	return iss.Verifier(t)
}

// startCalloutWith starts a node and runs RunCallout with a verifier built by newVerifier from a new test issuer. It creates no stream.
func startCalloutWith(t *testing.T, newVerifier func(testing.TB, *authtest.Issuer, logr.Logger) identity.Verifier) *calloutEnv {
	t.Helper()
	iss := authtest.NewIssuer(t, "ES256")
	cfg := testConfig(t)
	e, err := Start(cfg, logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(e.Shutdown)
	issuer, err := ParseIssuerSeed(cfg.IssuerSeed, cfg.IssuerSeedFormat)
	if err != nil {
		t.Fatal(err)
	}

	logs := &logLines{}
	log := funcr.New(logs.add, funcr.Options{})
	co, err := e.ConnectCallout()
	if err != nil {
		t.Fatalf("ConnectCallout: %v", err)
	}
	t.Cleanup(co.Close)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunCallout(ctx, co, issuer, newVerifier(t, iss, log), log) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("RunCallout: %v", err)
		}
	})

	nc, err := e.ConnectCollector()
	if err != nil {
		t.Fatalf("ConnectCollector: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	return &calloutEnv{e: e, logs: logs, js: js, iss: iss}
}

// connectToken connects over TCP with a token and closes the connection at the end of the test.
func (c *calloutEnv) connectToken(t *testing.T, token string, opts ...nats.Option) (*nats.Conn, error) {
	t.Helper()
	opts = append([]nats.Option{nats.Token(token), nats.Timeout(5 * time.Second), nats.NoReconnect()}, opts...)
	nc, err := nats.Connect(c.e.ClientURL(), opts...)
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

// connectTenant connects like an agent: a signed token that is valid for one day and the inbox prefix _INBOX.<tenantID>.
func (c *calloutEnv) connectTenant(t *testing.T, tenantID string, opts ...nats.Option) *nats.Conn {
	t.Helper()
	tok := c.iss.AgentToken(t, tenantID, time.Now().Add(24*time.Hour))
	opts = append([]nats.Option{nats.CustomInboxPrefix("_INBOX." + tenantID)}, opts...)
	nc, err := c.connectToken(t, tok, opts...)
	if err != nil {
		t.Fatalf("connect with a signed token for %s: %v", tenantID, err)
	}
	return nc
}

// agentJS connects as tenant "acme" like an agent and returns a JetStream context.
func (c *calloutEnv) agentJS(t *testing.T) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(c.connectTenant(t, "acme"))
	if err != nil {
		t.Fatal(err)
	}
	return js
}

// streamMsgs returns the number of messages in stream "DATA".
func (c *calloutEnv) streamMsgs(t *testing.T) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := c.js.Stream(ctx, "DATA")
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Msgs
}

func TestCalloutAcceptsSignedToken(t *testing.T) {
	c := startCallout(t)
	js := c.agentJS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ack, err := js.Publish(ctx, "cost.agent.v1.data.acme", []byte("x"))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if ack.Stream != "DATA" {
		t.Errorf("ack stream = %q, want DATA", ack.Stream)
	}
	if !c.logs.contains("login accepted") || !c.logs.contains(`"tenantID"="acme"`) {
		t.Errorf("log has no \"login accepted\" with tenantID acme: %v", c.logs.snapshot())
	}
	if c.logs.contains(authtest.SubjectEmail) || c.logs.contains(`"sub"`) {
		t.Errorf("log contains the token subject: %v", c.logs.snapshot())
	}
}

func TestCalloutDeniesOtherTenant(t *testing.T) {
	c := startCallout(t)
	js := c.agentJS(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := js.Publish(ctx, "cost.agent.v1.data.other", []byte("x")); err == nil {
		t.Fatal("publish to another tenant: want error")
	}
	if n := c.streamMsgs(t); n != 0 {
		t.Fatalf("stream messages = %d, want 0", n)
	}
}

func TestCalloutRejectsBadToken(t *testing.T) {
	c := startCallout(t)
	badTenant := c.iss.AgentToken(t, "a.b", time.Now().Add(time.Hour))
	for _, tok := range []string{"not-a-jwt", badTenant} {
		_, err := c.connectToken(t, tok)
		if err == nil {
			t.Errorf("token %q: want connect error", tok)
			continue
		}
		if !strings.Contains(err.Error(), "Authorization Violation") {
			t.Errorf("token %q: error %v does not contain Authorization Violation", tok, err)
		}
	}
	if !c.logs.contains("login rejected") {
		t.Error("log has no \"login rejected\"")
	}
	if c.logs.contains("not-a-jwt") || c.logs.contains(badTenant) {
		t.Error("log contains a token")
	}
}

func TestCalloutExpiry(t *testing.T) {
	c := startCallout(t)
	tok := c.iss.AgentToken(t, "acme", time.Now().Add(2*time.Second))
	closed := make(chan struct{})
	if _, err := c.connectToken(t, tok, nats.ClosedHandler(func(*nats.Conn) { close(closed) })); err != nil {
		t.Fatalf("connect: %v", err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not close the connection after the token expired")
	}
}

func TestCalloutJetStreamAckWithoutJSAPI(t *testing.T) {
	c := startCallout(t)
	js := c.agentJS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The agent has no $JS.API permission, so a JetStream API call must fail.
	actx, acancel := context.WithTimeout(context.Background(), time.Second)
	defer acancel()
	if _, err := js.AccountInfo(actx); err == nil {
		t.Fatal("AccountInfo: want error, the agent must not have $JS.API permissions")
	}
	// A JetStream publish ack still comes back on the tenant inbox _INBOX.acme.
	if _, err := js.Publish(ctx, "cost.agent.v1.data.acme", []byte("x")); err != nil {
		t.Fatalf("Publish with only the callout permissions: %v", err)
	}
	if n := c.streamMsgs(t); n != 1 {
		t.Fatalf("stream messages = %d, want 1", n)
	}
}

func TestCalloutTenantCannotReadOtherInboxes(t *testing.T) {
	c := startCallout(t)
	denied := make(chan string, 4)
	evil := c.connectTenant(t, "evil", nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			denied <- err.Error()
		}
	}))
	got := make(chan *nats.Msg, 64)
	for _, subj := range []string{"_INBOX.evil.>", "_INBOX.>", "_INBOX_COLLECTOR.>"} {
		if _, err := evil.ChanSubscribe(subj, got); err != nil {
			t.Fatalf("subscribe %s: %v", subj, err)
		}
	}
	var errs []string
	for len(errs) < 2 {
		select {
		case msg := <-denied:
			errs = append(errs, msg)
		case <-time.After(3 * time.Second):
			t.Fatalf("want 2 subscription permission errors, got %q", errs)
		}
	}
	for _, want := range []string{`Subscription to "_INBOX.>"`, `Subscription to "_INBOX_COLLECTOR.>"`} {
		if !strings.Contains(strings.Join(errs, "\n"), want) {
			t.Errorf("no permission error for %s in %q", want, errs)
		}
	}
	if err := evil.Flush(); err != nil {
		t.Fatal(err)
	}

	// Tenant acme publishes, and the collector fetches the message.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.agentJS(t).Publish(ctx, "cost.agent.v1.data.acme", []byte("secret")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	cons, err := c.js.CreateConsumer(ctx, "DATA", jetstream.ConsumerConfig{AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		t.Fatalf("CreateConsumer: %v", err)
	}
	batch, err := cons.Fetch(1, jetstream.FetchMaxWait(2*time.Second))
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	n := 0
	for m := range batch.Messages() {
		n++
		_ = m.Ack()
	}
	if n != 1 {
		t.Fatalf("collector fetched %d messages, want 1", n)
	}

	select {
	case m := <-got:
		t.Fatalf("tenant evil received a message on %s: %q", m.Subject, m.Data)
	case <-time.After(500 * time.Millisecond):
	}
}

// blockingVerifier blocks on the token "slow" until ctx is done; it passes other tokens to next.
type blockingVerifier struct {
	next identity.Verifier
}

// Verify blocks for the token "slow" and delegates every other token.
func (b blockingVerifier) Verify(ctx context.Context, token string) (identity.Principal, error) {
	if token == "slow" {
		<-ctx.Done()
		return identity.Principal{}, ctx.Err()
	}
	return b.next.Verify(ctx, token)
}

func TestCalloutVerifyTimeout(t *testing.T) {
	c := startCalloutWith(t, func(t testing.TB, iss *authtest.Issuer, log logr.Logger) identity.Verifier {
		return blockingVerifier{next: signedVerifier(t, iss, log)}
	})
	start := time.Now()
	_, err := c.connectToken(t, "slow")
	if err == nil {
		t.Fatal("slow verifier: want connect error")
	}
	if !strings.Contains(err.Error(), "Authorization Violation") {
		t.Errorf("error %v does not contain Authorization Violation", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("rejection took %s", d)
	}
	if !c.logs.contains("login rejected") || !c.logs.contains("deadline exceeded") {
		t.Errorf("log has no \"login rejected\" with the timeout reason: %v", c.logs.snapshot())
	}
	// The handler is not stuck: the next login works.
	c.connectTenant(t, "acme")
}

// stubVerifier returns the tenant ID of the token from a fixed map, without checks.
type stubVerifier map[string]string

// Verify returns the tenant ID mapped to token.
func (s stubVerifier) Verify(_ context.Context, token string) (identity.Principal, error) {
	return identity.Principal{TenantID: s[token]}, nil
}

func TestCalloutRejectsUnsafeTenantFromVerifier(t *testing.T) {
	stub := stubVerifier{"wild": "acme.>", "star": "*", "space": "a b", "ctrl": "a\x00b", "good": "acme"}
	c := startCalloutWith(t, func(testing.TB, *authtest.Issuer, logr.Logger) identity.Verifier { return stub })
	for _, tok := range []string{"wild", "star", "space", "ctrl"} {
		_, err := c.connectToken(t, tok)
		if err == nil {
			t.Errorf("verifier tenant %q: want connect error", stub[tok])
			continue
		}
		if !strings.Contains(err.Error(), "Authorization Violation") {
			t.Errorf("verifier tenant %q: error %v does not contain Authorization Violation", stub[tok], err)
		}
	}
	if !c.logs.contains("login rejected") {
		t.Error("log has no \"login rejected\"")
	}
	if _, err := c.connectToken(t, "good"); err != nil {
		t.Fatalf("verifier tenant acme: %v", err)
	}
}

func TestUserJWTPermissions(t *testing.T) {
	issuer, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	userPub, err := user.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := userJWT(userPub, identity.Principal{TenantID: "t1"}, issuer)
	if err != nil {
		t.Fatal(err)
	}
	uc, err := jwt.DecodeUserClaims(signed)
	if err != nil {
		t.Fatal(err)
	}
	if got := []string(uc.Pub.Allow); !slices.Equal(got, []string{"cost.agent.v1.data.t1"}) {
		t.Errorf("Pub.Allow = %v, want [cost.agent.v1.data.t1]", got)
	}
	if got := []string(uc.Sub.Allow); !slices.Equal(got, []string{"_INBOX.t1.>"}) {
		t.Errorf("Sub.Allow = %v, want [_INBOX.t1.>]", got)
	}
}

func TestCalloutDeniesSubjectBelowTenant(t *testing.T) {
	c := startCallout(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := c.agentJS(t).Publish(ctx, "cost.agent.v1.data.acme.c1", []byte("x")); err == nil {
		t.Fatal("publish below the tenant subject: want error")
	}
}

func TestUserJWTExpiryFromPrincipal(t *testing.T) {
	issuer, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	userPub, err := user.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cases := map[string]struct {
		exp  time.Time
		want time.Time
	}{
		"earlier exp": {exp: now.Add(10 * time.Minute), want: now.Add(10 * time.Minute)},
		"zero exp":    {want: now.Add(time.Hour)},
		"later exp":   {exp: now.Add(5 * time.Hour), want: now.Add(time.Hour)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			signed, err := userJWT(userPub, identity.Principal{TenantID: "acme", ExpiresAt: tc.exp}, issuer)
			if err != nil {
				t.Fatal(err)
			}
			uc, err := jwt.DecodeUserClaims(signed)
			if err != nil {
				t.Fatal(err)
			}
			got := time.Unix(uc.Expires, 0)
			if d := got.Sub(tc.want); d < -time.Second || d > time.Second {
				t.Errorf("Expires = %s, want about %s", got, tc.want)
			}
		})
	}
}

// unavailableVerifier blocks until ctx is done and then reports an outage.
type unavailableVerifier struct{}

// Verify waits for ctx and returns an error that wraps identity.ErrUnavailable.
func (unavailableVerifier) Verify(ctx context.Context, _ string) (identity.Principal, error) {
	<-ctx.Done()
	return identity.Principal{}, fmt.Errorf("authorizer: %w", identity.ErrUnavailable)
}

func TestCalloutUnavailable(t *testing.T) {
	c := startCalloutWith(t, func(testing.TB, *authtest.Issuer, logr.Logger) identity.Verifier { return unavailableVerifier{} })
	start := time.Now()
	_, err := c.connectToken(t, "any")
	if err == nil || !strings.Contains(err.Error(), "Authorization Violation") {
		t.Fatalf("want Authorization Violation, got %v", err)
	}
	if d := time.Since(start); d > verifyTimeout+200*time.Millisecond+500*time.Millisecond {
		t.Errorf("rejection took %s", d)
	}
	if !c.logs.contains("login rejected") || !c.logs.contains("auth service unavailable") {
		t.Errorf("log: %v", c.logs.snapshot())
	}
}
