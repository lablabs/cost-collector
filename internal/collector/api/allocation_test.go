package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"

	"github.com/lablabs/cost-collector/internal/collector/costs"
	"github.com/lablabs/cost-collector/internal/identity"
)

// fakeCosts is a CostReader that records its calls and returns canned answers.
type fakeCosts struct {
	allocCalls []costs.AllocationQuery
	allocRes   []costs.AllocationResult // answer of call i; the last one repeats
	err        error
	valuesQ    costs.ValuesQuery
	values     []string
	names      map[string]string
	keysQ      costs.LabelKeysQuery
	keys       []costs.LabelKey
}

func (f *fakeCosts) LabelKeys(_ context.Context, q costs.LabelKeysQuery) ([]costs.LabelKey, error) {
	f.keysQ = q
	return f.keys, f.err
}

func (f *fakeCosts) ClusterNames(_ context.Context, _ []string) (map[string]string, error) {
	return f.names, f.err
}

func (f *fakeCosts) Allocation(_ context.Context, q costs.AllocationQuery) (costs.AllocationResult, error) {
	f.allocCalls = append(f.allocCalls, q)
	if f.err != nil {
		return costs.AllocationResult{}, f.err
	}
	if len(f.allocRes) == 0 {
		return costs.AllocationResult{}, nil
	}
	i := min(len(f.allocCalls)-1, len(f.allocRes)-1)
	return f.allocRes[i], nil
}

func (f *fakeCosts) Values(_ context.Context, q costs.ValuesQuery) ([]string, error) {
	f.valuesQ = q
	return f.values, f.err
}

func costHandler(c CostReader, log logr.Logger) http.Handler {
	f := &fakeVerifier{tokens: map[string]identity.Principal{
		"one":  {Subject: "a", TenantIDs: []string{"t1"}},
		"two":  {Subject: "b", TenantIDs: []string{"t1", "t2"}},
		"none": {Subject: "c"},
	}}
	return NewHandler(HandlerConfig{Analytics: &Mount{Verifier: f}, Data: &Mount{Verifier: f}, Costs: c, Log: log})
}

const rangeQuery = "?from=1700000000000&to=1700003600000"

func TestHandlerAllocationOK(t *testing.T) {
	fc := &fakeCosts{}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery, "one")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(fc.allocCalls) != 1 || len(fc.allocCalls[0].Tenants) != 1 || fc.allocCalls[0].Tenants[0] != "t1" {
		t.Fatalf("calls %+v", fc.allocCalls)
	}
	var body struct {
		Model struct{ Version string } `json:"model"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Model.Version != "v1" {
		t.Fatalf("body %s err %v", rec.Body, err)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q", ct)
	}
}

func TestHandlerTwoTenants(t *testing.T) {
	fc := &fakeCosts{}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery, "two")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := fc.allocCalls[0].Tenants; len(got) != 2 || got[0] != "t1" || got[1] != "t2" {
		t.Fatalf("tenants %v", got)
	}
}

func TestHandlerNoToken(t *testing.T) {
	for _, p := range []string{"/api/v1/analytics/allocation", "/api/v1/analytics/allocation/values"} {
		if rec := get(costHandler(&fakeCosts{}, logr.Discard()), p+rangeQuery, ""); rec.Code != 401 {
			t.Fatalf("%s: status %d", p, rec.Code)
		}
	}
}

func TestHandlerNoTenantInToken(t *testing.T) {
	rec := get(costHandler(&fakeCosts{}, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery, "none")
	if rec.Code != 403 || strings.TrimSpace(rec.Body.String()) != `{"error":"no tenant in token"}` {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestHandlerBadParam(t *testing.T) {
	fc := &fakeCosts{}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery+"&step=bad", "one")
	if rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	var e ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error == "" {
		t.Fatalf("body %s", rec.Body)
	}
	if len(fc.allocCalls) != 0 {
		t.Fatal("store called")
	}
}

func TestHandlerWideWithoutStep(t *testing.T) {
	fc := &fakeCosts{}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery+"&format=wide", "one")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "format=wide needs step") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(fc.allocCalls) != 0 {
		t.Fatal("store called")
	}
}

func TestHandlerNoStore(t *testing.T) {
	for _, p := range []string{"/api/v1/analytics/allocation" + rangeQuery, "/api/v1/analytics/allocation/values" + rangeQuery + "&field=namespace", "/api/v1/analytics/allocation/label-keys" + rangeQuery} {
		rec := get(costHandler(nil, logr.Discard()), p, "one")
		if rec.Code != 503 || strings.TrimSpace(rec.Body.String()) != `{"error":"storage not configured"}` {
			t.Fatalf("%s: status %d: %s", p, rec.Code, rec.Body)
		}
	}
}

func TestHandlerStoreError(t *testing.T) {
	var logged []string
	log := funcr.New(func(prefix, args string) { logged = append(logged, prefix+args) }, funcr.Options{})
	fc := &fakeCosts{err: errors.New("clickhouse exploded")}
	for _, p := range []string{"/api/v1/analytics/allocation" + rangeQuery, "/api/v1/analytics/allocation/values" + rangeQuery + "&field=namespace"} {
		logged = nil
		rec := get(costHandler(fc, log), p, "one")
		if rec.Code != 500 || strings.TrimSpace(rec.Body.String()) != `{"error":"internal error"}` {
			t.Fatalf("%s: status %d: %s", p, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "exploded") {
			t.Fatal("error text returned")
		}
		if len(logged) != 1 || !strings.Contains(logged[0], "clickhouse exploded") {
			t.Fatalf("%s: logged %v", p, logged)
		}
	}
}

func TestAllocationNoData(t *testing.T) {
	rec := get(costHandler(&fakeCosts{}, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery+"&step=15m", "one")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if string(body["data_until"]) != "null" {
		t.Fatalf("data_until %s", body["data_until"])
	}
	if string(body["data"]) == "null" {
		t.Fatal("data is null")
	}
}

func TestAllocationNoDataIsEmptyList(t *testing.T) {
	rec := get(costHandler(&fakeCosts{}, logr.Discard()), "/api/v1/analytics/allocation"+rangeQuery, "one")
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	// Totals without rows: no series, so the list is empty.
	if string(body["data"]) != "[]" {
		t.Fatalf("data %s", body["data"])
	}
}

func TestHandlerStepRaisedToWindow(t *testing.T) {
	row := costs.AllocationRow{Bucket: time.Unix(1700006400, 0).UTC(), Kind: costs.KindAllocation, Tenant: "one", Cluster: "c1", Groups: []*string{nil}, Cost: 1, PodHours: 1}
	fc := &fakeCosts{allocRes: []costs.AllocationResult{{MaxWindow: time.Hour}, {MaxWindow: time.Hour, Rows: []costs.AllocationRow{row}}}}
	rec := get(costHandler(fc, logr.Discard()),
		"/api/v1/analytics/allocation?from=1700000100000&to=1700010000000&step=15m", "one")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"step":"1h"`) {
		t.Fatalf("response does not report step 1h: %s", rec.Body)
	}
	if len(fc.allocCalls) != 2 {
		t.Fatalf("calls %d, want 2", len(fc.allocCalls))
	}
	second := fc.allocCalls[1]
	if second.Step != time.Hour {
		t.Fatalf("second step %s", second.Step)
	}
	if second.From.Unix()%3600 != 0 || second.To.Unix()%3600 != 0 {
		t.Fatalf("range not aligned to 1h: %s %s", second.From, second.To)
	}
}

func TestHandlerTooManyBuckets(t *testing.T) {
	fc := &fakeCosts{}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation?from=0&to=1700000000000&step=15m", "one")
	if rec.Code != 400 || len(fc.allocCalls) != 0 {
		t.Fatalf("status %d calls %d: %s", rec.Code, len(fc.allocCalls), rec.Body)
	}
}

func TestHandlerValues(t *testing.T) {
	fc := &fakeCosts{values: []string{"a", "b"}}
	rec := get(costHandler(fc, logr.Discard()), "/api/v1/analytics/allocation/values"+rangeQuery+"&field=namespace", "two")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"data":[{"value":"a"},{"value":"b"}]}` {
		t.Fatalf("body %s", got)
	}
	if len(fc.valuesQ.Tenants) != 2 {
		t.Fatalf("tenants %v", fc.valuesQ.Tenants)
	}
}

func TestHandlerValuesEmptyAndBad(t *testing.T) {
	h := costHandler(&fakeCosts{}, logr.Discard())
	rec := get(h, "/api/v1/analytics/allocation/values"+rangeQuery+"&field=namespace", "one")
	if got := strings.TrimSpace(rec.Body.String()); got != `{"data":[]}` {
		t.Fatalf("body %s", got)
	}
	if rec := get(h, "/api/v1/analytics/allocation/values"+rangeQuery, "one"); rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestAnalyticsUnknownPath(t *testing.T) {
	rec := get(costHandler(&fakeCosts{}, logr.Discard()), "/api/v1/analytics/nope", "one")
	if rec.Code != 404 || strings.TrimSpace(rec.Body.String()) != `{"error":"not found"}` {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestPublicHasNoCostRoutes(t *testing.T) {
	rec := get(costHandler(&fakeCosts{}, logr.Discard()), "/api/v1/data/allocation"+rangeQuery, "one")
	if rec.Code != 404 {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestHandlerBadFilter(t *testing.T) {
	h := costHandler(&fakeCosts{}, logr.Discard())
	rec := get(h, "/api/v1/analytics/allocation"+rangeQuery+"&filter=namespace:a", "one")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"error":"filter: expected a quoted value at position 10"`) {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}
