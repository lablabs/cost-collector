package pricing

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

type fakeEC2 struct {
	zones    []types.AvailabilityZone
	zonesErr error
	pages    [][]types.SpotPrice
	inputs   []*ec2.DescribeSpotPriceHistoryInput
}

func (f *fakeEC2) DescribeAvailabilityZones(context.Context, *ec2.DescribeAvailabilityZonesInput, ...func(*ec2.Options)) (*ec2.DescribeAvailabilityZonesOutput, error) {
	if f.zonesErr != nil {
		return nil, f.zonesErr
	}
	return &ec2.DescribeAvailabilityZonesOutput{AvailabilityZones: f.zones}, nil
}

func (f *fakeEC2) DescribeSpotPriceHistory(_ context.Context, in *ec2.DescribeSpotPriceHistoryInput, _ ...func(*ec2.Options)) (*ec2.DescribeSpotPriceHistoryOutput, error) {
	f.inputs = append(f.inputs, in)
	idx := 0
	if in.NextToken != nil {
		idx = int((*in.NextToken)[0] - '0')
	}
	if idx >= len(f.pages) {
		return nil, errors.New("no page")
	}
	out := &ec2.DescribeSpotPriceHistoryOutput{SpotPriceHistory: f.pages[idx]}
	if idx+1 < len(f.pages) {
		next := string(rune('0' + idx + 1))
		out.NextToken = &next
	}
	return out, nil
}

type spotKey struct {
	region, az, typ, desc string
	ts                    time.Time
}

type fakeStore struct {
	mu     sync.Mutex
	latest map[string]time.Time
	spot   map[spotKey]SpotPrice
	odPub  map[string]string
	od     []OnDemandPrice
}

func newFakeStore() *fakeStore {
	return &fakeStore{latest: map[string]time.Time{}, spot: map[spotKey]SpotPrice{}, odPub: map[string]string{}}
}

func (s *fakeStore) LatestSpotTime(_ context.Context, region string) (time.Time, bool, error) {
	t, ok := s.latest[region]
	return t, ok, nil
}

func (s *fakeStore) InsertSpotPrices(_ context.Context, rows []SpotPrice) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		s.spot[spotKey{r.Region, r.AZID, r.InstanceType, r.ProductDescription, r.Timestamp}] = r
	}
	return nil
}

func (s *fakeStore) OnDemandPublication(_ context.Context, region string) (string, bool, error) {
	p, ok := s.odPub[region]
	return p, ok, nil
}

func (s *fakeStore) InsertOnDemandPrices(_ context.Context, rows []OnDemandPrice) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.od = append(s.od, rows...)
	return nil
}
