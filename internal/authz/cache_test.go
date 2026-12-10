package authz

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-logr/logr"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
)

func TestCacheLifeRules(t *testing.T) {
	type step struct {
		after     time.Duration // clock move before the call
		wantCalls int           // fake calls after this step
	}
	tests := []struct {
		name   string
		maxTTL time.Duration
		resp   func(now time.Time) *authzv1.AuthorizeResponse
		steps  []step
	}{
		{"ttl 60s", 5 * time.Minute, func(time.Time) *authzv1.AuthorizeResponse { return allow(time.Minute, time.Time{}, "t1") },
			[]step{{0, 1}, {59 * time.Second, 1}, {2 * time.Second, 2}}},
		{"ttl above max", 5 * time.Minute, func(time.Time) *authzv1.AuthorizeResponse { return allow(10*time.Minute, time.Time{}, "t1") },
			[]step{{0, 1}, {4*time.Minute + 59*time.Second, 1}, {2 * time.Second, 2}}},
		{"expiry first", 5 * time.Minute, func(now time.Time) *authzv1.AuthorizeResponse {
			return allow(time.Minute, now.Add(10*time.Second), "t1")
		}, []step{{0, 1}, {9 * time.Second, 1}, {2 * time.Second, 2}}},
		{"ttl 0", 5 * time.Minute, func(time.Time) *authzv1.AuthorizeResponse { return allow(0, time.Time{}, "t1") },
			[]step{{0, 1}, {0, 2}, {time.Second, 3}}},
		{"max 0", 0, func(time.Time) *authzv1.AuthorizeResponse { return allow(time.Minute, time.Time{}, "t1") },
			[]step{{0, 1}, {0, 2}, {time.Second, 3}}},
		{"deny cached", 5 * time.Minute, func(time.Time) *authzv1.AuthorizeResponse {
			r := &authzv1.AuthorizeResponse{Decision: authzv1.Decision_DECISION_DENY}
			r.CacheTtl = allow(5*time.Second, time.Time{}).CacheTtl
			return r
		}, []step{{0, 1}, {4 * time.Second, 1}, {2 * time.Second, 2}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clk := newFakeClock()
			f := &fakeAuthz{}
			f.setHandler(func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
				return tt.resp(clk.Now()), nil
			})
			c := startFake(t, f, Config{Timeout: time.Second, MaxCacheTTL: tt.maxTTL, Clock: clk.Now}, logr.Discard())
			var first error
			for i, s := range tt.steps {
				clk.Add(s.after)
				_, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC)
				if i == 0 {
					first = err
				} else if (err == nil) != (first == nil) {
					t.Fatalf("step %d: err %v, first %v", i, err, first)
				}
				if n := f.calls(); n != s.wantCalls {
					t.Fatalf("step %d: calls %d, want %d", i, n, s.wantCalls)
				}
			}
			if tt.name == "deny cached" && !errors.Is(first, ErrDenied) {
				t.Fatalf("deny: %v", first)
			}
		})
	}
}

func TestCacheKey(t *testing.T) {
	f := &fakeAuthz{}
	f.setHandler(answer(allow(time.Minute, time.Time{}, "t1")))
	c := startFake(t, f, Config{Timeout: time.Second, MaxCacheTTL: 5 * time.Minute}, logr.Discard())
	ctx := context.Background()
	for i, call := range []struct {
		api  authzv1.Api
		tr   authzv1.Transport
		want int
	}{
		{apiIngest, trGRPC, 1},
		{apiIngest, trGRPC, 1},
		{apiIngest, trNATS, 2},
		{apiData, trGRPC, 3},
		{apiData, trGRPC, 3},
	} {
		if _, err := c.Authorize(ctx, "tok", call.api, call.tr); err != nil {
			t.Fatal(err)
		}
		if n := f.calls(); n != call.want {
			t.Fatalf("call %d: calls %d, want %d", i, n, call.want)
		}
	}
}

func TestCacheBound(t *testing.T) {
	f := &fakeAuthz{}
	f.setHandler(answer(allow(time.Minute, time.Time{}, "t1")))
	c := startFake(t, f, Config{Timeout: time.Second, MaxCacheTTL: 5 * time.Minute, CacheSize: 2}, logr.Discard())
	ctx := context.Background()
	for _, tok := range []string{"a", "b", "c", "c", "a"} {
		if _, err := c.Authorize(ctx, tok, apiIngest, trGRPC); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.calls(); n != 4 {
		t.Fatalf("calls %d, want 4 (a evicted by c)", n)
	}
}

func TestCacheDefaultSize(t *testing.T) {
	if got := newCache(0).size; got != 10000 {
		t.Fatalf("size %d", got)
	}
}

func TestCacheReturnsCopy(t *testing.T) {
	f := &fakeAuthz{}
	f.setHandler(answer(allow(time.Minute, time.Time{}, "t1", "t2")))
	c := startFake(t, f, Config{Timeout: time.Second, MaxCacheTTL: time.Minute}, logr.Discard())
	p, err := c.Authorize(context.Background(), "tok", apiData, trHTTP)
	if err != nil {
		t.Fatal(err)
	}
	p.TenantIDs[0] = "changed"
	p2, _ := c.Authorize(context.Background(), "tok", apiData, trHTTP)
	if p2.TenantIDs[0] != "t1" {
		t.Fatalf("cache entry changed by caller: %v", p2.TenantIDs)
	}
}
