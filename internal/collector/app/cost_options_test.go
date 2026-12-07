package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/collector/costs"
	"github.com/lablabs/cost-collector/internal/collector/store"
)

func TestCostOptionsValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(c *CostOptions)
		wantErr string
	}{
		{"defaults", func(c *CostOptions) {}, ""},
		{"bad cron", func(c *CostOptions) { c.Schedule = "5 * * * *" }, "--cost-schedule"},
		{"every", func(c *CostOptions) { c.Schedule = "@every 15m" }, ""},
		{"period below minimum", func(c *CostOptions) { c.RecomputePeriod = 14 * time.Minute }, "--cost-recompute-period"},
		{"period at minimum", func(c *CostOptions) { c.RecomputePeriod = 15 * time.Minute }, ""},
		{"zero period", func(c *CostOptions) { c.RecomputePeriod = 0 }, "--cost-recompute-period"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			tt.mutate(&o.Cost)
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want error with %q", err, tt.wantErr)
			}
		})
	}
}

func TestCostFlagsAndDefaults(t *testing.T) {
	fs := pflag.NewFlagSet("serve", pflag.ContinueOnError)
	o := NewOptions()
	o.AddServeFlags(fs)
	for flag, def := range map[string]string{"cost-schedule": "0 5,20,35,50 * * * *", "cost-recompute-period": "2h0m0s"} {
		f := fs.Lookup(flag)
		if f == nil || f.DefValue != def {
			t.Errorf("flag --%s = %+v, want default %q", flag, f, def)
		}
	}
}

func TestSchedulesWithClickHouse(t *testing.T) {
	o := NewOptions()
	log := o.newLogger(&syncBuffer{})
	cs := costs.New(store.Config{}, log)
	s, closeStore, err := o.schedules(context.Background(), log, store.Config{}, cs)
	if err != nil {
		t.Fatalf("schedules() = %v", err)
	}
	if len(s) != 1 || s[0].Job.Name() != "node-cost" || s[0].Cron != "0 5,20,35,50 * * * *" {
		t.Fatalf("schedules() = %+v, want the node-cost job with the default cron", s)
	}
	if err := closeStore(); err != nil {
		t.Fatalf("close: %v", err)
	}
	s, _, err = o.schedules(context.Background(), log, store.Config{}, nil)
	if err != nil || len(s) != 0 {
		t.Fatalf("schedules() without ClickHouse = %v, %v, want none", s, err)
	}
}

func TestCostReaderNil(t *testing.T) {
	if r := costReader(nil); r != nil {
		t.Fatalf("costReader(nil) = %#v, want an untyped nil", r)
	}
	if r := costReader(costs.New(store.Config{}, o0Log())); r == nil {
		t.Fatal("costReader(store) = nil")
	}
}

func o0Log() (l logr.Logger) { return NewOptions().newLogger(&syncBuffer{}) }
