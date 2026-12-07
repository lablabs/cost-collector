package app

import (
	"fmt"
	"time"

	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/collector/api"
	"github.com/lablabs/cost-collector/internal/collector/costs"
	"github.com/lablabs/cost-collector/internal/collector/jobs"
)

// minCostRecomputePeriod is the smallest --cost-recompute-period: one report window.
const minCostRecomputePeriod = 15 * time.Minute

// CostOptions holds the settings of the node cost job. The job runs when --clickhouse-url is set.
type CostOptions struct {
	Schedule        string
	RecomputePeriod time.Duration
}

// addCostFlags registers the flags of the node cost job.
func (o *Options) addCostFlags(fs *pflag.FlagSet) {
	c := &o.Cost
	fs.StringVar(&c.Schedule, "cost-schedule", c.Schedule,
		"Cron schedule of the node cost job: 6 fields with seconds first, or @every <duration>. The job runs when --clickhouse-url is set.")
	fs.DurationVar(&c.RecomputePeriod, "cost-recompute-period", c.RecomputePeriod,
		"How far back each node cost run computes the 15-minute windows. Min 15m.")
}

// validate returns all problems in the cost settings.
func (c *CostOptions) validate() []error {
	var errs []error
	if err := jobs.ValidateCron(c.Schedule); err != nil {
		errs = append(errs, fmt.Errorf("invalid --cost-schedule: %w", err))
	}
	if c.RecomputePeriod < minCostRecomputePeriod {
		errs = append(errs, fmt.Errorf("invalid --cost-recompute-period %s: use %s or more", c.RecomputePeriod, minCostRecomputePeriod))
	}
	return errs
}

// costReader returns s as an api.CostReader, or an untyped nil when s is nil so the API answers 503.
func costReader(s *costs.Store) api.CostReader {
	if s == nil {
		return nil
	}
	return s
}
