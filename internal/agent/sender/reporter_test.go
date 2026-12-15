package sender

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"google.golang.org/protobuf/proto"
	testingclock "k8s.io/utils/clock/testing"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/agent/ledger"
	"github.com/lablabs/cost-collector/internal/report"
)

var errSend = errors.New("send failed")

// fakeReportSender records each Send attempt and the acked chunks, decoded.
type fakeReportSender struct {
	mu       sync.Mutex
	attempts []*costv1.ReportRequest
	acked    []*costv1.ReportRequest
	failN    int                                 // fail the next failN attempts
	failAll  bool                                // fail every attempt
	block    bool                                // block until ctx is done
	errFor   func(r *costv1.ReportRequest) error // when set, its error fails the attempt
	closed   int
	closedCh chan struct{}
}

func newFakeReportSender() *fakeReportSender {
	return &fakeReportSender{closedCh: make(chan struct{})}
}

func (f *fakeReportSender) Send(ctx context.Context, c Chunk) error {
	r := &costv1.ReportRequest{}
	if err := proto.Unmarshal(c.Data, r); err != nil {
		return permanent(err)
	}
	f.mu.Lock()
	f.attempts = append(f.attempts, r)
	block := f.block
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errFor != nil {
		if err := f.errFor(r); err != nil {
			return err
		}
	}
	if f.failAll || f.failN > 0 {
		if f.failN > 0 {
			f.failN--
		}
		return errSend
	}
	f.acked = append(f.acked, r)
	return nil
}

func (f *fakeReportSender) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	if f.closed == 1 {
		close(f.closedCh)
	}
	return nil
}

func (f *fakeReportSender) set(fn func(f *fakeReportSender)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeReportSender) ackedCopy() []*costv1.ReportRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*costv1.ReportRequest(nil), f.acked...)
}

func (f *fakeReportSender) attemptsCopy() []*costv1.ReportRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*costv1.ReportRequest(nil), f.attempts...)
}

// logSink records the log lines of a funcr logger.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *logSink) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.lines = append(s.lines, prefix+" "+args)
	}, funcr.Options{})
}

func (s *logSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.lines, "\n")
}

// dropped returns the windowStart times (hh:mm:ss) of the "dropped report" lines.
func (s *logSink) dropped() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, l := range s.lines {
		if !strings.Contains(l, `"dropped report"`) {
			continue
		}
		_, after, ok := strings.Cut(l, `"windowStart"=`)
		if !ok {
			out = append(out, "no windowStart")
			continue
		}
		if i := strings.Index(after, ":"); i >= 2 && len(after) >= i+6 {
			out = append(out, after[i-2:i+6])
		}
	}
	return strings.Join(out, ",")
}

func at(hms string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", "2026-12-03 "+hms)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

// eventually polls cond for up to 2 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitWaiters(t *testing.T, c *testingclock.FakeClock, n int) {
	t.Helper()
	eventually(t, fmt.Sprintf("clock has %d waiters", n), func() bool { return c.Waiters() == n })
}

type reporterRun struct {
	clock  *testingclock.FakeClock
	sender *fakeReportSender
	ledger *ledger.Ledger
	cancel context.CancelFunc
	done   chan struct{} // closed when Start returns
	err    error         // result of Start, valid after done is closed
}

func noSeed(context.Context, *ledger.Ledger) error { return nil }

func startReporter(t *testing.T, cfg ReporterConfig, s *fakeReportSender, l *ledger.Ledger, log logr.Logger) *reporterRun {
	t.Helper()
	c := testingclock.NewFakeClock(at("10:07:12"))
	cfg.Clock = c
	cfg.Jitter = func(time.Duration) time.Duration { return 0 }
	if cfg.Window == 0 {
		cfg.Window = 15 * time.Minute
	}
	cfg.Session = "s1"
	r := NewReporter(l, noSeed, s, cfg, log)
	if !r.NeedLeaderElection() {
		t.Fatal("NeedLeaderElection = false")
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &reporterRun{clock: c, sender: s, ledger: l, cancel: cancel, done: make(chan struct{})}
	go func() {
		run.err = r.Start(ctx)
		close(run.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-run.done:
		case <-time.After(5 * time.Second):
			t.Error("Start did not return")
		}
	})
	return run
}

// stop cancels the context and returns the error of Start.
func (r *reporterRun) stop(t *testing.T) error {
	t.Helper()
	r.cancel()
	select {
	case <-r.done:
		return r.err
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return")
		return nil
	}
}

func podAt(uid string, scheduled time.Time) ledger.PodEntry {
	return ledger.PodEntry{UID: uid, Namespace: "shop", Name: uid, NodeName: "node-b", ScheduledAt: scheduled}
}

func checkWindow(t *testing.T, r *costv1.ReportRequest, start, end, from, to time.Time) {
	t.Helper()
	got := []time.Time{r.GetWindowStart().AsTime(), r.GetWindowEnd().AsTime(), r.GetObservedFrom().AsTime(), r.GetObservedTo().AsTime()}
	want := []time.Time{start, end, from, to}
	names := []string{"window_start", "window_end", "observed_from", "observed_to"}
	for i := range got {
		if !got[i].Equal(want[i]) {
			t.Errorf("%s = %s, want %s", names[i], got[i], want[i])
		}
	}
}

func TestReporterSendsAtWindowEnd(t *testing.T) {
	l := ledger.New()
	l.UpsertPod(podAt("abc", at("08:12:40")))
	s := newFakeReportSender()
	run := startReporter(t, ReporterConfig{}, s, l, logr.Discard())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	eventually(t, "one ack", func() bool { return len(s.ackedCopy()) == 1 })

	r := s.ackedCopy()[0]
	checkWindow(t, r, at("10:00:00"), at("10:15:00"), at("10:07:12"), at("10:15:00"))
	if !r.GetComputedAt().AsTime().Equal(at("10:15:00")) {
		t.Errorf("computed_at = %s", r.GetComputedAt().AsTime())
	}
	if r.GetAgentSession() != "s1" {
		t.Errorf("agent_session = %q", r.GetAgentSession())
	}
	if len(r.GetPods()) != 1 || r.GetPods()[0].GetRunSeconds() != 900 {
		t.Fatalf("pods = %v, want abc with 900 s", r.GetPods())
	}
}

func TestReporterSetsCluster(t *testing.T) {
	s := newFakeReportSender()
	startReporter(t, ReporterConfig{BackfillWindows: 1, ClusterID: "uid-1", ClusterName: "prod"}, s, ledger.New(), logr.Discard())

	eventually(t, "one ack", func() bool { return len(s.ackedCopy()) == 1 })
	r := s.ackedCopy()[0]
	if r.GetClusterId() != "uid-1" || r.GetClusterName() != "prod" {
		t.Fatalf("cluster_id = %q, cluster_name = %q; want uid-1 and prod", r.GetClusterId(), r.GetClusterName())
	}
}

func TestReporterBackfill(t *testing.T) {
	s := newFakeReportSender()
	startReporter(t, ReporterConfig{BackfillWindows: 2}, s, ledger.New(), logr.Discard())

	eventually(t, "two acks", func() bool { return len(s.ackedCopy()) == 2 })
	acked := s.ackedCopy()
	checkWindow(t, acked[0], at("09:30:00"), at("09:45:00"), at("10:07:12"), at("09:45:00"))
	checkWindow(t, acked[1], at("09:45:00"), at("10:00:00"), at("10:07:12"), at("10:00:00"))
}

func TestReporterRetriesUntilAck(t *testing.T) {
	s := newFakeReportSender()
	s.failN = 2
	run := startReporter(t, ReporterConfig{}, s, ledger.New(), logr.Discard())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	// The first attempt fails: window timer + retry timer of 1 s.
	eventually(t, "first attempt", func() bool { return len(s.attemptsCopy()) == 1 })
	waitWaiters(t, run.clock, 2)
	run.clock.Step(999 * time.Millisecond)
	if n := run.clock.Waiters(); n != 2 {
		t.Fatalf("retry timer fired before 1 s (waiters %d)", n)
	}
	run.clock.Step(time.Millisecond)
	eventually(t, "second attempt", func() bool { return len(s.attemptsCopy()) == 2 })
	waitWaiters(t, run.clock, 2)
	run.clock.Step(1999 * time.Millisecond)
	if n := run.clock.Waiters(); n != 2 {
		t.Fatalf("retry timer fired before 2 s (waiters %d)", n)
	}
	run.clock.Step(time.Millisecond)
	eventually(t, "ack", func() bool { return len(s.ackedCopy()) == 1 })

	attempts := s.attemptsCopy()
	if len(attempts) != 3 {
		t.Fatalf("attempts = %d, want 3", len(attempts))
	}
	id := report.ID("c", attempts[0])
	for i, a := range attempts {
		if got := report.ID("c", a); got != id {
			t.Errorf("attempt %d id = %s, want %s", i, got, id)
		}
	}
}

func TestReporterQueueDropsOldest(t *testing.T) {
	s := newFakeReportSender()
	s.failAll = true
	logs := &logSink{}
	run := startReporter(t, ReporterConfig{QueueMax: 2, RetryInitial: time.Hour, RetryMax: time.Hour}, s, ledger.New(), logs.logger())

	for _, end := range []string{"10:15:00", "10:30:00", "10:45:00"} {
		waitWaiters(t, run.clock, waitersFor(s))
		run.clock.SetTime(at(end))
		eventually(t, "window "+end+" handled", func() bool { return run.clock.Waiters() == 2 })
	}
	// The queue holds 10:00, 10:15 and 10:30; it drops 10:00.
	if got, want := logs.dropped(), "10:00:00"; got != want {
		t.Errorf("dropped windows = %q, want %q\n%s", got, want, logs.text())
	}

	s.set(func(f *fakeReportSender) { f.failAll = false })
	if err := run.stop(t); err != nil {
		t.Fatal(err)
	}
	// The partial report 10:45 at shutdown drops 10:15.
	if got, want := logs.dropped(), "10:00:00,10:15:00"; got != want {
		t.Errorf("dropped windows = %q, want %q\n%s", got, want, logs.text())
	}
	var starts []string
	for _, r := range s.ackedCopy() {
		starts = append(starts, r.GetWindowStart().AsTime().Format("15:04"))
	}
	if got, want := strings.Join(starts, ","), "10:30,10:45"; got != want {
		t.Errorf("acked windows = %s, want %s", got, want)
	}
}

// waitersFor returns the number of timers the Reporter has: the window timer, plus the retry timer after a failed attempt.
func waitersFor(s *fakeReportSender) int {
	if len(s.attemptsCopy()) > 0 {
		return 2
	}
	return 1
}

func TestReporterPrunesEndedPods(t *testing.T) {
	l := ledger.New()
	l.UpsertPod(podAt("abc", at("08:12:40")))
	l.UpsertPod(podAt("xyz", at("10:07:31")))
	l.EndPod("abc", at("10:07:46"), costv1.EndReason_END_REASON_DELETED)
	s := newFakeReportSender()
	run := startReporter(t, ReporterConfig{}, s, l, logr.Discard())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	eventually(t, "first ack", func() bool { return len(s.ackedCopy()) == 1 })
	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:30:00"))
	eventually(t, "second ack", func() bool { return len(s.ackedCopy()) == 2 })

	names := func(r *costv1.ReportRequest) string {
		var n []string
		for _, p := range r.GetPods() {
			n = append(n, fmt.Sprintf("%s:%d", p.GetUid(), p.GetRunSeconds()))
		}
		return strings.Join(n, ",")
	}
	acked := s.ackedCopy()
	if got, want := names(acked[0]), "abc:466,xyz:449"; got != want {
		t.Errorf("report 10:00 pods = %s, want %s", got, want)
	}
	if got, want := names(acked[1]), "xyz:900"; got != want {
		t.Errorf("report 10:15 pods = %s, want %s", got, want)
	}
}

func TestReporterShutdownSendsPartial(t *testing.T) {
	s := newFakeReportSender()
	run := startReporter(t, ReporterConfig{}, s, ledger.New(), logr.Discard())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	eventually(t, "first ack", func() bool { return len(s.ackedCopy()) == 1 })
	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:22:10"))
	if err := run.stop(t); err != nil {
		t.Fatal(err)
	}

	acked := s.ackedCopy()
	if len(acked) != 2 {
		t.Fatalf("acked = %d, want 2", len(acked))
	}
	checkWindow(t, acked[1], at("10:15:00"), at("10:30:00"), at("10:15:00"), at("10:22:10"))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed != 1 {
		t.Errorf("Close called %d times, want 1", s.closed)
	}
}

func TestReporterShutdownTimeout(t *testing.T) {
	s := newFakeReportSender()
	s.block = true
	run := startReporter(t, ReporterConfig{ShutdownTimeout: 100 * time.Millisecond}, s, ledger.New(), logr.Discard())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	eventually(t, "blocked attempt", func() bool { return len(s.attemptsCopy()) == 1 })

	begin := time.Now()
	if err := run.stop(t); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("Start returned after %s, want about 100 ms", d)
	}
	select {
	case <-s.closedCh:
	default:
		t.Error("sender not closed")
	}
}

func TestReporterSeedError(t *testing.T) {
	s := newFakeReportSender()
	want := errors.New("seed failed")
	seed := func(context.Context, *ledger.Ledger) error { return want }
	cfg := ReporterConfig{Window: 15 * time.Minute, BackfillWindows: 2, Clock: testingclock.NewFakeClock(at("10:07:12"))}
	r := NewReporter(ledger.New(), seed, s, cfg, logr.Discard())

	if err := r.Start(context.Background()); !errors.Is(err, want) {
		t.Fatalf("Start = %v, want %v", err, want)
	}
	if n := len(s.attemptsCopy()); n != 0 {
		t.Errorf("attempts = %d, want 0", n)
	}
}

func TestReporterShutdownResendsCancelledChunk(t *testing.T) {
	s := newFakeReportSender()
	s.block = true
	run := startReporter(t, ReporterConfig{}, s, ledger.New(), logr.Discard())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	eventually(t, "blocked attempt", func() bool { return len(s.attemptsCopy()) == 1 })
	s.set(func(f *fakeReportSender) { f.block = false })
	if err := run.stop(t); err != nil {
		t.Fatal(err)
	}

	acked := s.ackedCopy()
	if len(acked) != 2 {
		t.Fatalf("acked = %d, want 2", len(acked))
	}
	if report.ID("c", acked[0]) != report.ID("c", s.attemptsCopy()[0]) {
		t.Error("the cancelled chunk is not sent again first")
	}
	checkWindow(t, acked[1], at("10:15:00"), at("10:30:00"), at("10:15:00"), at("10:15:00"))
}

func TestReporterQueueByteLimit(t *testing.T) {
	l := ledger.New()
	for i := 0; i < 3; i++ {
		p := podAt(fmt.Sprintf("p%d", i), at("08:00:00"))
		p.Labels = map[string]string{"big": strings.Repeat("x", 4000)}
		l.UpsertPod(p)
	}
	s := newFakeReportSender()
	s.failAll = true
	logs := &logSink{}
	// One report is about 12 KB, so the queue holds two reports.
	run := startReporter(t, ReporterConfig{QueueMaxBytes: 30000, RetryInitial: time.Hour, RetryMax: time.Hour}, s, l, logs.logger())

	for _, end := range []string{"10:15:00", "10:30:00", "10:45:00"} {
		waitWaiters(t, run.clock, waitersFor(s))
		run.clock.SetTime(at(end))
		eventually(t, "window "+end+" handled", func() bool { return run.clock.Waiters() == 2 })
	}
	if got, want := logs.dropped(), "10:00:00"; got != want {
		t.Errorf("dropped windows = %q, want %q\n%s", got, want, logs.text())
	}
	s.set(func(f *fakeReportSender) { f.failAll = false })
	if err := run.stop(t); err != nil {
		t.Fatal(err)
	}
	// The partial report 10:45 has no Pod time (observed_to = window_start), so it is small and fits.
	if got, want := logs.dropped(), "10:00:00"; got != want {
		t.Errorf("dropped windows = %q, want %q\n%s", got, want, logs.text())
	}
	var starts []string
	for _, r := range s.ackedCopy() {
		starts = append(starts, r.GetWindowStart().AsTime().Format("15:04"))
	}
	if got, want := strings.Join(starts, ","), "10:15,10:30,10:45"; got != want {
		t.Errorf("acked windows = %s, want %s", got, want)
	}
}

func TestReporterSkipsPermanentChunk(t *testing.T) {
	l := ledger.New()
	l.UpsertPod(podAt("a", at("08:00:00")))
	l.UpsertPod(podAt("b", at("08:00:00")))
	s := newFakeReportSender()
	s.errFor = func(r *costv1.ReportRequest) error {
		if r.GetChunkIndex() == 0 {
			return fmt.Errorf("collector: %w", permanent(errors.New("bad chunk")))
		}
		return nil
	}
	logs := &logSink{}
	run := startReporter(t, ReporterConfig{ChunkSize: 1}, s, l, logs.logger())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	eventually(t, "chunk 1 acked", func() bool { return len(s.ackedCopy()) == 1 })
	// No retry timer: only the window timer waits.
	waitWaiters(t, run.clock, 1)

	attempts := s.attemptsCopy()
	if len(attempts) != 2 || attempts[0].GetChunkIndex() != 0 || attempts[1].GetChunkIndex() != 1 {
		t.Fatalf("attempts = %v, want chunk 0 once, then chunk 1", attempts)
	}
	if got := s.ackedCopy()[0].GetPods()[0].GetUid(); got != "b" {
		t.Errorf("acked pod = %s, want b", got)
	}
	text := logs.text()
	if !strings.Contains(text, `"dropped report chunk"`) || !strings.Contains(text, `"windowStart"=`) ||
		!strings.Contains(text, `"chunk"=0`) {
		t.Errorf("log has no dropped report chunk line with windowStart and chunk:\n%s", text)
	}
	if strings.Contains(text, `"send report"`) {
		t.Errorf("a permanent error is logged as a send retry:\n%s", text)
	}
}

// TestReporterRecordsHealth checks that each non-permanent send result goes to Health and a permanent error does not.
func TestReporterRecordsHealth(t *testing.T) {
	l := ledger.New()
	l.UpsertPod(podAt("a", at("08:00:00")))
	l.UpsertPod(podAt("b", at("08:00:00")))
	s := newFakeReportSender()
	tokenFails := 2
	s.errFor = func(r *costv1.ReportRequest) error {
		if r.GetChunkIndex() == 0 {
			return fmt.Errorf("collector: %w", permanent(errors.New("bad chunk")))
		}
		if tokenFails > 0 {
			tokenFails--
			return fmt.Errorf("%w: %w", ErrTokenRejected, errors.New("unauthenticated"))
		}
		return nil
	}
	logs := &logSink{}
	h := NewHealth(2, logs.logger())
	run := startReporter(t, ReporterConfig{ChunkSize: 1, Health: h}, s, l, logs.logger())

	waitWaiters(t, run.clock, 1)
	run.clock.SetTime(at("10:15:00"))
	eventually(t, "first token failure", func() bool { return len(s.attemptsCopy()) == 2 })
	waitWaiters(t, run.clock, 2)
	run.clock.Step(time.Second)
	eventually(t, "second token failure", func() bool { return len(s.attemptsCopy()) == 3 })
	waitWaiters(t, run.clock, 2)
	run.clock.Step(2 * time.Second)
	eventually(t, "ack", func() bool { return len(s.ackedCopy()) == 1 })

	// Threshold 2: the two token failures make the agent not ready, and the ack makes it ready again.
	// A recorded permanent error would be a third failure with the class collector_unavailable.
	if err := h.Check(nil); err != nil {
		t.Errorf("Check after the ack = %v, want nil", err)
	}
	text := logs.text()
	if strings.Contains(text, `"send report"`) {
		t.Errorf("the reporter logs send report with Health:\n%s", text)
	}
	for _, want := range []string{`"failures"=1 "threshold"=2`, `"failures"=2 "threshold"=2`, `"agent not ready"`, `"agent ready again"`} {
		if strings.Count(text, want) != 1 {
			t.Errorf("log has %q %d times, want once:\n%s", want, strings.Count(text, want), text)
		}
	}
	if strings.Count(text, "collector rejected the agent token") != 2 || strings.Contains(text, "collector not reachable") {
		t.Errorf("want 2 token rejected lines and no collector not reachable line:\n%s", text)
	}
}
