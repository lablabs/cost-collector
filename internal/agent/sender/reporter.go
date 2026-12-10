package sender

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/utils/clock"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// Default values of ReporterConfig.
const (
	defaultReportChunkSize = 1000
	defaultQueueMax        = 96
	defaultQueueMaxBytes   = 64 << 20
	defaultShutdownTimeout = 10 * time.Second
	defaultRetryInitial    = time.Second
	defaultRetryMax        = 5 * time.Minute
	maxJitter              = 30 * time.Second
)

// ReporterConfig holds the settings of the Reporter.
type ReporterConfig struct {
	Window          time.Duration
	BackfillWindows int
	Session         string
	AgentVersion    string
	ClusterID       string                                // cluster_id of every chunk
	ClusterName     string                                // cluster_name of every chunk
	Clock           clock.WithTicker                      // nil: clock.RealClock{}
	Jitter          func(max time.Duration) time.Duration // nil: random in [0, max)
	ChunkSize       int                                   // 0: 1000
	QueueMax        int                                   // 0: 96 reports
	QueueMaxBytes   int                                   // 0: 64 MiB of encoded chunks
	ShutdownTimeout time.Duration                         // 0: 10 s
	RetryInitial    time.Duration                         // 0: 1 s
	RetryMax        time.Duration                         // 0: 5 min
	Health          *Health                               // nil: no tracking
}

// queuedReport is one report in the send queue. chunks holds the encoded chunks that are not acked yet.
type queuedReport struct {
	windowStart time.Time
	chunks      []Chunk
	bytes       int // the sum of the chunk data lengths
}

// Reporter builds a report at each window end and sends it. It runs on the leader only.
type Reporter struct {
	ledger  *ledger.Ledger
	seed    func(context.Context, *ledger.Ledger) error
	sender  Sender
	cfg     ReporterConfig
	log     logr.Logger
	started time.Time
	queue   []*queuedReport
	// queueBytes is the sum of the chunk data lengths of all queued reports.
	queueBytes int
}

// NewReporter returns a Reporter that reads the ledger and sends the reports with s.
func NewReporter(l *ledger.Ledger, seed func(context.Context, *ledger.Ledger) error, s Sender, cfg ReporterConfig, log logr.Logger) *Reporter {
	if cfg.Clock == nil {
		cfg.Clock = clock.RealClock{}
	}
	if cfg.Jitter == nil {
		cfg.Jitter = randomJitter
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = defaultReportChunkSize
	}
	if cfg.QueueMax <= 0 {
		cfg.QueueMax = defaultQueueMax
	}
	if cfg.QueueMaxBytes <= 0 {
		cfg.QueueMaxBytes = defaultQueueMaxBytes
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = defaultShutdownTimeout
	}
	if cfg.RetryInitial <= 0 {
		cfg.RetryInitial = defaultRetryInitial
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = defaultRetryMax
	}
	return &Reporter{ledger: l, seed: seed, sender: s, cfg: cfg, log: log}
}

// NeedLeaderElection returns true: only the leader sends.
func (r *Reporter) NeedLeaderElection() bool { return true }

// Start seeds the ledger, queues the backfill reports and sends a report at each window end until ctx ends.
// When ctx ends, it sends the partial report of the open window and the queue, then closes the sender.
func (r *Reporter) Start(ctx context.Context) error {
	r.started = r.cfg.Clock.Now()
	if err := r.seed(ctx, r.ledger); err != nil {
		r.closeSender()
		return err
	}
	ws := ledger.WindowStart(r.started, r.cfg.Window)
	for i := r.cfg.BackfillWindows; i >= 1; i-- {
		start := ws.Add(-time.Duration(i) * r.cfg.Window)
		end := start.Add(r.cfg.Window)
		r.enqueue(start, r.started, end)
	}

	nextEnd := ws.Add(r.cfg.Window)
	window := r.cfg.Clock.NewTimer(r.untilWindowEnd(nextEnd))
	defer func() { window.Stop() }()
	var retry clock.Timer
	var retryC <-chan time.Time
	backoff := r.cfg.RetryInitial

	for {
		// Send the queued chunks while no retry wait is open.
		for retryC == nil && len(r.queue) > 0 && ctx.Err() == nil {
			err := r.sendHead(ctx)
			if err == nil {
				backoff = r.cfg.RetryInitial
				continue
			}
			if ctx.Err() != nil {
				break
			}
			retry = r.cfg.Clock.NewTimer(backoff)
			retryC = retry.C()
			backoff = min(2*backoff, r.cfg.RetryMax)
		}

		select {
		case <-ctx.Done():
			if retry != nil {
				retry.Stop()
			}
			r.shutdown(nextEnd)
			return nil
		case <-retryC:
			retryC = nil
		case <-window.C():
			r.enqueue(nextEnd.Add(-r.cfg.Window), maxTime(r.started, nextEnd.Add(-r.cfg.Window)), nextEnd)
			r.ledger.Prune(nextEnd)
			nextEnd = nextEnd.Add(r.cfg.Window)
			window = r.cfg.Clock.NewTimer(r.untilWindowEnd(nextEnd))
		}
	}
}

// untilWindowEnd returns the wait until the window end plus the jitter.
func (r *Reporter) untilWindowEnd(end time.Time) time.Duration {
	jitter := r.cfg.Jitter(min(maxJitter, r.cfg.Window/10))
	return end.Add(jitter).Sub(r.cfg.Clock.Now())
}

// enqueue builds the report of the window that starts at start, encodes its chunks and adds it to the queue.
// When the queue holds more than QueueMax reports or more than QueueMaxBytes, it drops the oldest report.
// It always keeps the newest report.
func (r *Reporter) enqueue(start, observedFrom, observedTo time.Time) {
	chunks := r.ledger.Build(ledger.BuildParams{
		WindowStart:  start,
		WindowEnd:    start.Add(r.cfg.Window),
		ObservedFrom: observedFrom,
		ObservedTo:   observedTo,
		ComputedAt:   r.cfg.Clock.Now(),
		Session:      r.cfg.Session,
		AgentVersion: r.cfg.AgentVersion,
		ClusterID:    r.cfg.ClusterID,
		ClusterName:  r.cfg.ClusterName,
		ChunkSize:    r.cfg.ChunkSize,
	})
	q := &queuedReport{windowStart: start}
	for i, c := range chunks {
		ch, err := NewChunk(c)
		// Release the proto object at once: the queue keeps only the encoded bytes.
		chunks[i] = nil
		if err != nil {
			r.log.Error(err, "dropped report chunk", "windowStart", start, "chunk", c.GetChunkIndex())
			continue
		}
		q.chunks = append(q.chunks, ch)
		q.bytes += len(ch.Data)
	}
	if len(q.chunks) == 0 {
		return
	}
	r.queue = append(r.queue, q)
	r.queueBytes += q.bytes
	for len(r.queue) > 1 && (len(r.queue) > r.cfg.QueueMax || r.queueBytes > r.cfg.QueueMaxBytes) {
		r.log.Info("dropped report", "windowStart", r.queue[0].windowStart,
			"queuedReports", len(r.queue), "queuedBytes", r.queueBytes)
		r.popReport()
	}
}

// popReport removes the oldest report from the queue.
func (r *Reporter) popReport() {
	r.queueBytes -= r.queue[0].bytes
	r.queue[0] = nil
	r.queue = r.queue[1:]
}

// sendHead sends the first chunk of the oldest report. After the ack, it removes the chunk.
// After a permanent error, it logs "dropped report chunk", removes the chunk and returns nil.
// It gives each other send result to cfg.Health, which logs the failures. Without Health, it logs them itself.
func (r *Reporter) sendHead(ctx context.Context) error {
	head := r.queue[0]
	chunk := head.chunks[0]
	err := r.sender.Send(ctx, chunk)
	switch {
	case err == nil:
		if r.cfg.Health != nil {
			r.cfg.Health.Record(nil)
		}
	case IsPermanent(err):
		r.log.Error(err, "dropped report chunk", "windowStart", head.windowStart, "chunk", chunk.Index)
	default:
		// An ended ctx is a shutdown of the agent, not a collector failure.
		if ctx.Err() == nil {
			if r.cfg.Health != nil {
				r.cfg.Health.Record(err)
			} else {
				r.log.Error(err, "send report", "windowStart", head.windowStart, "chunk", chunk.Index)
			}
		}
		return err
	}
	head.chunks[0] = Chunk{}
	head.chunks = head.chunks[1:]
	head.bytes -= len(chunk.Data)
	r.queueBytes -= len(chunk.Data)
	if len(head.chunks) == 0 {
		r.popReport()
	}
	return nil
}

// shutdown queues the windows that ended, then the partial report of the open window.
// It sends the queue for at most ShutdownTimeout and closes the sender.
func (r *Reporter) shutdown(nextEnd time.Time) {
	now := r.cfg.Clock.Now()
	// A window can end in the jitter time before its timer fires; build it as a complete report.
	for !nextEnd.After(now) {
		start := nextEnd.Add(-r.cfg.Window)
		r.enqueue(start, maxTime(r.started, start), nextEnd)
		nextEnd = nextEnd.Add(r.cfg.Window)
	}
	start := nextEnd.Add(-r.cfg.Window)
	r.enqueue(start, maxTime(r.started, start), now)

	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.ShutdownTimeout)
	defer cancel()
	for len(r.queue) > 0 {
		if err := r.sendHead(ctx); err != nil {
			r.log.Error(err, "send queue at shutdown", "reports", len(r.queue))
			break
		}
	}
	r.closeSender()
}

// closeSender closes the sender and logs an error.
func (r *Reporter) closeSender() {
	if err := r.sender.Close(); err != nil {
		r.log.Error(err, "close sender")
	}
}

// maxTime returns the later of a and b.
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// randomJitter returns a random duration in [0, max). It returns 0 when max is not positive.
func randomJitter(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}
	return rand.N(maxJitter) //nolint:gosec // The jitter needs no secure random source.
}
