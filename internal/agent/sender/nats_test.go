package sender

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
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
	return startNATSCollectorWS(t, "")
}

// startNATSCollectorWS is startNATSCollector with a WebSocket listener on wsListen. Empty wsListen means no WebSocket listener.
func startNATSCollectorWS(t *testing.T, wsListen string) (*natsserver.Embedded, *logBuf) {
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
		StreamReplicas: 1, IssuerSeed: seed, WebsocketListen: wsListen,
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

func TestNATSSenderPublishesOverWebSocket(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	wsAddr := l.Addr().String()
	_ = l.Close()
	_, clogs := startNATSCollectorWS(t, wsAddr)
	s, err := NewNATSSender(NATSConfig{
		URL: "ws://" + wsAddr, Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1",
	}, logr.Discard())
	if err != nil {
		t.Fatalf("NewNATSSender: %v", err)
	}
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Send(ctx, example("ws1")); err != nil {
		t.Fatalf("Send over WebSocket: %v", err)
	}
	clogs.waitFor(t, `"received" "transport"="nats" "tenantID"="acme" "clusterID"="c1"`, 1)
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

// TestNATSSenderLostCollector checks that Send fails at once while the connection reconnects,
// and that Close is bounded.
func TestNATSSenderLostCollector(t *testing.T) {
	e, _ := startNATSCollector(t)
	slogs := &logBuf{}
	s, err := NewNATSSender(NATSConfig{
		URL: e.ClientURL(), Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1",
		CloseTimeout: 200 * time.Millisecond,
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
	if err := s.Send(context.Background(), example("m2")); err == nil || !strings.Contains(err.Error(), "not connected") {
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
}

// startStalledNATS starts a fake NATS server that accepts a connection, answers PING and never acks a publish.
func startStalledNATS(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.WriteString(c, `INFO {"server_id":"stalled","version":"2.12.0","headers":true,"max_payload":1048576,"proto":1}`+"\r\n")
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if strings.HasPrefix(line, "PING") {
						_, _ = io.WriteString(c, "PONG\r\n")
					}
				}
			}()
		}
	}()
	return "nats://" + ln.Addr().String()
}

// TestNATSSenderPublishTimeout checks that the publish timeout and the ctx deadline end a Send without an ack.
func TestNATSSenderPublishTimeout(t *testing.T) {
	s, err := NewNATSSender(NATSConfig{
		URL: startStalledNATS(t), Token: "x", TenantID: "acme", ClusterID: "c1",
		PublishTimeout: 200 * time.Millisecond, CloseTimeout: 200 * time.Millisecond,
	}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	start := time.Now()
	if err := s.Send(context.Background(), example("m1")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send = %v, want DeadlineExceeded from the publish timeout", err)
	}
	if d := time.Since(start); d < 150*time.Millisecond || d > 2*time.Second {
		t.Fatalf("Send took %s, want about 200ms", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	if err := s.Send(ctx, example("m2")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send with a ctx deadline = %v, want DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 150*time.Millisecond {
		t.Fatalf("Send took %s, want about the 50ms ctx deadline", d)
	}
}

func TestNATSConstantsMatchCollector(t *testing.T) {
	if NATSHeaderClusterName != natsserver.HeaderClusterName {
		t.Fatalf("NATSHeaderClusterName = %q, want %q", NATSHeaderClusterName, natsserver.HeaderClusterName)
	}
}

// TestNATSSenderKeepsRetryingAfterAuthErrors checks that repeated auth errors do not close the connection,
// and that a later sender with a valid token works.
func TestNATSSenderKeepsRetryingAfterAuthErrors(t *testing.T) {
	e, clogs := startNATSCollector(t)
	blogs := &logBuf{}
	bad, err := NewNATSSender(NATSConfig{
		URL: e.ClientURL(), Token: "garbage", TenantID: "acme", ClusterID: "c1",
		ReconnectWait: 10 * time.Millisecond, MaxReconnectWait: 20 * time.Millisecond,
	}, blogs.logger())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bad.Close() }()
	if err := bad.Send(context.Background(), example("b1")); err == nil {
		t.Fatal("Send with a bad token: want error")
	}
	blogs.waitFor(t, "Authorization Violation", 4)
	ns := bad.(*natsSender)
	ns.mu.Lock()
	closed := ns.nc.IsClosed()
	ns.mu.Unlock()
	if closed {
		t.Fatalf("connection closed after auth errors, want reconnecting: %v", blogs.lines)
	}
	if err := bad.Send(context.Background(), example("b2")); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("Send while reconnecting = %v, want a not connected error", err)
	}
	if blogs.count("closed for good") != 0 {
		t.Fatalf("closed log before Close: %v", blogs.lines)
	}

	good, err := NewNATSSender(NATSConfig{URL: e.ClientURL(), Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1"}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = good.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := good.Send(ctx, example("g1")); err != nil {
		t.Fatalf("Send with a valid token: %v", err)
	}
	clogs.waitFor(t, `"id"="g1"`, 1)
}

// TestNATSSenderLogsUnexpectedClose checks the error log when the connection closes without Close.
func TestNATSSenderLogsUnexpectedClose(t *testing.T) {
	e, _ := startNATSCollector(t)
	slogs := &logBuf{}
	s, err := NewNATSSender(NATSConfig{URL: e.ClientURL(), Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1"}, slogs.logger())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Send(context.Background(), example("m1")); err != nil {
		t.Fatal(err)
	}
	ns := s.(*natsSender)
	ns.mu.Lock()
	ns.nc.Close()
	ns.mu.Unlock()
	slogs.waitFor(t, "closed for good", 1)
	if err := s.Send(context.Background(), example("m2")); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Send after close = %v, want a closed error", err)
	}
}

// TestNATSSenderConnectsLazily checks that NewNATSSender does not connect and that Close works without a connection.
func TestNATSSenderConnectsLazily(t *testing.T) {
	e, _ := startNATSCollector(t)
	slogs := &logBuf{}
	s, err := NewNATSSender(NATSConfig{URL: e.ClientURL(), Token: devToken(t, "acme"), TenantID: "acme", ClusterID: "c1"}, slogs.logger())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if n := slogs.count("connected to NATS"); n != 0 {
		t.Fatalf("connect lines before Send = %d, want 0", n)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close without a connection: %v", err)
	}
	if err := s.Send(context.Background(), example("m1")); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Send after Close = %v, want a closed error", err)
	}
}

func TestRedactURL(t *testing.T) {
	tests := map[string]string{
		"nats://user:secret@nats:4222":  "nats://nats:4222",
		"nats://tok@nats:4222":          "nats://nats:4222",
		"wss://nats.example.com:443":    "wss://nats.example.com:443",
		"nats://a:4222,nats://b:4222":   "nats://a:4222,nats://b:4222",
		"nats://u:p@a:1,nats://u:p@b:2": "nats://a:1,nats://b:2",
		"%zz":                           "<invalid URL>",
		"user:secret@nats:4222":         "<invalid URL>",
		"secret@nats:4222":              "<invalid URL>",
		"nats://a:1,user:secret@b:2":    "<invalid URL>",
	}
	for in, want := range tests {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}
