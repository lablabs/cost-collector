package costs

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/jobs"
)

const (
	// alignStep is the grid of the compute ranges.
	alignStep = 15 * time.Minute
	// maxChunk is the longest range of one compute call.
	maxChunk = 24 * time.Hour
	// lateOverlap is the overlap with the previous run for reports that arrived during that run.
	lateOverlap = 5 * time.Minute
	// defaultRecomputePeriod is used when JobConfig.RecomputePeriod is not positive.
	defaultRecomputePeriod = 2 * time.Hour
)

// NodeCostStore is the part of Store that the node cost job uses.
type NodeCostStore interface {
	ComputeNodeCost(ctx context.Context, from, to, computedAt time.Time) (int64, error)
	LastComputedAt(ctx context.Context) (time.Time, bool, error)
	EarliestComputed(ctx context.Context) (time.Time, bool, error)
	EarliestUsage(ctx context.Context) (time.Time, bool, error)
	WindowsReceivedSince(ctx context.Context, since time.Time) (from, to time.Time, ok bool, err error)
}

var (
	_ NodeCostStore = (*Store)(nil)
	_ jobs.Job      = (*NodeCostJob)(nil)
)

// JobConfig holds the settings of the node cost job.
type JobConfig struct {
	// RecomputePeriod is how far back each run recomputes the windows.
	RecomputePeriod time.Duration
}

// NodeCostJob computes the node_cost rows for the recent windows and for the windows of late reports.
type NodeCostJob struct {
	cfg JobConfig
	st  NodeCostStore
	now func() time.Time
	log logr.Logger
}

// NewNodeCostJob returns a node cost job that reads the time from now.
func NewNodeCostJob(cfg JobConfig, st NodeCostStore, now func() time.Time, log logr.Logger) *NodeCostJob {
	if cfg.RecomputePeriod <= 0 {
		cfg.RecomputePeriod = defaultRecomputePeriod
	}
	return &NodeCostJob{cfg: cfg, st: st, now: now, log: log}
}

// Name returns the job name, which is a NATS subject token.
func (j *NodeCostJob) Name() string { return "node-cost" }

// Run computes the node costs of one trigger and returns the first store error.
func (j *NodeCostJob) Run(ctx context.Context) error {
	now := j.now()
	computedAt := now
	to := ceil(now)

	earliest, hasUsage, err := j.st.EarliestUsage(ctx)
	if err != nil {
		return fmt.Errorf("earliest usage: %w", err)
	}
	if !hasUsage {
		j.log.Info("node cost: no usage data")
		return nil
	}
	last, hasLast, err := j.st.LastComputedAt(ctx)
	if err != nil {
		return fmt.Errorf("last computed at: %w", err)
	}

	// Order matters: max(computed_at) moves only with the recent range, so it runs last.
	if !hasLast {
		from := floor(earliest)
		rows, err := j.backfill(ctx, from, to, computedAt)
		if err != nil {
			return err
		}
		j.log.Info("node cost computed", "backfillFrom", from, "to", to, "rows", rows)
		return nil
	}

	var rows int64
	attrs := []any{}
	firstComputed, hasFirst, err := j.st.EarliestComputed(ctx)
	if err != nil {
		return fmt.Errorf("earliest computed: %w", err)
	}
	gapTo := to
	if hasFirst {
		gapTo = floor(firstComputed)
	}
	if earliest.Before(gapTo) {
		from := floor(earliest)
		n, err := j.backfill(ctx, from, gapTo, computedAt)
		if err != nil {
			return err
		}
		rows += n
		attrs = append(attrs, "backfillFrom", from, "backfillTo", gapTo)
	}

	recentFrom := floor(now.Add(-j.cfg.RecomputePeriod))
	lateFrom, lateTo, late, err := j.st.WindowsReceivedSince(ctx, last.Add(-lateOverlap))
	if err != nil {
		return fmt.Errorf("windows received since: %w", err)
	}
	if late && lateFrom.Before(recentFrom) {
		from, lto := floor(lateFrom), ceil(lateTo)
		n, err := j.compute(ctx, from, lto, computedAt)
		if err != nil {
			return err
		}
		rows += n
		attrs = append(attrs, "lateFrom", from, "lateTo", lto)
	}

	n, err := j.compute(ctx, recentFrom, to, computedAt)
	if err != nil {
		return err
	}
	rows += n
	attrs = append(attrs, "recentFrom", recentFrom, "to", to, "rows", rows)
	j.log.Info("node cost computed", attrs...)
	return nil
}

// backfill runs ComputeNodeCost over [from, to) newest chunk first.
// Then min(window_start) of node_cost moves back only as the gap is filled, so a failed run can resume.
func (j *NodeCostJob) backfill(ctx context.Context, from, to, computedAt time.Time) (int64, error) {
	var total int64
	for to.After(from) {
		start := to.Add(-maxChunk)
		if start.Before(from) {
			start = from
		}
		n, err := j.st.ComputeNodeCost(ctx, start, to, computedAt)
		if err != nil {
			return total, fmt.Errorf("compute node cost [%s, %s): %w", start.Format(time.RFC3339), to.Format(time.RFC3339), err)
		}
		total += n
		to = start
	}
	return total, nil
}

// compute runs ComputeNodeCost over [from, to) in steps of at most maxChunk and returns the row count.
func (j *NodeCostJob) compute(ctx context.Context, from, to, computedAt time.Time) (int64, error) {
	var total int64
	for from.Before(to) {
		end := from.Add(maxChunk)
		if end.After(to) {
			end = to
		}
		n, err := j.st.ComputeNodeCost(ctx, from, end, computedAt)
		if err != nil {
			return total, fmt.Errorf("compute node cost [%s, %s): %w", from.Format(time.RFC3339), end.Format(time.RFC3339), err)
		}
		total += n
		from = end
	}
	return total, nil
}

func floor(t time.Time) time.Time { return t.UTC().Truncate(alignStep) }

func ceil(t time.Time) time.Time {
	f := floor(t)
	if f.Equal(t) {
		return f
	}
	return f.Add(alignStep)
}
