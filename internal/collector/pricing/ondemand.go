package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-logr/logr"
)

// OnDemandConfig holds the settings of the on-demand job.
type OnDemandConfig struct {
	Regions          []string
	OperatingSystems []string // e.g. "Linux"
	BaseURL          string   // https://pricing.us-east-1.amazonaws.com
}

// OnDemandJob loads EC2 on-demand list prices of each region into a PriceStore.
type OnDemandJob struct {
	cfg   OnDemandConfig
	hc    *http.Client
	store PriceStore
	now   func() time.Time
	log   logr.Logger
}

// NewOnDemandJob returns an on-demand job that downloads the AWS price list over hc.
func NewOnDemandJob(cfg OnDemandConfig, hc *http.Client, store PriceStore, now func() time.Time, log logr.Logger) *OnDemandJob {
	return &OnDemandJob{cfg: cfg, hc: hc, store: store, now: now, log: log}
}

// Name returns the job name, which is a NATS subject token.
func (j *OnDemandJob) Name() string { return "ondemand-prices" }

// Run loads the on-demand prices of all regions and returns the joined errors of the failed regions.
func (j *OnDemandJob) Run(ctx context.Context) error {
	index, err := j.regionIndex(ctx)
	if err != nil {
		return fmt.Errorf("region index: %w", err)
	}
	var errs []error
	for _, region := range j.cfg.Regions {
		if err := j.runRegion(ctx, region, index); err != nil {
			j.log.Error(err, "on-demand prices failed", "region", region)
			errs = append(errs, fmt.Errorf("region %s: %w", region, err))
		}
	}
	return errors.Join(errs...)
}

func (j *OnDemandJob) regionIndex(ctx context.Context) (map[string]string, error) {
	body, err := j.get(ctx, "/offers/v1.0/aws/AmazonEC2/current/region_index.json")
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var idx struct {
		Regions map[string]struct {
			CurrentVersionURL string `json:"currentVersionUrl"`
		} `json:"regions"`
	}
	if err := json.NewDecoder(body).Decode(&idx); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	urls := make(map[string]string, len(idx.Regions))
	for r, v := range idx.Regions {
		urls[r] = v.CurrentVersionURL
	}
	return urls, nil
}

func (j *OnDemandJob) runRegion(ctx context.Context, region string, index map[string]string) error {
	versionURL, ok := index[region]
	if !ok {
		return errors.New("region not in price list index")
	}
	pub, err := PublicationID(versionURL)
	if err != nil {
		return err
	}
	stored, ok, err := j.store.OnDemandPublication(ctx, region)
	if err != nil {
		return fmt.Errorf("stored publication: %w", err)
	}
	if ok && stored == pub {
		j.log.Info("on-demand prices unchanged", "region", region, "publication", pub)
		return nil
	}
	body, err := j.get(ctx, versionURL)
	if err != nil {
		return err
	}
	defer body.Close()
	rows, err := ParseOffer(body, region, pub, j.cfg.OperatingSystems, j.now())
	if err != nil {
		return fmt.Errorf("parse offer: %w", err)
	}
	if len(rows) == 0 {
		return fmt.Errorf("no prices for publication %s matched operating systems %q", pub, j.cfg.OperatingSystems)
	}
	if err := j.store.InsertOnDemandPrices(ctx, rows); err != nil {
		return fmt.Errorf("insert on-demand prices: %w", err)
	}
	j.log.Info("on-demand prices loaded", "region", region, "publication", pub, "rows", len(rows))
	return nil
}

func (j *OnDemandJob) get(ctx context.Context, path string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(j.cfg.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := j.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("get %s: status %s", path, resp.Status)
	}
	return resp.Body, nil
}
