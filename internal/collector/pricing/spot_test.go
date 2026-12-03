package pricing

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/go-logr/logr"
)

var testNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func zone(name, id string) types.AvailabilityZone {
	return types.AvailabilityZone{ZoneName: aws.String(name), ZoneId: aws.String(id)}
}

func spotRow(az, price string, ts time.Time) types.SpotPrice {
	return types.SpotPrice{
		AvailabilityZone: aws.String(az), InstanceType: types.InstanceTypeM5Large,
		ProductDescription: types.RIProductDescriptionLinuxUnix, SpotPrice: aws.String(price), Timestamp: aws.Time(ts),
	}
}

func newJob(store PriceStore, clients map[string]*fakeEC2, regions ...string) *SpotJob {
	cfg := SpotConfig{
		Regions: regions, ProductDescriptions: []string{"Linux/UNIX"},
		InitialLookback: 24 * time.Hour, Overlap: time.Hour,
	}
	return NewSpotJob(cfg, func(r string) EC2API { return clients[r] }, store, func() time.Time { return testNow }, logr.Discard())
}

func euClient(pages ...[]types.SpotPrice) *fakeEC2 {
	return &fakeEC2{zones: []types.AvailabilityZone{zone("eu-west-1a", "euw1-az3"), zone("eu-west-1b", "euw1-az1")}, pages: pages}
}

func TestSpotJobName(t *testing.T) {
	if got := newJob(newFakeStore(), nil).Name(); got != "spot-prices" {
		t.Fatalf("Name = %q", got)
	}
}

func TestSpotJobEmptyStoreUsesLookback(t *testing.T) {
	c := euClient([]types.SpotPrice{})
	if err := newJob(newFakeStore(), map[string]*fakeEC2{"eu-west-1": c}, "eu-west-1").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	in := c.inputs[0]
	if !in.StartTime.Equal(testNow.Add(-24*time.Hour)) || !in.EndTime.Equal(testNow) {
		t.Fatalf("start %v end %v", in.StartTime, in.EndTime)
	}
	if len(in.ProductDescriptions) != 1 || in.ProductDescriptions[0] != "Linux/UNIX" {
		t.Fatalf("descriptions %v", in.ProductDescriptions)
	}
}

func TestSpotJobContinuesFromLatest(t *testing.T) {
	store := newFakeStore()
	latest := testNow.Add(-3 * time.Hour)
	store.latest["eu-west-1"] = latest
	c := euClient([]types.SpotPrice{})
	if err := newJob(store, map[string]*fakeEC2{"eu-west-1": c}, "eu-west-1").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.inputs[0].StartTime.Equal(latest.Add(-time.Hour)) {
		t.Fatalf("start %v", c.inputs[0].StartTime)
	}
}

func TestSpotJobMapsAZToID(t *testing.T) {
	ts := testNow.Add(-time.Hour)
	store := newFakeStore()
	c := euClient([]types.SpotPrice{spotRow("eu-west-1a", "0.0412000", ts)})
	if err := newJob(store, map[string]*fakeEC2{"eu-west-1": c}, "eu-west-1").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := SpotPrice{Region: "eu-west-1", AZID: "euw1-az3", InstanceType: "m5.large", ProductDescription: "Linux/UNIX",
		Timestamp: ts, PricePerHour: "0.0412000", FetchedAt: testNow}
	got, ok := store.spot[spotKey{"eu-west-1", "euw1-az3", "m5.large", "Linux/UNIX", ts}]
	if !ok || got != want {
		t.Fatalf("got %+v ok %v", got, ok)
	}
}

func TestSpotJobPaginates(t *testing.T) {
	store := newFakeStore()
	c := euClient(
		[]types.SpotPrice{spotRow("eu-west-1a", "0.04", testNow.Add(-time.Hour))},
		[]types.SpotPrice{spotRow("eu-west-1b", "0.05", testNow.Add(-2*time.Hour))},
	)
	if err := newJob(store, map[string]*fakeEC2{"eu-west-1": c}, "eu-west-1").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.spot) != 2 {
		t.Fatalf("rows %d", len(store.spot))
	}
}

func TestSpotJobSkipsUnknownAZ(t *testing.T) {
	store := newFakeStore()
	c := euClient([]types.SpotPrice{
		spotRow("eu-west-1z", "0.04", testNow.Add(-time.Hour)),
		spotRow("eu-west-1a", "0.05", testNow.Add(-time.Hour)),
	})
	if err := newJob(store, map[string]*fakeEC2{"eu-west-1": c}, "eu-west-1").Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.spot) != 1 {
		t.Fatalf("rows %d", len(store.spot))
	}
}

func TestSpotJobRegionErrorContinues(t *testing.T) {
	store := newFakeStore()
	bad := &fakeEC2{zonesErr: context.DeadlineExceeded}
	good := euClient([]types.SpotPrice{spotRow("eu-west-1a", "0.04", testNow.Add(-time.Hour))})
	err := newJob(store, map[string]*fakeEC2{"us-east-1": bad, "eu-west-1": good}, "us-east-1", "eu-west-1").Run(context.Background())
	if err == nil || !contains(err.Error(), "us-east-1") {
		t.Fatalf("err %v", err)
	}
	if len(store.spot) != 1 {
		t.Fatalf("rows %d", len(store.spot))
	}
}

func TestSpotJobTwiceSameRows(t *testing.T) {
	store := newFakeStore()
	c := euClient([]types.SpotPrice{spotRow("eu-west-1a", "0.04", testNow.Add(-time.Hour))})
	j := newJob(store, map[string]*fakeEC2{"eu-west-1": c}, "eu-west-1")
	for range 2 {
		c.inputs = nil
		if err := j.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(store.spot) != 1 {
		t.Fatalf("rows %d", len(store.spot))
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
