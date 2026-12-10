package natsserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	"github.com/lablabs/cost-collector/internal/collector/store"
	"github.com/lablabs/cost-collector/internal/report"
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
	c := startCalloutWith(t, signedVerifier)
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
	c := startCalloutWith(t, signedVerifier)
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
	c := startCalloutWith(t, signedVerifier)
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
	return startConsumeWith(t, store.Nop{})
}

// fakeWriter records the batches it gets. It fails the first fails writes.
type fakeWriter struct {
	mu      sync.Mutex
	batches []store.Batch
	fails   int
	calls   int
}

func (f *fakeWriter) Write(_ context.Context, b store.Batch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.fails {
		return errors.New("store down")
	}
	f.batches = append(f.batches, b)
	return nil
}

func (f *fakeWriter) got() []store.Batch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.batches)
}

// startConsumeWith is startConsume with a given store writer.
func startConsumeWith(t *testing.T, w store.Writer) *consumeEnv {
	t.Helper()
	c := startCalloutWith(t, signedVerifier)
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
	go func() { done <- Consume(ctx, cons, log, w) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Consume: %v", err)
		}
	})
	return &consumeEnv{calloutEnv: c, clogs: clogs}
}

// testReport returns a valid report with two Pods and one Node. n sets computed_at, so the report ID.
func testReport(n int) *costv1.ReportRequest {
	ws := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	return &costv1.ReportRequest{
		ClusterId:    "c1",
		ClusterName:  "prod",
		WindowStart:  timestamppb.New(ws),
		WindowEnd:    timestamppb.New(ws.Add(15 * time.Minute)),
		ObservedFrom: timestamppb.New(ws),
		ObservedTo:   timestamppb.New(ws.Add(15 * time.Minute)),
		ComputedAt:   timestamppb.New(ws.Add(15*time.Minute + time.Duration(n)*time.Second)),
		ChunkCount:   1,
		Pods:         []*costv1.PodUsage{{RunSeconds: 60}, {RunSeconds: 900}},
		Nodes:        []*costv1.NodeUsage{{RunSeconds: 900}},
	}
}

// encode returns the protobuf encoding of r.
func encode(t *testing.T, r *costv1.ReportRequest) []byte {
	t.Helper()
	b, err := proto.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// payload returns an encoded valid report. n sets computed_at.
func payload(t *testing.T, n int) []byte {
	t.Helper()
	return encode(t, testReport(n))
}

// publish publishes data to cost.agent.v1.data.acme with a message ID, like an agent.
func (c *consumeEnv) publish(t *testing.T, js jetstream.JetStream, msgID string, data []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := nats.NewMsg("cost.agent.v1.data.acme")
	m.Data = data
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

// waitNoPending waits until the consumer has acknowledged or terminated all messages.
func (c *consumeEnv) waitNoPending(t *testing.T) {
	t.Helper()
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
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending = %d, ack pending = %d, want 0", info.NumPending, info.NumAckPending)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestConsumeReport(t *testing.T) {
	c := startConsume(t)
	c.publish(t, c.agentJS(t), "c1-r1", payload(t, 1))
	c.waitLog(t, `"received"`, `"transport"="nats"`, `"tenantID"="acme"`, `"clusterID"="c1"`,
		`"clusterName"="prod"`, `"id"="c1-r1"`, `"windowStart"=`, `"chunk"="1/1"`, `"pods"=2`, `"nodes"=1`, `"namespaces"=0`)
	c.waitNoPending(t)
}

func TestConsumeInvalidReport(t *testing.T) {
	c := startConsume(t)
	r := testReport(1)
	r.ChunkCount = 0
	c.publish(t, c.agentJS(t), "bad", encode(t, r))
	c.waitLog(t, `"dropped"`, "chunk_count")
	c.waitNoPending(t)
	if n := c.countLog(`"received"`); n != 0 {
		t.Fatalf("received lines = %d, want 0", n)
	}
}

func TestConsumeTermsBadPayload(t *testing.T) {
	c := startConsume(t)
	c.publish(t, c.agentJS(t), "bad", []byte("x"))
	c.waitLog(t, `"dropped"`, `"reason"=`)
	c.waitNoPending(t)
}

func TestConsumeDropsMessageWithoutMsgID(t *testing.T) {
	c := startConsume(t)
	c.publish(t, c.agentJS(t), "", payload(t, 1))
	c.waitLog(t, `"dropped"`, "Nats-Msg-Id")
	if n := c.countLog(`"received"`); n != 0 {
		t.Fatalf("received lines = %d, want 0", n)
	}
}

func TestConsumeDropsEmptyReport(t *testing.T) {
	c := startConsume(t)
	c.publish(t, c.agentJS(t), "empty", encode(t, &costv1.ReportRequest{}))
	c.waitLog(t, `"dropped"`, "window_start")
	if n := c.countLog(`"received"`); n != 0 {
		t.Fatalf("received lines = %d, want 0", n)
	}
}

func TestConsumeDropsOtherSubject(t *testing.T) {
	c := startConsume(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := nats.NewMsg("cost.agent.v1.other.acme")
	m.Data = payload(t, 1)
	m.Header.Set(jetstream.MsgIDHeader, "o1")
	if _, err := c.js.PublishMsg(ctx, m); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	c.waitLog(t, `"dropped"`, `"subject"="cost.agent.v1.other.acme"`)
}

func TestConsumeDedup(t *testing.T) {
	c := startConsume(t)
	js := c.agentJS(t)
	c.publish(t, js, "same", payload(t, 1))
	c.publish(t, js, "same", payload(t, 1))
	c.publish(t, js, "last", payload(t, 2))
	c.waitLog(t, `"received"`, `"id"="last"`)
	if n := c.countLog(`"received"`, `"id"="same"`); n != 1 {
		t.Fatalf("received lines for same = %d, want 1", n)
	}
}

// TestConsumeDropsForgedAck checks the reply-subject attack: tenant evil sets the reply subject of its
// publish to the data subject of tenant acme, so JetStream stores its PubAck there with no headers.
func TestConsumeDropsForgedAck(t *testing.T) {
	c := startConsume(t)
	evil := c.connectTenant(t, "evil")
	m := nats.NewMsg("cost.agent.v1.data.evil")
	m.Reply = "cost.agent.v1.data.acme"
	m.Data = payload(t, 1)
	m.Header.Set(jetstream.MsgIDHeader, "e1")
	if err := evil.PublishMsg(m); err != nil {
		t.Fatal(err)
	}
	if err := evil.Flush(); err != nil {
		t.Fatal(err)
	}
	c.waitLog(t, `"received"`, `"tenantID"="evil"`)
	c.waitLog(t, `"dropped"`, `"subject"="cost.agent.v1.data.acme"`)
	// The stream holds the ack as a second message. Wait until the consumer has handled both.
	time.Sleep(200 * time.Millisecond)
	if n := c.countLog(`"received"`, `"tenantID"="acme"`); n != 0 {
		t.Fatalf("received lines for acme = %d, want 0: %v", n, c.clogs.snapshot())
	}
}

func TestParseDataSubject(t *testing.T) {
	tests := []struct {
		subject, tenant string
		ok              bool
	}{
		{"cost.agent.v1.data.t1", "t1", true},
		{"cost.agent.v1.data.t1.c1", "", false},
		{"cost.agent.v1.data.", "", false},
		{"cost.agent.v1.data", "", false},
		{"cost.agent.v1.other.t1", "", false},
		{"cost.agent.v2.data.t1", "", false},
		{"cost.agent.v1.data.*", "", false},
	}
	for _, tt := range tests {
		tenant, err := parseDataSubject(tt.subject)
		if (err == nil) != tt.ok || tenant != tt.tenant {
			t.Errorf("%s: got %q %v", tt.subject, tenant, err)
		}
	}
}

func TestDecodeMsgMissingClusterID(t *testing.T) {
	r := testReport(1)
	r.ClusterId = ""
	m := &fakeMsg{subject: "cost.agent.v1.data.t1", hdr: nats.Header{}, data: encode(t, r)}
	m.hdr.Set(jetstream.MsgIDHeader, "x")
	_, _, err := decodeMsg(m)
	if err == nil || !strings.Contains(err.Error(), "invalid report") || !strings.Contains(err.Error(), "cluster_id") {
		t.Fatalf("decodeMsg error = %v, want invalid report with cluster_id", err)
	}
}

func TestConsume_Writes(t *testing.T) {
	w := &fakeWriter{}
	c := startConsumeWith(t, w)
	c.publish(t, c.agentJS(t), "c1-r1", payload(t, 1))
	c.waitNoPending(t)
	bs := w.got()
	if len(bs) != 1 {
		t.Fatalf("batches = %d, want 1", len(bs))
	}
	b := bs[0]
	if b.Identity.TenantID != "acme" || b.Identity.ClusterID != "c1" || b.Identity.ClusterName != "prod" ||
		b.ReportID != report.ID("c1", b.Report) || b.ReportID == "c1-r1" || b.Transport != "nats" || b.ReceivedAt.IsZero() || b.Report == nil {
		t.Errorf("batch = %+v", b)
	}
	c.waitLog(t, `"received"`)
}

func TestConsume_WriteError(t *testing.T) {
	old := nakDelay
	nakDelay = 50 * time.Millisecond
	t.Cleanup(func() { nakDelay = old })
	w := &fakeWriter{fails: 1}
	c := startConsumeWith(t, w)
	c.publish(t, c.agentJS(t), "c1-r1", payload(t, 1))
	c.waitLog(t, `"store failed"`, `"transport"="nats"`, `"tenantID"="acme"`, `"clusterID"="c1"`, `"id"="c1-r1"`, "store down")
	c.waitNoPending(t)
	if n := len(w.got()); n != 1 {
		t.Fatalf("batches = %d, want 1 after the retry", n)
	}
	if n := c.countLog(`"received"`); n != 1 {
		t.Errorf("received lines = %d, want 1", n)
	}
}

// fakeMsg is a jetstream.Msg that records NakWithDelay.
type fakeMsg struct {
	jetstream.Msg
	subject string
	hdr     nats.Header
	data    []byte
	nak     time.Duration
	naked   bool
}

func (m *fakeMsg) Subject() string      { return m.subject }
func (m *fakeMsg) Headers() nats.Header { return m.hdr }
func (m *fakeMsg) Data() []byte         { return m.data }
func (m *fakeMsg) NakWithDelay(d time.Duration) error {
	m.nak, m.naked = d, true
	return nil
}

func TestHandleMsg_WriteErrorAtShutdown(t *testing.T) {
	logs := &logLines{}
	log := funcr.New(logs.add, funcr.Options{})
	m := &fakeMsg{subject: "cost.agent.v1.data.acme", hdr: nats.Header{}, data: payload(t, 1)}
	m.hdr.Set(jetstream.MsgIDHeader, "c1-r1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	handleMsg(ctx, m, log, &fakeWriter{fails: 1})
	if !m.naked || m.nak != nakDelay {
		t.Errorf("naked = %v, delay = %v, want NakWithDelay(%v)", m.naked, m.nak, nakDelay)
	}
	for _, l := range logs.snapshot() {
		if strings.Contains(l, "store failed") {
			t.Errorf("shutdown logged an error: %s", l)
		}
	}
}
