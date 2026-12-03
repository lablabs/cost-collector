package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	// defaultAckWait is the AckWait when RunnerConfig.AckWait is zero.
	defaultAckWait = 2 * time.Minute
	// defaultNakDelay is the NakDelay when RunnerConfig.NakDelay is zero.
	defaultNakDelay = time.Minute
	// defaultMaxDeliver is the MaxDeliver when RunnerConfig.MaxDeliver is zero.
	defaultMaxDeliver = 3
	// defaultRetryInterval is the RetryInterval when RunnerConfig.RetryInterval is zero.
	defaultRetryInterval = 2 * time.Second
	// fetchWait is the longest time that one fetch waits for a trigger.
	fetchWait = 5 * time.Second
)

// Job is one unit of scheduled work.
type Job interface {
	// Name returns the job name. It is a NATS subject token: [a-z0-9-]+.
	Name() string
	// Run does the work of one trigger.
	Run(ctx context.Context) error
}

// Schedule binds a job to a cron expression.
type Schedule struct {
	Job  Job
	Cron string
}

// RunnerConfig holds the runner settings. A zero value means the default.
type RunnerConfig struct {
	Replicas      int           // Stream replicas.
	JobTimeout    time.Duration // Max run time of one job; 0 means no limit.
	AckWait       time.Duration // Default 2m.
	RetryInterval time.Duration // Time between two setup attempts; default 2s.
	NakDelay      time.Duration // Time before a failed trigger is delivered again; default 1m.
	MaxDeliver    int           // Max deliveries of one trigger; default 3.
}

// withDefaults returns cfg with each zero value replaced by its default.
func (cfg RunnerConfig) withDefaults() RunnerConfig {
	if cfg.AckWait <= 0 {
		cfg.AckWait = defaultAckWait
	}
	if cfg.NakDelay <= 0 {
		cfg.NakDelay = defaultNakDelay
	}
	if cfg.MaxDeliver <= 0 {
		cfg.MaxDeliver = defaultMaxDeliver
	}
	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = defaultRetryInterval
	}
	return cfg
}

// Runner runs the triggers of the job stream, one job at a time. The runners of all replicas share one consumer, so each trigger runs on one replica.
type Runner struct {
	js        jetstream.JetStream
	cfg       RunnerConfig
	schedules []Schedule
	jobs      map[string]Job
	log       logr.Logger
	ready     atomic.Bool
}

// NewRunner returns a runner for the given schedules.
func NewRunner(js jetstream.JetStream, cfg RunnerConfig, schedules []Schedule, log logr.Logger) *Runner {
	jobs := make(map[string]Job, len(schedules))
	for _, s := range schedules {
		jobs[s.Job.Name()] = s.Job
	}
	return &Runner{
		js:        js,
		cfg:       cfg.withDefaults(),
		schedules: slices.Clone(schedules),
		jobs:      jobs,
		log:       log.WithName("jobs"),
	}
}

// Ready reports whether the stream and the consumer exist.
func (r *Runner) Ready() bool { return r.ready.Load() }

// Run ensures the stream, the schedules and the consumer, then runs triggers until ctx is done.
// It retries setup errors and returns only when ctx is done.
func (r *Runner) Run(ctx context.Context) {
	defer r.ready.Store(false)
	loggedReady := false
	for ctx.Err() == nil {
		// Each setup pass ensures all schedules: the stream can be new after a delete or a loss.
		// EnsureSchedule publishes only when the stream does not hold the same schedule.
		pending := slices.Clone(r.schedules)
		cons, err := r.setup(ctx, &pending)
		if err != nil {
			if ctx.Err() == nil {
				r.log.Info("job stream setup failed, retrying", "error", err.Error(), "retryIn", r.cfg.RetryInterval.String())
			}
			sleep(ctx, r.cfg.RetryInterval)
			continue
		}
		r.ready.Store(true)
		if !loggedReady {
			r.log.Info("job stream ready", "stream", StreamName, "consumer", ConsumerName)
			loggedReady = true
		}
		err = r.consume(ctx, cons, &pending)
		r.ready.Store(false)
		if ctx.Err() == nil {
			r.log.Info("job fetch failed, setting up again", "error", err.Error(), "retryIn", r.cfg.RetryInterval.String())
			sleep(ctx, r.cfg.RetryInterval)
		}
	}
}

// setup ensures the stream, the pending schedules and the consumer. A failed schedule stays in pending and does not fail setup.
func (r *Runner) setup(ctx context.Context, pending *[]Schedule) (jetstream.Consumer, error) {
	s, err := EnsureStream(ctx, r.js, r.cfg.Replicas)
	if err != nil {
		return nil, err
	}
	r.ensureSchedules(ctx, s, pending)
	cons, err := s.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       ConsumerName,
		FilterSubject: RunSubject(">"),
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       r.cfg.AckWait,
		MaxDeliver:    r.cfg.MaxDeliver,
		DeliverPolicy: jetstream.DeliverNewPolicy,
	})
	if err != nil {
		return nil, fmt.Errorf("ensure consumer %s: %w", ConsumerName, err)
	}
	return cons, nil
}

// ensureSchedules publishes each pending schedule and keeps only the failed ones in pending.
func (r *Runner) ensureSchedules(ctx context.Context, s jetstream.Stream, pending *[]Schedule) {
	failed := (*pending)[:0]
	for _, sc := range *pending {
		name := sc.Job.Name()
		published, err := EnsureSchedule(ctx, r.js, s, name, sc.Cron)
		switch {
		case err != nil:
			r.log.Info("job schedule failed, retrying", "job", name, "cron", sc.Cron, "error", err.Error())
			failed = append(failed, sc)
		case published:
			r.log.Info("job schedule published", "job", name, "cron", sc.Cron)
		}
	}
	*pending = failed
}

// consume fetches one trigger at a time and runs it until ctx is done or a fetch fails.
// Between fetches it retries the pending schedules every RetryInterval.
func (r *Runner) consume(ctx context.Context, cons jetstream.Consumer, pending *[]Schedule) error {
	lastTry := time.Now()
	for ctx.Err() == nil {
		if len(*pending) > 0 && time.Since(lastTry) >= r.cfg.RetryInterval {
			if s, err := r.js.Stream(ctx, StreamName); err == nil {
				r.ensureSchedules(ctx, s, pending)
			}
			lastTry = time.Now()
		}
		wait := fetchWait
		if len(*pending) > 0 {
			wait = min(wait, r.cfg.RetryInterval)
		}
		msg, err := next(ctx, cons, wait)
		switch {
		case ctx.Err() != nil:
			if err == nil {
				// The runner stops before the job starts, so another replica takes the trigger now.
				_ = msg.Nak()
			}
			return ctx.Err()
		case err == nil:
			r.handle(ctx, msg)
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout):
			// No trigger in fetchWait.
		default:
			return err
		}
	}
	return ctx.Err()
}

// next waits up to wait for one trigger. It returns at once when ctx is done.
func next(ctx context.Context, cons jetstream.Consumer, wait time.Duration) (jetstream.Msg, error) {
	fctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return cons.Next(jetstream.FetchContext(fctx))
}

// triggerSeqKey is the context key of the stream sequence of the trigger that a job runs for.
type triggerSeqKey struct{}

// triggerSeq returns the stream sequence of the trigger that the job of ctx runs for.
func triggerSeq(ctx context.Context) (uint64, bool) {
	seq, ok := ctx.Value(triggerSeqKey{}).(uint64)
	return seq, ok
}

// handle runs the job of one trigger and acknowledges, delays or terminates the trigger.
func (r *Runner) handle(ctx context.Context, msg jetstream.Msg) {
	name := strings.TrimPrefix(msg.Subject(), RunSubject(""))
	md, err := msg.Metadata()
	if err != nil {
		r.log.Error(err, "job trigger without metadata", "job", name)
		r.term(msg, name, "no metadata")
		return
	}
	log := r.log.WithValues("job", name, "seq", md.Sequence.Stream, "delivery", md.NumDelivered)
	job, ok := r.jobs[name]
	if !ok {
		log.Info("unknown job, terminating trigger")
		r.term(msg, name, "unknown job")
		return
	}

	jctx := context.WithValue(ctx, triggerSeqKey{}, md.Sequence.Stream)
	if r.cfg.JobTimeout > 0 {
		var cancel context.CancelFunc
		jctx, cancel = context.WithTimeout(jctx, r.cfg.JobTimeout)
		defer cancel()
	}
	stop := r.keepInProgress(msg, log)
	start := time.Now()
	log.Info("job started")
	err = runJob(jctx, job)
	stop()
	took := time.Since(start).String()

	switch {
	case err == nil:
		log.Info("job finished", "duration", took)
		if aerr := msg.Ack(); aerr != nil {
			log.Error(aerr, "acknowledge trigger")
		}
	case ctx.Err() != nil:
		// The runner stops, so another replica takes the trigger now.
		log.Info("job stopped by shutdown", "duration", took, "error", err.Error())
		if nerr := msg.Nak(); nerr != nil {
			log.Error(nerr, "release trigger")
		}
	case md.NumDelivered < uint64(r.cfg.MaxDeliver): //nolint:gosec // MaxDeliver is positive.
		log.Error(err, "job failed, retrying", "duration", took, "retryIn", r.cfg.NakDelay.String())
		if nerr := msg.NakWithDelay(r.cfg.NakDelay); nerr != nil {
			log.Error(nerr, "delay trigger")
		}
	default:
		log.Error(err, "job failed, no retries left", "duration", took, "maxDeliver", r.cfg.MaxDeliver)
		r.term(msg, name, "no retries left")
	}
}

// term terminates a trigger, so that NATS does not deliver it again.
func (r *Runner) term(msg jetstream.Msg, name, reason string) {
	if err := msg.TermWithReason(reason); err != nil {
		r.log.Error(err, "terminate trigger", "job", name)
	}
}

// keepInProgress sends InProgress every AckWait/3 until the returned stop function is called.
func (r *Runner) keepInProgress(msg jetstream.Msg, log logr.Logger) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(r.cfg.AckWait / 3)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if err := msg.InProgress(); err != nil {
					log.Error(err, "extend trigger ack wait")
				}
			}
		}
	}()
	return func() { close(done); <-finished }
}

// runJob calls job.Run and returns a panic of the job as an error.
func runJob(ctx context.Context, job Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("job panicked: %v", p)
		}
	}()
	return job.Run(ctx)
}

// sleep waits for d or until ctx is done.
func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
