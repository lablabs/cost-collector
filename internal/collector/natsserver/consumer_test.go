package natsserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// streamInfo returns the config and state of the ingest stream.
func streamInfo(t *testing.T, js jetstream.JetStream) *jetstream.StreamInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, StreamName)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	return info
}

func TestEnsureStreamIdempotent(t *testing.T) {
	c := startCalloutWith(t, identity.NewDevVerifier)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := range 2 {
		if _, err := EnsureStream(ctx, c.js, 1); err != nil {
			t.Fatalf("EnsureStream call %d: %v", i+1, err)
		}
	}
	names := c.js.StreamNames(ctx)
	var got []string
	for n := range names.Name() {
		got = append(got, n)
	}
	if names.Err() != nil {
		t.Fatal(names.Err())
	}
	if !slices.Equal(got, []string{StreamName}) {
		t.Fatalf("streams = %v, want [%s]", got, StreamName)
	}
	cfg := streamInfo(t, c.js).Config
	if !slices.Equal(cfg.Subjects, []string{"cost.agent.v1.>"}) || cfg.Storage != jetstream.FileStorage ||
		cfg.Replicas != 1 || cfg.Duplicates != 2*time.Minute {
		t.Errorf("config = subjects %v storage %v replicas %d duplicates %s", cfg.Subjects, cfg.Storage, cfg.Replicas, cfg.Duplicates)
	}
	if cfg.Retention != jetstream.WorkQueuePolicy || cfg.MaxAge != 72*time.Hour || cfg.MaxBytes != 512<<20 ||
		cfg.Discard != jetstream.DiscardOld {
		t.Errorf("limits = retention %v max age %s max bytes %d discard %v", cfg.Retention, cfg.MaxAge, cfg.MaxBytes, cfg.Discard)
	}
	// Tenants must not purge, delete, roll up, set TTLs or schedule messages.
	if !cfg.DenyDelete || !cfg.DenyPurge || cfg.AllowRollup || cfg.AllowMsgTTL || cfg.AllowMsgSchedules {
		t.Errorf("config = DenyDelete %v DenyPurge %v AllowRollup %v AllowMsgTTL %v AllowMsgSchedules %v",
			cfg.DenyDelete, cfg.DenyPurge, cfg.AllowRollup, cfg.AllowMsgTTL, cfg.AllowMsgSchedules)
	}
}

func TestEnsureStreamUpdatesSubjects(t *testing.T) {
	c := startCalloutWith(t, identity.NewDevVerifier)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.js.CreateStream(ctx, jetstream.StreamConfig{Name: StreamName, Subjects: []string{"cost.old.>"},
		Retention: jetstream.WorkQueuePolicy}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	if _, err := EnsureStream(ctx, c.js, 1); err != nil {
		t.Fatalf("EnsureStream: %v", err)
	}
	if got := streamInfo(t, c.js).Config.Subjects; !slices.Equal(got, []string{"cost.agent.v1.>"}) {
		t.Fatalf("subjects = %v, want [cost.agent.v1.>]", got)
	}
}

func TestEnsureStreamRejectsRetentionChange(t *testing.T) {
	c := startCalloutWith(t, identity.NewDevVerifier)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.js.CreateStream(ctx, jetstream.StreamConfig{Name: StreamName, Subjects: []string{"cost.agent.v1.>"}}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	_, err := EnsureStream(ctx, c.js, 1)
	if err == nil || !strings.Contains(err.Error(), StreamName) || !strings.Contains(err.Error(), "delete") {
		t.Fatalf("error = %v, want a retention error that names %s and says to delete it", err, StreamName)
	}
}

func TestRetryUntilOK(t *testing.T) {
	logs := &logLines{}
	var calls atomic.Int32
	err := retry(context.Background(), time.Millisecond, funcr.New(logs.add, funcr.Options{}), func() error {
		if calls.Add(1) < 3 {
			return errors.New("no meta leader")
		}
		return nil
	})
	if err != nil || calls.Load() != 3 {
		t.Fatalf("err = %v, calls = %d, want nil and 3", err, calls.Load())
	}
	if !logs.contains("waiting for JetStream") || !logs.contains("no meta leader") {
		t.Errorf("log has no \"waiting for JetStream\" with the error: %v", logs.snapshot())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := retry(ctx, time.Millisecond, funcr.New(logs.add, funcr.Options{}), func() error { return errors.New("down") }); err == nil {
		t.Fatal("canceled ctx: want error")
	}

	calls.Store(0)
	err = retry(context.Background(), time.Millisecond, logr.Discard(), func() error {
		calls.Add(1)
		return fmt.Errorf("wrapped: %w", ErrStreamRetention)
	})
	if !errors.Is(err, ErrStreamRetention) || calls.Load() != 1 {
		t.Fatalf("err = %v, calls = %d, want ErrStreamRetention after 1 call", err, calls.Load())
	}
}

// consumeEnv is a node with a callout service, the ingest stream and a running consumer.
type consumeEnv struct {
	*calloutEnv
	clogs *logLines // Consumer log.
}

// startConsume starts a node with a callout service, creates the ingest stream and runs Consume.
func startConsume(t *testing.T) *consumeEnv {
	t.Helper()
	c := startCalloutWith(t, identity.NewDevVerifier)
	ctx, cancel := context.WithCancel(context.Background())
	sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
	defer scancel()
	s, err := EnsureStream(sctx, c.js, 1)
	if err != nil {
		cancel()
		t.Fatalf("EnsureStream: %v", err)
	}
	clogs := &logLines{}
	log := funcr.New(clogs.add, funcr.Options{})
	cons, err := EnsureConsumer(sctx, s, time.Millisecond, log)
	if err != nil {
		cancel()
		t.Fatalf("EnsureConsumer: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- Consume(ctx, cons, log) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Consume: %v", err)
		}
	})
	return &consumeEnv{calloutEnv: c, clogs: clogs}
}

// payload returns an encoded SendRequest with an ExampleMessage.
func payload(t *testing.T, id, text string) []byte {
	t.Helper()
	b, err := proto.Marshal(&costv1.SendRequest{Body: &costv1.SendRequest_Example{Example: &costv1.ExampleMessage{
		Id: id, Text: text, SentAt: timestamppb.Now(),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// publish publishes data to cost.agent.v1.data.acme.c1 with a message ID and a cluster name, like an agent.
func (c *consumeEnv) publish(t *testing.T, js jetstream.JetStream, msgID string, data []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := nats.NewMsg("cost.agent.v1.data.acme.c1")
	m.Data = data
	m.Header.Set(HeaderClusterName, "prod")
	if msgID != "" {
		m.Header.Set(jetstream.MsgIDHeader, msgID)
	}
	if _, err := js.PublishMsg(ctx, m); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

// waitLog waits until the consumer log has a line with all parts.
func (c *consumeEnv) waitLog(t *testing.T, parts ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c.countLog(parts...) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no log line with %q: %v", parts, c.clogs.snapshot())
}

// countLog returns the number of consumer log lines that contain all parts.
func (c *consumeEnv) countLog(parts ...string) int {
	n := 0
	for _, l := range c.clogs.snapshot() {
		match := true
		for _, p := range parts {
			match = match && strings.Contains(l, p)
		}
		if match {
			n++
		}
	}
	return n
}

func TestConsumeLogsMessage(t *testing.T) {
	c := startConsume(t)
	c.publish(t, c.agentJS(t), "m1", payload(t, "m1", "hi"))
	c.waitLog(t, `"received"`, `"transport"="nats"`, `"tenantID"="acme"`, `"clusterID"="c1"`,
		`"clusterName"="prod"`, `"id"="m1"`, `"text"="hi"`, `"sentAt"=`)
}

func TestConsumeTermsBadPayload(t *testing.T) {
	c := startConsume(t)
	c.publish(t, c.agentJS(t), "bad", []byte("x"))
	c.waitLog(t, `"dropped"`, `"reason"=`)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cons, err := c.js.Consumer(ctx, StreamName, ConsumerName)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := cons.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.NumPending == 0 && info.NumAckPending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending = %d, ack pending = %d, want 0", info.NumPending, info.NumAckPending)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestConsumeDropsMessageWithoutMsgID(t *testing.T) {
	c := startConsume(t)
	c.publish(t, c.agentJS(t), "", payload(t, "m1", "hi"))
	c.waitLog(t, `"dropped"`, "Nats-Msg-Id")
	if n := c.countLog(`"received"`); n != 0 {
		t.Fatalf("received lines = %d, want 0", n)
	}
}

func TestConsumeDropsMessageWithoutBody(t *testing.T) {
	c := startConsume(t)
	b, err := proto.Marshal(&costv1.SendRequest{})
	if err != nil {
		t.Fatal(err)
	}
	c.publish(t, c.agentJS(t), "empty", b)
	c.waitLog(t, `"dropped"`, "no body")
	if n := c.countLog(`"received"`); n != 0 {
		t.Fatalf("received lines = %d, want 0", n)
	}
}

func TestConsumeDropsOtherSubject(t *testing.T) {
	c := startConsume(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := nats.NewMsg("cost.agent.v1.other.acme.c1")
	m.Data = payload(t, "o1", "other")
	m.Header.Set(jetstream.MsgIDHeader, "o1")
	if _, err := c.js.PublishMsg(ctx, m); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	c.waitLog(t, `"dropped"`, `"subject"="cost.agent.v1.other.acme.c1"`)
}

func TestConsumeDedup(t *testing.T) {
	c := startConsume(t)
	js := c.agentJS(t)
	c.publish(t, js, "same", payload(t, "m1", "hi"))
	c.publish(t, js, "same", payload(t, "m1", "hi"))
	c.publish(t, js, "last", payload(t, "m2", "end"))
	c.waitLog(t, `"received"`, `"id"="m2"`)
	if n := c.countLog(`"received"`, `"id"="m1"`); n != 1 {
		t.Fatalf("received lines for m1 = %d, want 1", n)
	}
}

// TestConsumeDropsForgedAck checks the reply-subject attack: tenant evil sets the reply subject of its
// publish to the data subject of tenant acme, so JetStream stores its PubAck there with no headers.
func TestConsumeDropsForgedAck(t *testing.T) {
	c := startConsume(t)
	evil := c.connectTenant(t, "evil")
	m := nats.NewMsg("cost.agent.v1.data.evil.c1")
	m.Reply = "cost.agent.v1.data.acme.c1"
	m.Data = payload(t, "e1", "evil")
	m.Header.Set(jetstream.MsgIDHeader, "e1")
	if err := evil.PublishMsg(m); err != nil {
		t.Fatal(err)
	}
	if err := evil.Flush(); err != nil {
		t.Fatal(err)
	}
	c.waitLog(t, `"received"`, `"tenantID"="evil"`)
	c.waitLog(t, `"dropped"`, `"subject"="cost.agent.v1.data.acme.c1"`)
	// The stream holds the ack as a second message. Wait until the consumer has handled both.
	time.Sleep(200 * time.Millisecond)
	if n := c.countLog(`"received"`, `"tenantID"="acme"`); n != 0 {
		t.Fatalf("received lines for acme = %d, want 0: %v", n, c.clogs.snapshot())
	}
}

func TestParseDataSubject(t *testing.T) {
	tests := []struct {
		subject, tenant, cluster string
		ok                       bool
	}{
		{"cost.agent.v1.data.acme.c1", "acme", "c1", true},
		{"cost.agent.v1.data.acme", "", "", false},
		{"cost.agent.v1.data.acme.c1.x", "", "", false},
		{"cost.agent.v1.other.acme.c1", "", "", false},
		{"cost.agent.v2.data.acme.c1", "", "", false},
	}
	for _, tt := range tests {
		tenant, cluster, err := parseDataSubject(tt.subject)
		if (err == nil) != tt.ok || tenant != tt.tenant || cluster != tt.cluster {
			t.Errorf("%s: got %q %q %v", tt.subject, tenant, cluster, err)
		}
	}
}
