package natsserver

import (
	"context"
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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
}

// startCallout starts a node, runs RunCallout with the dev verifier and creates the stream "DATA".
func startCallout(t *testing.T) *calloutEnv {
	t.Helper()
	cfg := testConfig(t)
	e, err := Start(cfg, logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(e.Shutdown)
	issuer, err := ParseIssuerSeed(cfg.IssuerSeed)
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
	go func() { done <- RunCallout(ctx, co, issuer, identity.NewDevVerifier(log), log) }()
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
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	if _, err := js.CreateStream(sctx, jetstream.StreamConfig{Name: "DATA", Subjects: []string{"cost.agent.v1.data.>"}}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	return &calloutEnv{e: e, logs: logs, js: js}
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

// agentJS connects as tenant "acme" with a token that has no exp and returns a JetStream context.
func (c *calloutEnv) agentJS(t *testing.T) jetstream.JetStream {
	t.Helper()
	tok, err := identity.NewDevToken("acme", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	nc, err := c.connectToken(t, tok)
	if err != nil {
		t.Fatalf("connect with a dev token: %v", err)
	}
	js, err := jetstream.New(nc)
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

func TestCalloutAcceptsDevToken(t *testing.T) {
	c := startCallout(t)
	js := c.agentJS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ack, err := js.Publish(ctx, "cost.agent.v1.data.acme.c1", []byte("x"))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if ack.Stream != "DATA" {
		t.Errorf("ack stream = %q, want DATA", ack.Stream)
	}
	if !c.logs.contains("login accepted") || !c.logs.contains(`"tenantID"="acme"`) {
		t.Errorf("log has no \"login accepted\" with tenantID acme: %v", c.logs.lines)
	}
}

func TestCalloutDeniesOtherTenant(t *testing.T) {
	c := startCallout(t)
	js := c.agentJS(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := js.Publish(ctx, "cost.agent.v1.data.other.c1", []byte("x")); err == nil {
		t.Fatal("publish to another tenant: want error")
	}
	if n := c.streamMsgs(t); n != 0 {
		t.Fatalf("stream messages = %d, want 0", n)
	}
}

func TestCalloutRejectsBadToken(t *testing.T) {
	c := startCallout(t)
	enc := base64.RawURLEncoding
	badTenant := enc.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		enc.EncodeToString([]byte(`{"tenant_id":"a.b"}`)) + "."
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
	tok, err := identity.NewDevToken("acme", time.Now().Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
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
	// A JetStream publish ack still comes back on _INBOX.
	if _, err := js.Publish(ctx, "cost.agent.v1.data.acme.c1", []byte("x")); err != nil {
		t.Fatalf("Publish with only the callout permissions: %v", err)
	}
	if n := c.streamMsgs(t); n != 1 {
		t.Fatalf("stream messages = %d, want 1", n)
	}
}
