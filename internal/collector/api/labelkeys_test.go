package api

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

const labelKeysPath = "/api/v1/analytics/allocation/label-keys"

func TestHandlerLabelKeys(t *testing.T) {
	fc := &fakeCosts{keys: []costs.LabelKey{{Key: "team", CostShare: 0.5}}}
	rec := get(costHandler(fc, logr.Discard()), labelKeysPath+rangeQuery+"&cluster=c1,c2&namespace=a&namespace=b,c", "two")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"data":[{"key":"team","cost_share":0.5}]}` {
		t.Fatalf("body %s", got)
	}
	q := fc.keysQ
	if len(q.Tenants) != 2 || !slices.Equal(q.Clusters, []string{"c1", "c2"}) || !slices.Equal(q.Namespaces, []string{"a", "b", "c"}) {
		t.Fatalf("query %+v", q)
	}
	if q.From.UnixMilli() != 1700000000000 || q.To.UnixMilli() != 1700003600000 {
		t.Fatalf("range %v..%v", q.From, q.To)
	}
}

func TestHandlerLabelKeysAllNamespaces(t *testing.T) {
	fc := &fakeCosts{}
	rec := get(costHandler(fc, logr.Discard()), labelKeysPath+rangeQuery+"&namespace=,&cluster=,", "one")
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != 200 || got != `{"data":[]}` {
		t.Fatalf("status %d: %s", rec.Code, got)
	}
	if len(fc.keysQ.Namespaces) != 0 || len(fc.keysQ.Clusters) != 0 {
		t.Fatalf("filters %+v, want none", fc.keysQ)
	}
}

func TestHandlerLabelKeysBadRequest(t *testing.T) {
	h := costHandler(&fakeCosts{}, logr.Discard())
	for _, p := range []string{labelKeysPath, labelKeysPath + rangeQuery + "&tenant=x"} {
		if rec := get(h, p, "one"); rec.Code != 400 {
			t.Errorf("%s: status %d", p, rec.Code)
		}
	}
	if rec := get(costHandler(&fakeCosts{err: errors.New("db down")}, logr.Discard()), labelKeysPath+rangeQuery, "one"); rec.Code != 500 {
		t.Errorf("store error: status %d", rec.Code)
	}
}
