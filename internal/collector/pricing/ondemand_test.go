package pricing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

func newOnDemandServer(t *testing.T, offerHits *atomic.Int32) *httptest.Server {
	t.Helper()
	index, _ := os.ReadFile("testdata/region_index.json")
	offer, _ := os.ReadFile("testdata/offer_eu-west-1.json")
	mux := http.NewServeMux()
	mux.HandleFunc("/offers/v1.0/aws/AmazonEC2/current/region_index.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(index) })
	mux.HandleFunc("/offers/v1.0/aws/AmazonEC2/20261201195509/", func(w http.ResponseWriter, _ *http.Request) {
		offerHits.Add(1)
		_, _ = w.Write(offer)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newOnDemandJob(srv *httptest.Server, regions []string, store PriceStore) *OnDemandJob {
	return NewOnDemandJob(OnDemandConfig{Regions: regions, OperatingSystems: []string{"Linux"}, BaseURL: srv.URL},
		srv.Client(), store, func() time.Time { return time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC) }, logr.Discard())
}

func TestOnDemandJobSkipsSamePublication(t *testing.T) {
	var hits atomic.Int32
	srv := newOnDemandServer(t, &hits)
	store := newFakeStore()
	store.odPub["eu-west-1"] = "20261201195509"
	if err := newOnDemandJob(srv, []string{"eu-west-1"}, store).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 || len(store.od) != 0 {
		t.Fatalf("offer requested %d times, inserts %d", hits.Load(), len(store.od))
	}
}

func TestOnDemandJobLoadsNewPublication(t *testing.T) {
	var hits atomic.Int32
	srv := newOnDemandServer(t, &hits)
	store := newFakeStore()
	if err := newOnDemandJob(srv, []string{"eu-west-1"}, store).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.od) != 1 || store.od[0].InstanceType != "m5.large" || store.od[0].PublicationID != "20261201195509" {
		t.Fatalf("got %+v", store.od)
	}
}

func TestOnDemandJobRegionMissingInIndex(t *testing.T) {
	var hits atomic.Int32
	srv := newOnDemandServer(t, &hits)
	store := newFakeStore()
	err := newOnDemandJob(srv, []string{"xx-none-1", "eu-west-1"}, store).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "xx-none-1") {
		t.Fatalf("got %v", err)
	}
	if len(store.od) != 1 {
		t.Fatalf("eu-west-1 not loaded: %+v", store.od)
	}
}

func TestOnDemandJobZeroRowsIsError(t *testing.T) {
	var hits atomic.Int32
	srv := newOnDemandServer(t, &hits)
	store := newFakeStore()
	job := NewOnDemandJob(OnDemandConfig{Regions: []string{"eu-west-1"}, OperatingSystems: []string{"linux"}, BaseURL: srv.URL},
		srv.Client(), store, time.Now, logr.Discard())
	err := job.Run(context.Background())
	for _, want := range []string{"eu-west-1", "20261201195509", "linux"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q in error, got %v", want, err)
		}
	}
	if len(store.od) != 0 {
		t.Fatalf("stored %+v", store.od)
	}
}
