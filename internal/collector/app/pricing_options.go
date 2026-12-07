package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/collector/costs"
	"github.com/lablabs/cost-collector/internal/collector/jobs"
	"github.com/lablabs/cost-collector/internal/collector/pricing"
	"github.com/lablabs/cost-collector/internal/collector/pricing/clickhouse"
	"github.com/lablabs/cost-collector/internal/collector/store"
)

// spotOverlap is the time before the latest stored spot price where the next spot run starts.
const spotOverlap = time.Hour

// maxSpotInitialLookback is the largest --pricing-spot-initial-lookback (90 days, the spot price history limit of AWS).
const maxSpotInitialLookback = 2160 * time.Hour

var (
	// regionRe matches an AWS region name, for example eu-west-1 or us-gov-west-1.
	regionRe = regexp.MustCompile(`^[a-z]{2}(-gov)?-[a-z]+-\d$`)
)

// PricingOptions holds the settings of the price jobs.
type PricingOptions struct {
	Enabled                  bool
	Regions                  []string
	SpotSchedule             string
	SpotInitialLookback      time.Duration
	SpotProductDescriptions  []string
	OnDemandSchedule         string
	OnDemandOperatingSystems []string
	OnDemandBaseURL          string
	EC2Endpoint              string
	JobTimeout               time.Duration
}

// addPricingFlags registers the flags of the price jobs. The --clickhouse-* flags come from store.Options.
func (o *Options) addPricingFlags(fs *pflag.FlagSet) {
	p := &o.Pricing
	fs.BoolVar(&p.Enabled, "pricing-enabled", p.Enabled,
		"Turn on the EC2 price jobs. Needs --pricing-regions and --clickhouse-url.")
	fs.StringSliceVar(&p.Regions, "pricing-regions", p.Regions,
		"AWS regions to load prices for, for example eu-west-1. Repeat the flag or separate the regions with commas.")
	fs.StringVar(&p.SpotSchedule, "pricing-spot-schedule", p.SpotSchedule,
		"Cron schedule of the spot price job: 6 fields with seconds first, or @every <duration>.")
	fs.DurationVar(&p.SpotInitialLookback, "pricing-spot-initial-lookback", p.SpotInitialLookback,
		"Start point of the spot price job when the store has no spot price for a region. Max 2160h (90 days).")
	fs.StringSliceVar(&p.SpotProductDescriptions, "pricing-spot-product-descriptions", p.SpotProductDescriptions,
		"Spot product descriptions to load, for example Linux/UNIX. Repeat the flag or separate the values with commas.")
	fs.StringVar(&p.OnDemandSchedule, "pricing-ondemand-schedule", p.OnDemandSchedule,
		"Cron schedule of the on-demand price job: 6 fields with seconds first, or @every <duration>.")
	fs.StringSliceVar(&p.OnDemandOperatingSystems, "pricing-ondemand-operating-systems", p.OnDemandOperatingSystems,
		"Operating systems of the on-demand prices, for example Linux. Repeat the flag or separate the values with commas.")
	fs.StringVar(&p.OnDemandBaseURL, "pricing-ondemand-base-url", p.OnDemandBaseURL,
		"Base URL of the AWS Price List bulk files (http or https).")
	fs.StringVar(&p.EC2Endpoint, "pricing-ec2-endpoint", p.EC2Endpoint,
		"EC2 API endpoint URL (http or https). Empty means the AWS endpoint of each region.")
	fs.DurationVar(&p.JobTimeout, "pricing-job-timeout", p.JobTimeout, "Maximum run time of each job run. The price jobs and the node cost job use it.")
}

// validate returns all problems in the pricing and ClickHouse settings. It checks nothing when the price jobs are off.
func (p *PricingOptions) validate(c store.Options) []error {
	if !p.Enabled {
		return nil
	}
	var errs []error
	if len(p.Regions) == 0 {
		errs = append(errs, errors.New("--pricing-enabled needs --pricing-regions"))
	}
	for _, r := range p.Regions {
		if !regionRe.MatchString(r) {
			errs = append(errs, fmt.Errorf("invalid --pricing-regions %q: use an AWS region name, for example eu-west-1", r))
		}
	}
	// store.Options.Validate checks the form of the --clickhouse-* flags.
	if c.URL == "" {
		errs = append(errs, errors.New("--pricing-enabled needs --clickhouse-url"))
	}
	if err := jobs.ValidateCron(p.SpotSchedule); err != nil {
		errs = append(errs, fmt.Errorf("invalid --pricing-spot-schedule: %w", err))
	}
	if err := jobs.ValidateCron(p.OnDemandSchedule); err != nil {
		errs = append(errs, fmt.Errorf("invalid --pricing-ondemand-schedule: %w", err))
	}
	if p.SpotInitialLookback <= 0 || p.SpotInitialLookback > maxSpotInitialLookback {
		errs = append(errs, fmt.Errorf("invalid --pricing-spot-initial-lookback %s: use a value above 0 and not above %s",
			p.SpotInitialLookback, maxSpotInitialLookback))
	}
	if p.JobTimeout <= 0 {
		errs = append(errs, errors.New("--pricing-job-timeout must be positive"))
	}
	if len(p.SpotProductDescriptions) == 0 || slices.Contains(p.SpotProductDescriptions, "") {
		errs = append(errs, errors.New("--pricing-spot-product-descriptions needs at least one value and no empty values"))
	}
	if len(p.OnDemandOperatingSystems) == 0 || slices.Contains(p.OnDemandOperatingSystems, "") {
		errs = append(errs, errors.New("--pricing-ondemand-operating-systems needs at least one value and no empty values"))
	}
	if err := validateHTTPURL("--pricing-ondemand-base-url", p.OnDemandBaseURL); err != nil {
		errs = append(errs, err)
	}
	if p.EC2Endpoint != "" {
		if err := validateHTTPURL("--pricing-ec2-endpoint", p.EC2Endpoint); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// validateHTTPURL checks that raw is an http or https URL with a host. The errors show only the redacted URL.
func validateHTTPURL(flag, raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return fmt.Errorf("invalid %s: cannot parse the URL; use https://<host>", flag)
	case (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "":
		return fmt.Errorf("invalid %s %q: use https://<host> or http://<host>", flag, u.Redacted())
	}
	return nil
}

// schedules returns the schedules of the jobs and a function that closes the price store.
// ch is the parsed --clickhouse-* setting; the price store uses the same server, database and credentials as the report writer.
// The node cost job runs when cs is not nil; the caller owns cs. The price jobs run when --pricing-enabled is set.
// Call it after Validate.
func (o *Options) schedules(ctx context.Context, log logr.Logger, ch store.Config, cs *costs.Store) ([]jobs.Schedule, func() error, error) {
	var out []jobs.Schedule
	if cs != nil {
		job := costs.NewNodeCostJob(costs.JobConfig{RecomputePeriod: o.Cost.RecomputePeriod}, cs, time.Now, log.WithName("node-cost"))
		out = append(out, jobs.Schedule{Job: job, Cron: o.Cost.Schedule})
	}
	p := o.Pricing
	if !p.Enabled {
		return out, func() error { return nil }, nil
	}
	ec2Clients, err := pricing.NewEC2Clients(ctx, p.EC2Endpoint)
	if err != nil {
		return nil, nil, err
	}
	prices := clickhouse.New(ch, log.WithName("clickhouse"))
	spot := pricing.NewSpotJob(pricing.SpotConfig{
		Regions:             p.Regions,
		ProductDescriptions: p.SpotProductDescriptions,
		InitialLookback:     p.SpotInitialLookback,
		Overlap:             spotOverlap,
	}, ec2Clients, prices, time.Now, log.WithName("spot-prices"))
	// The job context limits each download; a client timeout would stop a large offer file.
	onDemand := pricing.NewOnDemandJob(pricing.OnDemandConfig{
		Regions:          p.Regions,
		OperatingSystems: p.OnDemandOperatingSystems,
		BaseURL:          p.OnDemandBaseURL,
	}, &http.Client{}, prices, time.Now, log.WithName("ondemand-prices"))
	out = append(out,
		jobs.Schedule{Job: spot, Cron: p.SpotSchedule},
		jobs.Schedule{Job: onDemand, Cron: p.OnDemandSchedule})
	return out, prices.Close, nil
}
