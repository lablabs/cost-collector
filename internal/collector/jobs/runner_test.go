package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go/jetstream"
)

// fakeJob counts its calls and records the trigger sequence of each call.
type fakeJob struct {
	name string
	// fn is called on each run with the 1-based call number; nil means success.
	fn func(ctx context.Context, call int) error

	mu   sync.Mutex
	seqs []uint64
}

func (j *fakeJob) Name() string { return j.name }

func (j *fakeJob) Run(ctx context.Context) error {
	seq, _ := triggerSeq(ctx)
	j.mu.Lock()
	j.seqs = append(j.seqs, seq)
	call := len(j.seqs)
	j.mu.Unlock()
	if j.fn == nil {
		return nil
	}
	return j.fn(ctx, call)
}

// calls returns the trigger sequences of all calls so far.
func (j *fakeJob) calls() []uint64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]uint64(nil), j.seqs...)
}

// testConfig returns a runner config with short timings for tests.
func testConfig() RunnerConfig {
	return RunnerConfig{Replicas: 1, AckWait: 2 * time.Second, RetryInterval: 200 * time.Millisecond}
}

// runningRunner is a runner that runs in a goroutine until stop is called.
type runningRunner struct {
	r      *Runner
	cancel context.CancelFunc
	done   chan struct{}
}

// stop cancels the runner and waits until Run returns.
func (rr *runningRunner) stop(t *testing.T) {
	t.Helper()
	rr.cancel()
	select {
	case <-rr.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return within 5s")
	}
}

// startRunner starts a runner in a goroutine and stops it at test cleanup.
func startRunner(t *testing.T, js jetstream.JetStream, cfg RunnerConfig, schedules []Schedule) *runningRunner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	rr := &runningRunner{r: NewRunner(js, cfg, schedules, logr.Discard()), cancel: cancel, done: make(chan struct{})}
	go func() { rr.r.Run(ctx); close(rr.done) }()
	t.Cleanup(func() { cancel(); <-rr.done })
	return rr
}

// waitUntil polls cond every 50 ms until it is true or d passes.
func waitUntil(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s not reached within %s", what, d)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// triggerWatcher records the stream sequence of every trigger message in the job stream.
// The NATS scheduler stores triggers inside the server, so a core subscription does not see them.
type triggerWatcher struct {
	mu   sync.Mutex
	seqs map[uint64]bool
}

// watchTriggers creates the job stream and starts an ordered consumer on all run subjects.
func watchTriggers(t *testing.T, js jetstream.JetStream, replicas int) *triggerWatcher {
	t.Helper()
	var s jetstream.Stream
	// A new cluster has no meta leader yet, so the first attempts can time out.
	waitUntil(t, 20*time.Second, "job stream", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var err error
		s, err = EnsureStream(ctx, js, replicas)
		return err == nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := s.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{FilterSubjects: []string{RunSubject(">")}})
	if err != nil {
		t.Fatal(err)
	}
	w := &triggerWatcher{seqs: map[uint64]bool{}}
	cc, err := c.Consume(func(m jetstream.Msg) {
		md, err := m.Metadata()
		if err != nil {
			return
		}
		w.mu.Lock()
		w.seqs[md.Sequence.Stream] = true
		w.mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cc.Stop)
	return w
}

// assertOneRunPerTrigger checks that no trigger ran twice, that each run belongs to a trigger,
// that no trigger up to the last run was skipped, and that the jobs ran at least minRuns times in total.
func assertOneRunPerTrigger(t *testing.T, w *triggerWatcher, jobs []*fakeJob, minRuns int) {
	t.Helper()
	seen := map[uint64]int{}
	var maxRun uint64
	for i, j := range jobs {
		for _, seq := range j.calls() {
			if prev, ok := seen[seq]; ok {
				t.Errorf("trigger %d ran on runner %d and runner %d", seq, prev, i)
			}
			seen[seq] = i
			maxRun = max(maxRun, seq)
		}
	}
	// Give the watcher time to see the last trigger that ran.
	time.Sleep(200 * time.Millisecond)
	w.mu.Lock()
	defer w.mu.Unlock()
	for seq := range seen {
		if !w.seqs[seq] {
			t.Errorf("run of sequence %d has no trigger", seq)
		}
	}
	for seq := range w.seqs {
		if _, ok := seen[seq]; !ok && seq <= maxRun {
			t.Errorf("trigger %d did not run", seq)
		}
	}
	if len(seen) < minRuns {
		t.Errorf("total runs = %d, want >= %d", len(seen), minRuns)
	}
	t.Logf("runs = %d, triggers = %d", len(seen), len(w.seqs))
}

func TestRunnerRunsScheduledJob(t *testing.T) {
	_, js := startJetStream(t)
	j := &fakeJob{name: "count"}
	startRunner(t, js, testConfig(), []Schedule{{Job: j, Cron: "@every 1s"}})
	waitUntil(t, 4*time.Second, "one run", func() bool { return len(j.calls()) >= 1 })
}

func TestRunnerOneRunPerTrigger(t *testing.T) {
	_, js := startJetStream(t)
	w := watchTriggers(t, js, 1)
	jobs := []*fakeJob{{name: "pair"}, {name: "pair"}}
	var runners []*runningRunner
	for _, j := range jobs {
		runners = append(runners, startRunner(t, js, testConfig(), []Schedule{{Job: j, Cron: "@every 2s"}}))
	}
	time.Sleep(7 * time.Second)
	for _, rr := range runners {
		rr.stop(t)
	}
	assertOneRunPerTrigger(t, w, jobs, 2)
}

func TestRunnerRedeliversOnError(t *testing.T) {
	_, js := startJetStream(t)
	j := &fakeJob{name: "flaky", fn: func(_ context.Context, call int) error {
		if call == 1 {
			return errors.New("first call fails")
		}
		return nil
	}}
	cfg := testConfig()
	cfg.NakDelay = 100 * time.Millisecond
	// One trigger per hour at most: the test sees only the trigger it publishes.
	startRunner(t, js, cfg, []Schedule{{Job: j, Cron: "@hourly"}})
	publishTrigger(t, js, "flaky")
	waitUntil(t, 3*time.Second, "two calls", func() bool { return len(j.calls()) >= 2 })
	time.Sleep(500 * time.Millisecond)
	calls := j.calls()
	if len(calls) != 2 || calls[0] != calls[1] {
		t.Errorf("calls = %v, want two calls of one trigger", calls)
	}
}

func TestRunnerTermsAfterMaxDeliver(t *testing.T) {
	_, js := startJetStream(t)
	j := &fakeJob{name: "broken", fn: func(context.Context, int) error { return errors.New("always fails") }}
	cfg := testConfig()
	cfg.NakDelay = 100 * time.Millisecond
	cfg.MaxDeliver = 2
	startRunner(t, js, cfg, []Schedule{{Job: j, Cron: "@hourly"}})
	publishTrigger(t, js, "broken")
	waitUntil(t, 3*time.Second, "two calls", func() bool { return len(j.calls()) >= 2 })
	time.Sleep(time.Second)
	if calls := j.calls(); len(calls) != 2 {
		t.Errorf("calls = %v, want exactly 2", calls)
	}
}

func TestRunnerShutdownCancelsJob(t *testing.T) {
	_, js := startJetStream(t)
	started := make(chan struct{})
	sawCancel := make(chan error, 1)
	j := &fakeJob{name: "block", fn: func(ctx context.Context, _ int) error {
		close(started)
		<-ctx.Done()
		sawCancel <- ctx.Err()
		return ctx.Err()
	}}
	rr := startRunner(t, js, testConfig(), []Schedule{{Job: j, Cron: "@hourly"}})
	publishTrigger(t, js, "block")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("job did not start")
	}
	rr.cancel()
	select {
	case <-rr.done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return within 1s")
	}
	select {
	case err := <-sawCancel:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("job context error = %v, want context.Canceled", err)
		}
	default:
		t.Error("job did not see a cancelled context")
	}
}

func TestRunnerReadyWithoutSchedules(t *testing.T) {
	_, js := startJetStream(t)
	rr := startRunner(t, js, testConfig(), nil)
	waitUntil(t, 3*time.Second, "ready", rr.r.Ready)
	ctx := context.Background()
	s, err := js.Stream(ctx, StreamName)
	if err != nil {
		t.Fatalf("stream %s: %v", StreamName, err)
	}
	if _, err := s.Consumer(ctx, ConsumerName); err != nil {
		t.Errorf("consumer %s: %v", ConsumerName, err)
	}
}

func TestRunnerTermsUnknownJob(t *testing.T) {
	_, js := startJetStream(t)
	j := &fakeJob{name: "known"}
	rr := startRunner(t, js, testConfig(), []Schedule{{Job: j, Cron: "@hourly"}})
	waitUntil(t, 3*time.Second, "ready", rr.r.Ready)
	publishTrigger(t, js, "unknown")
	ctx := context.Background()
	waitUntil(t, 3*time.Second, "trigger terminated", func() bool {
		c, err := js.Consumer(ctx, StreamName, ConsumerName)
		if err != nil {
			return false
		}
		info, err := c.Info(ctx)
		return err == nil && info.NumAckPending == 0 && info.Delivered.Stream > 0 && info.NumPending == 0
	})
	if calls := j.calls(); len(calls) != 0 {
		t.Errorf("known job ran %d times", len(calls))
	}
}

// publishTrigger publishes one trigger for job, as the NATS scheduler does, once the stream exists.
func publishTrigger(t *testing.T, js jetstream.JetStream, job string) {
	t.Helper()
	waitUntil(t, 3*time.Second, "stream and consumer", func() bool {
		_, err := js.Consumer(context.Background(), StreamName, ConsumerName)
		return err == nil
	})
	if _, err := js.Publish(context.Background(), RunSubject(job), nil); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerRecoversAfterStreamDelete(t *testing.T) {
	_, js := startJetStream(t)
	j := &fakeJob{name: "again"}
	rr := startRunner(t, js, testConfig(), []Schedule{{Job: j, Cron: "@every 1s"}})
	waitUntil(t, 4*time.Second, "first run", func() bool { return len(j.calls()) >= 1 })
	if err := js.DeleteStream(context.Background(), StreamName); err != nil {
		t.Fatal(err)
	}
	before := len(j.calls())
	waitUntil(t, 6*time.Second, "run after stream delete", func() bool { return len(j.calls()) > before })
	if !rr.r.Ready() {
		t.Error("runner not ready after recovery")
	}
}
