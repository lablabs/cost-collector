package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/collector/store"
)

// validPricing sets a full valid pricing configuration on o.
func validPricing(o *Options) {
	o.Pricing.Enabled = true
	o.Pricing.Regions = []string{"eu-west-1", "us-gov-west-1"}
	o.Pricing.EC2Endpoint = "http://127.0.0.1:4566"
	o.ClickHouse.URL = "clickhouse://clickhouse:9000"
}

func TestValidatePricing(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"valid full set", func(o *Options) {}, ""},
		{"no regions", func(o *Options) { o.Pricing.Regions = nil }, "--pricing-regions"},
		{"bad region", func(o *Options) { o.Pricing.Regions = []string{"eu-west-1", "EU-WEST-1"} }, "--pricing-regions"},
		{"region without number", func(o *Options) { o.Pricing.Regions = []string{"eu-west"} }, "--pricing-regions"},
		{"no ClickHouse URL", func(o *Options) { o.ClickHouse.URL = "" }, "--clickhouse-url"},
		{"ClickHouse URL wrong scheme", func(o *Options) { o.ClickHouse.URL = "ftp://clickhouse:8123" }, "--clickhouse-url"},
		{"ClickHouse URL http", func(o *Options) { o.ClickHouse.URL = "http://clickhouse:8123" }, ""},
		{"ClickHouse URL without host", func(o *Options) { o.ClickHouse.URL = "clickhouse://" }, "--clickhouse-url"},
		{"ClickHouse URL does not parse", func(o *Options) { o.ClickHouse.URL = "clickhouse://a:bad port" }, "--clickhouse-url"},
		{"ClickHouse URL with credentials", func(o *Options) { o.ClickHouse.URL = "clickhouse://u:p@clickhouse:9000" }, "--clickhouse-url"},
		{"bad database", func(o *Options) { o.ClickHouse.Database = "cost;drop" }, "--clickhouse-database"},
		{"empty username", func(o *Options) { o.ClickHouse.Username = "" }, ""},
		{"bad spot schedule", func(o *Options) { o.Pricing.SpotSchedule = "0 5 * * *" }, "--pricing-spot-schedule"},
		{"bad on-demand schedule", func(o *Options) { o.Pricing.OnDemandSchedule = "every day" }, "--pricing-ondemand-schedule"},
		{"zero lookback", func(o *Options) { o.Pricing.SpotInitialLookback = 0 }, "--pricing-spot-initial-lookback"},
		{"lookback over 90 days", func(o *Options) { o.Pricing.SpotInitialLookback = 2161 * time.Hour }, "--pricing-spot-initial-lookback"},
		{"lookback of 90 days", func(o *Options) { o.Pricing.SpotInitialLookback = 2160 * time.Hour }, ""},
		{"zero job timeout", func(o *Options) { o.Pricing.JobTimeout = 0 }, "--pricing-job-timeout"},
		{"no product descriptions", func(o *Options) { o.Pricing.SpotProductDescriptions = nil }, "--pricing-spot-product-descriptions"},
		{"empty product description", func(o *Options) { o.Pricing.SpotProductDescriptions = []string{""} }, "--pricing-spot-product-descriptions"},
		{"no operating systems", func(o *Options) { o.Pricing.OnDemandOperatingSystems = nil }, "--pricing-ondemand-operating-systems"},
		{"empty operating system", func(o *Options) { o.Pricing.OnDemandOperatingSystems = []string{""} }, "--pricing-ondemand-operating-systems"},
		{"base URL wrong scheme", func(o *Options) { o.Pricing.OnDemandBaseURL = "ftp://pricing" }, "--pricing-ondemand-base-url"},
		{"base URL without host", func(o *Options) { o.Pricing.OnDemandBaseURL = "https://" }, "--pricing-ondemand-base-url"},
		{"base URL http", func(o *Options) { o.Pricing.OnDemandBaseURL = "http://127.0.0.1:8080" }, ""},
		{"EC2 endpoint wrong scheme", func(o *Options) { o.Pricing.EC2Endpoint = "ec2.local" }, "--pricing-ec2-endpoint"},
		{"no EC2 endpoint", func(o *Options) { o.Pricing.EC2Endpoint = "" }, ""},
		{"disabled with garbage", func(o *Options) {
			o.Pricing = PricingOptions{Regions: []string{"bad"}, SpotSchedule: "x", OnDemandSchedule: "y",
				SpotInitialLookback: -1, OnDemandBaseURL: "ftp://x", EC2Endpoint: "x"}
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			validPricing(o)
			tt.mutate(o)
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateClickHouseURLHidesSecrets(t *testing.T) {
	for _, u := range []string{"clickhouse://u:secret@ch:9000", "http://u:secret@ch:8123", "clickhouse://u:secret@ch:bad port"} {
		o := NewOptions()
		validPricing(o)
		o.ClickHouse.URL = u
		err := o.Validate()
		if err == nil || !strings.Contains(err.Error(), "--clickhouse-url") {
			t.Fatalf("URL %q: Validate() = %v, want a --clickhouse-url error", u, err)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("URL %q: error %q contains the password", u, err)
		}
	}
}

func TestPricingDefaults(t *testing.T) {
	o := NewOptions()
	wantP := PricingOptions{
		SpotSchedule:             "0 5 * * * *",
		SpotInitialLookback:      24 * time.Hour,
		SpotProductDescriptions:  []string{"Linux/UNIX"},
		OnDemandSchedule:         "0 0 */6 * * *",
		OnDemandOperatingSystems: []string{"Linux"},
		OnDemandBaseURL:          "https://pricing.us-east-1.amazonaws.com",
		JobTimeout:               30 * time.Minute,
	}
	if !reflect.DeepEqual(o.Pricing, wantP) {
		t.Errorf("Pricing defaults = %+v, want %+v", o.Pricing, wantP)
	}
	wantC := store.NewOptions()
	if !reflect.DeepEqual(o.ClickHouse, wantC) {
		t.Errorf("ClickHouse defaults = %+v, want %+v", o.ClickHouse, wantC)
	}
}

func TestPricingFlagsAndEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_PRICING_REGIONS", "eu-west-1,us-east-1")
	cmd := NewRootCommand()
	serve, _, err := cmd.Find([]string{"serve"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"pricing-enabled", "pricing-regions", "pricing-spot-schedule", "pricing-spot-initial-lookback",
		"pricing-spot-product-descriptions", "pricing-ondemand-schedule", "pricing-ondemand-operating-systems",
		"pricing-ondemand-base-url", "pricing-ec2-endpoint", "pricing-job-timeout", "clickhouse-url",
		"clickhouse-database", "clickhouse-username", "clickhouse-password-file"} {
		if serve.Flags().Lookup(f) == nil {
			t.Errorf("serve has no flag --%s", f)
		}
	}
	// Validation fails on the missing ClickHouse URL, after the env is bound.
	_, err = execute(context.Background(), t, "serve", "--pricing-enabled")
	if err == nil || strings.Contains(err.Error(), "--pricing-regions") || !strings.Contains(err.Error(), "--clickhouse-url") {
		t.Fatalf("error = %v, want only the --clickhouse-url error", err)
	}
}

// fakeEC2 returns a server that answers DescribeAvailabilityZones with one AZ for each call.
func fakeEC2(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("Action") != "DescribeAvailabilityZones" {
			http.Error(w, "unexpected action "+r.Form.Get("Action"), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		_, _ = w.Write([]byte(`<DescribeAvailabilityZonesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">
<requestId>r1</requestId><availabilityZoneInfo><item><zoneName>eu-west-1a</zoneName><zoneId>euw1-az1</zoneId>
<regionName>eu-west-1</regionName></item></availabilityZoneInfo></DescribeAvailabilityZonesResponse>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestServeWithPricingSchedulesJobs(t *testing.T) {
	// Static fake credentials, so the SDK signs without IMDS or a profile.
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
	ec2 := fakeEC2(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	var out syncBuffer
	errc := make(chan error, 1)
	go func() {
		errc <- executeTo(ctx, &out, "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
			"--pricing-enabled", "--pricing-regions=eu-west-1", "--clickhouse-url=clickhouse://127.0.0.1:1",
			"--pricing-spot-schedule=@every 1s", "--pricing-ec2-endpoint="+ec2.URL)
	}()
	waitReady(t, addr, errc)
	deadline := time.Now().Add(20 * time.Second)
	for {
		log := out.String()
		if strings.Contains(log, `"job":"spot-prices"`) && strings.Contains(log, "job failed") && strings.Contains(log, "ClickHouse") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("log has no failed spot-prices run with a ClickHouse error:\n%s", log)
		}
		select {
		case err := <-errc:
			t.Fatalf("serve returned %v after a failed job, want it to keep serving", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", resp.StatusCode)
	}
	cancel()
	waitStopped(t, errc, 20*time.Second)
}

func TestSchedulesEmptyWhenPricingDisabled(t *testing.T) {
	o := NewOptions()
	s, closeStore, err := o.schedules(context.Background(), o.newLogger(&syncBuffer{}), store.Config{}, nil)
	if err != nil || len(s) != 0 {
		t.Fatalf("schedules() = %v, %v, want none", s, err)
	}
	if err := closeStore(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestPricingSharesStorageFlags(t *testing.T) {
	// One flag set: a second registration of a --clickhouse-* flag panics.
	fs := pflag.NewFlagSet("serve", pflag.ContinueOnError)
	o := NewOptions()
	o.AddServeFlags(fs)
	for _, f := range []string{"clickhouse-url", "clickhouse-database", "clickhouse-username", "clickhouse-username-file",
		"clickhouse-password", "clickhouse-password-file", "pricing-enabled"} {
		if fs.Lookup(f) == nil {
			t.Errorf("serve has no flag --%s", f)
		}
	}
	// The price jobs accept every storage setting: an HTTPS URL and the user name from a file.
	dir := t.TempDir()
	user, pw := filepath.Join(dir, "user"), filepath.Join(dir, "pw")
	for p, v := range map[string]string{user: "cost\n", pw: "secret\n"} {
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := fs.Parse([]string{"--pricing-enabled", "--pricing-regions=eu-west-1", "--clickhouse-url=https://ch:8443",
		"--clickhouse-username-file=" + user, "--clickhouse-password-file=" + pw}); err != nil {
		t.Fatal(err)
	}
	if err := o.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	cfg, err := o.ClickHouse.Config()
	if err != nil || cfg.Username != "cost" || cfg.Password != "secret" || cfg.Database != "k8s_cost" || !cfg.Secure {
		t.Fatalf("Config() = %+v, %v", cfg, err)
	}
}
