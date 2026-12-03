package pricing

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/go-logr/logr"
)

// EC2API is the part of the EC2 client that the spot job uses. *ec2.Client implements it.
type EC2API interface {
	ec2.DescribeSpotPriceHistoryAPIClient
	DescribeAvailabilityZones(ctx context.Context, in *ec2.DescribeAvailabilityZonesInput, opts ...func(*ec2.Options)) (*ec2.DescribeAvailabilityZonesOutput, error)
}

// SpotConfig holds the settings of the spot job.
type SpotConfig struct {
	Regions             []string
	ProductDescriptions []string
	InitialLookback     time.Duration
	Overlap             time.Duration
}

// SpotJob loads EC2 spot prices of each region into a PriceStore.
type SpotJob struct {
	cfg    SpotConfig
	client func(region string) EC2API
	store  PriceStore
	now    func() time.Time
	log    logr.Logger
}

// NewSpotJob returns a spot job that builds one EC2 client for each region.
func NewSpotJob(cfg SpotConfig, client func(region string) EC2API, store PriceStore, now func() time.Time, log logr.Logger) *SpotJob {
	return &SpotJob{cfg: cfg, client: client, store: store, now: now, log: log}
}

// Name returns the job name, which is a NATS subject token.
func (j *SpotJob) Name() string { return "spot-prices" }

// Run loads the spot prices of all regions and returns the joined errors of the failed regions.
func (j *SpotJob) Run(ctx context.Context) error {
	var errs []error
	for _, region := range j.cfg.Regions {
		if err := j.runRegion(ctx, region); err != nil {
			j.log.Error(err, "spot prices failed", "region", region)
			errs = append(errs, fmt.Errorf("region %s: %w", region, err))
		}
	}
	return errors.Join(errs...)
}

func (j *SpotJob) runRegion(ctx context.Context, region string) error {
	client := j.client(region)
	zones, err := client.DescribeAvailabilityZones(ctx, &ec2.DescribeAvailabilityZonesInput{})
	if err != nil {
		return fmt.Errorf("describe availability zones: %w", err)
	}
	azIDs := make(map[string]string, len(zones.AvailabilityZones))
	ids := make([]string, 0, len(zones.AvailabilityZones))
	for _, z := range zones.AvailabilityZones {
		azIDs[aws.ToString(z.ZoneName)] = aws.ToString(z.ZoneId)
		ids = append(ids, aws.ToString(z.ZoneId))
	}
	sort.Strings(ids)
	j.log.Info("spot AZ coverage", "region", region, "azIds", ids)

	now := j.now()
	start := now.Add(-j.cfg.InitialLookback)
	latest, ok, err := j.store.LatestSpotTime(ctx, region)
	if err != nil {
		return fmt.Errorf("latest spot time: %w", err)
	}
	if ok {
		start = latest.Add(-j.cfg.Overlap)
	}

	pager := ec2.NewDescribeSpotPriceHistoryPaginator(client, &ec2.DescribeSpotPriceHistoryInput{
		StartTime:           aws.Time(start),
		EndTime:             aws.Time(now),
		ProductDescriptions: j.cfg.ProductDescriptions,
	})
	var rows []SpotPrice
	skipped := 0
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("describe spot price history: %w", err)
		}
		for _, p := range page.SpotPriceHistory {
			id, known := azIDs[aws.ToString(p.AvailabilityZone)]
			if !known {
				skipped++
				continue
			}
			rows = append(rows, toSpotPrice(region, id, p, now))
		}
	}
	if skipped > 0 {
		j.log.Info("spot rows skipped, AZ not visible to the account", "region", region, "count", skipped)
	}
	if err := j.store.InsertSpotPrices(ctx, rows); err != nil {
		return fmt.Errorf("insert spot prices: %w", err)
	}
	return nil
}

func toSpotPrice(region, azID string, p types.SpotPrice, now time.Time) SpotPrice {
	return SpotPrice{
		Region: region, AZID: azID, InstanceType: string(p.InstanceType),
		ProductDescription: string(p.ProductDescription), Timestamp: aws.ToTime(p.Timestamp),
		PricePerHour: aws.ToString(p.SpotPrice), FetchedAt: now,
	}
}

// NewEC2Clients loads the default AWS config once and returns a function that builds one cached EC2 client for each region.
func NewEC2Clients(ctx context.Context, endpoint string) (func(region string) EC2API, error) {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}
	var mu sync.Mutex
	cache := map[string]EC2API{}
	return func(region string) EC2API {
		mu.Lock()
		defer mu.Unlock()
		if c, ok := cache[region]; ok {
			return c
		}
		c := ec2.NewFromConfig(cfg, func(o *ec2.Options) {
			o.Region = region
			if endpoint != "" {
				o.BaseEndpoint = aws.String(endpoint)
			}
		})
		cache[region] = c
		return c
	}, nil
}
