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

	"github.com/lablabs/cost-collector/internal/collector/jobs"
	"github.com/lablabs/cost-collector/internal/collector/pricing"
	"github.com/lablabs/cost-collector/internal/collector/pricing/clickhouse"
)

// spotOverlap is the time before the latest stored spot price where the next spot run starts.
const spotOverlap = time.Hour

// maxSpotInitialLookback is the largest --pricing-spot-initial-lookback (90 days, the spot price history limit of AWS).
const maxSpotInitialLookback = 2160 * time.Hour

var (
	// regionRe matches an AWS region name, for example eu-west-1 or us-gov-west-1.
	regionRe = regexp.MustCompile(`^[a-z]{2}(-gov)?-[a-z]+-\d$`)
	// databaseRe matches a ClickHouse database name that the store accepts.
	databaseRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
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

// ClickHouseOptions holds the connection settings of the ClickHouse price store.
type ClickHouseOptions struct {
	URL          string
	Database     string
	Username     string
	PasswordFile string
}

// addPricingFlags registers the flags of the price jobs and the ClickHouse store.
func (o *Options) addPricingFlags(fs *pflag.FlagSet) {
	p, c := &o.Pricing, &o.ClickHouse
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
	fs.DurationVar(&p.JobTimeout, "pricing-job-timeout", p.JobTimeout, "Maximum run time of one price job.")
	fs.StringVar(&c.URL, "clickhouse-url", c.URL,
		"ClickHouse native protocol URL without credentials, for example clickhouse://clickhouse:9000.")
	fs.StringVar(&c.Database, "clickhouse-database", c.Database,
		"ClickHouse database of the price tables. The database must exist. The collector creates the tables.")
	fs.StringVar(&c.Username, "clickhouse-username", c.Username, "ClickHouse user name.")
	fs.StringVar(&c.PasswordFile, "clickhouse-password-file", c.PasswordFile,
		"File with the ClickHouse password. Empty means no password.")
}

// validate returns all problems in the pricing and ClickHouse settings. It checks nothing when the price jobs are off.
func (p *PricingOptions) validate(c ClickHouseOptions) []error {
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
	if c.URL == "" {
		errs = append(errs, errors.New("--pricing-enabled needs --clickhouse-url"))
	} else if err := validateClickHouseURL(c.URL); err != nil {
		errs = append(errs, err)
	}
	if !databaseRe.MatchString(c.Database) {
		errs = append(errs, fmt.Errorf("invalid --clickhouse-database %q: use letters, digits and _ only", c.Database))
	}
	if c.Username == "" {
		errs = append(errs, errors.New("--clickhouse-username must not be empty"))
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

// validateClickHouseURL checks a --clickhouse-url. The errors show only the redacted URL, so a password does not reach the log.
func validateClickHouseURL(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return errors.New("invalid --clickhouse-url: cannot parse the URL; use clickhouse://<host>:<port>")
	case u.User != nil:
		return fmt.Errorf("invalid --clickhouse-url %q: remove the credentials; use --clickhouse-username and --clickhouse-password-file",
			u.Redacted())
	case u.Scheme != "clickhouse" || u.Hostname() == "":
		return fmt.Errorf("invalid --clickhouse-url %q: use clickhouse://<host>:<port>", u.Redacted())
	}
	return nil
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

// schedules returns the schedules of the price jobs and a function that closes their store.
// It returns no schedules and a no-op close function when the price jobs are off. Call it after Validate.
func (o *Options) schedules(ctx context.Context, log logr.Logger) ([]jobs.Schedule, func() error, error) {
	p := o.Pricing
	if !p.Enabled {
		return nil, func() error { return nil }, nil
	}
	ec2Clients, err := pricing.NewEC2Clients(ctx, p.EC2Endpoint)
	if err != nil {
		return nil, nil, err
	}
	store := clickhouse.New(clickhouse.Config{
		URL:          o.ClickHouse.URL,
		Database:     o.ClickHouse.Database,
		Username:     o.ClickHouse.Username,
		PasswordFile: o.ClickHouse.PasswordFile,
	}, log.WithName("clickhouse"))
	spot := pricing.NewSpotJob(pricing.SpotConfig{
		Regions:             p.Regions,
		ProductDescriptions: p.SpotProductDescriptions,
		InitialLookback:     p.SpotInitialLookback,
		Overlap:             spotOverlap,
	}, ec2Clients, store, time.Now, log.WithName("spot-prices"))
	// The job context limits each download; a client timeout would stop a large offer file.
	onDemand := pricing.NewOnDemandJob(pricing.OnDemandConfig{
		Regions:          p.Regions,
		OperatingSystems: p.OnDemandOperatingSystems,
		BaseURL:          p.OnDemandBaseURL,
	}, &http.Client{}, store, time.Now, log.WithName("ondemand-prices"))
	return []jobs.Schedule{
		{Job: spot, Cron: p.SpotSchedule},
		{Job: onDemand, Cron: p.OnDemandSchedule},
	}, store.Close, nil
}
