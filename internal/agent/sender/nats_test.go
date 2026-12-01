package sender

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/collector/natsserver"
	"github.com/lablabs/cost-collector/internal/identity"
)

// startNATSCollector starts an embedded collector node with the dev callout, the ingest stream and a consumer.
// The consumer logs go to the returned buffer.
func startNATSCollector(t *testing.T) (*natsserver.Embedded, *logBuf) {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}
	e, err := natsserver.Start(natsserver.Config{
		ServerName: "test-0", ClientListen: "127.0.0.1:-1", StoreDir: t.TempDir(),
		StreamReplicas: 1, IssuerSeed: seed,
	}, logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(e.Shutdown)
	issuer, err := natsserver.ParseIssuerSeed(seed)
	if err != nil {
		t.Fatal(err)
	}
	co, err := e.ConnectCallout()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(co.Close)
	nc, err := e.ConnectCollector()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}

	logs := &logBuf{}
	log := logs.logger()
	ctx, cancel := context.WithCancel(context.Background())
	calloutDone := make(chan error, 1)
	go func() {
		calloutDone <- natsserver.RunCallout(ctx, co, issuer, identity.NewDevVerifier(logr.Discard()), logr.Discard())
	}()
	sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
	defer scancel()
	s, err := natsserver.EnsureStream(sctx, js, 1)
	if err != nil {
		cancel()
		t.Fatalf("EnsureStream: %v", err)
	}
	cons, err := natsserver.EnsureConsumer(sctx, s, time.Millisecond, logr.Discard())
	if err != nil {
		cancel()
		t.Fatalf("EnsureConsumer: %v", err)
	}
	consumeDone := make(chan error, 1)
	go func() { consumeDone <- natsserver.Consume(ctx, cons, log) }()
	t.Cleanup(func() {
		cancel()
		for _, ch := range []chan error{calloutDone, consumeDone} {
			if err := <-ch; err != nil {
				t.Error(err)
			}
		}
	})
	return e, logs
}

// devToken returns a dev JWT for tenantID.
func devToken(t *testing.T, tenantID string) string {
	t.Helper()
	tok, err := identity.NewDevToken(tenantID, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// example returns an example message with id.
func example(id string) *costv1.ExampleMessage {
	return &costv1.ExampleMessage{Id: id, Text: "hi", SentAt: timestamppb.Now()}
}

func TestNATSSenderPublishes(t *testing.T) {
	e, clogs := startNATSCollector(t)
	slogs := &logBuf{}
	s, err := NewNATSSender(NATSConfig{
		URL: e.ClientURL(), Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1", ClusterName: "prod",
	}, slogs.logger())
	if err != nil {
		t.Fatalf("NewNATSSender: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, id := range []string{"m1", "m1", "m2"} {
		if err := s.Send(ctx, example(id)); err != nil {
			t.Fatalf("Send %s: %v", id, err)
		}
	}
	clogs.waitFor(t, `"id"="m2"`, 1)
	want := `"received" "transport"="nats" "tenantID"="acme" "clusterID"="c1" "clusterName"="prod" "id"="m1"`
	if n := clogs.count(want); n != 1 {
		t.Fatalf("lines with %s = %d, want 1 (dedup by Nats-Msg-Id): %v", want, n, clogs.lines)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if slogs.count(devToken(t, "acme")) != 0 {
		t.Fatal("sender log contains the token")
	}
	if slogs.count("connected to NATS") != 1 {
		t.Fatalf("sender log has no connect line: %v", slogs.lines)
	}
}

func TestNATSSenderNoClusterNameHeader(t *testing.T) {
	e, clogs := startNATSCollector(t)
	s, err := NewNATSSender(NATSConfig{URL: e.ClientURL(), Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1"}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Send(ctx, example("m1")); err != nil {
		t.Fatal(err)
	}
	clogs.waitFor(t, `"clusterName"="" "id"="m1"`, 1)
}

func TestNATSSenderValidatesConfig(t *testing.T) {
	ok := NATSConfig{URL: "nats://127.0.0.1:1", Token: "x", TenantID: "acme", ClusterID: "c1"}
	tests := []struct {
		name    string
		mutate  func(c *NATSConfig)
		wantErr string
	}{
		{"no url", func(c *NATSConfig) { c.URL = "" }, "URL"},
		{"no token", func(c *NATSConfig) { c.Token = "" }, "token"},
		{"tenant with dot", func(c *NATSConfig) { c.TenantID = "a.b" }, "tenant_id"},
		{"no cluster", func(c *NATSConfig) { c.ClusterID = "" }, "cluster_id"},
		{"missing CA file", func(c *NATSConfig) { c.CAFile = filepath.Join(t.TempDir(), "none.pem") }, "CA file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := ok
			tt.mutate(&c)
			s, err := NewNATSSender(c, logr.Discard())
			if err == nil {
				_ = s.Close()
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("NewNATSSender() = %v, want error that contains %q", err, tt.wantErr)
			}
		})
	}
}

// TestNATSSenderDownCollector checks that the sender starts without a server, that Send fails at once
// before the first connect, and that Close returns at once.
func TestNATSSenderDownCollector(t *testing.T) {
	s, err := NewNATSSender(NATSConfig{URL: "nats://127.0.0.1:1", Token: "x", TenantID: "acme", ClusterID: "c1"}, logr.Discard())
	if err != nil {
		t.Fatalf("NewNATSSender: %v", err)
	}
	start := time.Now()
	if err := s.Send(context.Background(), example("m1")); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("Send without a server = %v, want a not connected error", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Send took %s", d)
	}
	start = time.Now()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Close took %s", d)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestNATSSenderLostCollector checks that the publish timeout and the ctx deadline end a Send
// while the connection reconnects, and that Close is bounded.
func TestNATSSenderLostCollector(t *testing.T) {
	e, _ := startNATSCollector(t)
	slogs := &logBuf{}
	s, err := NewNATSSender(NATSConfig{
		URL: e.ClientURL(), Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1",
		PublishTimeout: 200 * time.Millisecond, CloseTimeout: 200 * time.Millisecond,
	}, slogs.logger())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), example("m1")); err != nil {
		t.Fatalf("Send: %v", err)
	}
	e.Shutdown()
	slogs.waitFor(t, "disconnected from NATS", 1)

	start := time.Now()
	if err := s.Send(context.Background(), example("m2")); err == nil {
		t.Fatal("Send without a server: want error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Send took %s, want about the publish timeout", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.Send(ctx, example("m3")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send with a ctx deadline = %v, want DeadlineExceeded", err)
	}
	start = time.Now()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Close took %s", d)
	}
}

func TestNATSConstantsMatchCollector(t *testing.T) {
	if NATSHeaderClusterName != natsserver.HeaderClusterName {
		t.Fatalf("NATSHeaderClusterName = %q, want %q", NATSHeaderClusterName, natsserver.HeaderClusterName)
	}
}
