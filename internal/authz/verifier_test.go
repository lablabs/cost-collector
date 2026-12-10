package authz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

func TestVerifierPassesApiAndTransport(t *testing.T) {
	f := &fakeAuthz{}
	f.setHandler(answer(allow(0, time.Time{}, "t1")))
	c := startFake(t, f, Config{Timeout: time.Second}, logr.Discard())
	p, err := NewVerifier(c, apiData, trHTTP).Verify(context.Background(), "tok")
	if err != nil || p.TenantID != "t1" {
		t.Fatalf("p %+v err %v", p, err)
	}
	req, _ := f.last()
	if req.GetApi() != apiData || req.GetTransport() != trHTTP || req.GetToken() != "tok" {
		t.Fatalf("request %+v", req)
	}
}

type logBuf struct {
	mu sync.Mutex
	sb strings.Builder
}

func (b *logBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.String()
}

func TestNoSecretsInLogs(t *testing.T) {
	const token = "very-secret-bearer-token"
	var buf logBuf
	log := funcr.New(func(prefix, args string) {
		buf.mu.Lock()
		defer buf.mu.Unlock()
		buf.sb.WriteString(prefix + " " + args + "\n")
	}, funcr.Options{Verbosity: 10})

	f := &fakeAuthz{secret: testSecret}
	c := startFake(t, f, Config{Timeout: time.Second}, log)
	resp := allow(0, time.Time{}, "t1")
	resp.Attributes = map[string]string{"attr-key": "attr-value"}
	resp.Reason = "fine"
	for _, h := range []func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error){
		answer(resp),
		answer(&authzv1.AuthorizeResponse{Decision: authzv1.Decision_DECISION_DENY, Reason: "revoked"}),
		func(context.Context, *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
			return nil, status.Error(codes.Internal, "boom")
		},
	} {
		f.setHandler(h)
		_, _ = c.Authorize(context.Background(), token, apiIngest, trGRPC)
	}
	out := buf.String()
	sum := sha256.Sum256([]byte(token))
	for _, bad := range []string{token, testSecret, "attr-key", "attr-value"} {
		if strings.Contains(out, bad) {
			t.Fatalf("log contains %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{hex.EncodeToString(sum[:])[:8], `"tokenHash"`, `"api"`, `"transport"`, `"decision"`, `"tenantIDs"`, `"subject"`, `"tokenID"`, `"reason"`, "revoked"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "\n") < 3 {
		t.Fatalf("want a log line per call:\n%s", out)
	}
}

func TestErrorTextNoEcho(t *testing.T) {
	const token = "echoed-bearer-token"
	var buf logBuf
	log := funcr.New(func(prefix, args string) {
		buf.mu.Lock()
		defer buf.mu.Unlock()
		buf.sb.WriteString(prefix + " " + args + "\n")
	}, funcr.Options{Verbosity: 10})
	f := &fakeAuthz{}
	f.setHandler(func(_ context.Context, req *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
		return nil, status.Error(codes.Internal, "bad token "+req.GetToken())
	})
	c := startFake(t, f, Config{Timeout: time.Second}, log)
	_, err := c.Authorize(context.Background(), token, apiIngest, trGRPC)
	if !errors.Is(err, identity.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error text has the token: %v", err)
	}
	if out := buf.String(); strings.Contains(out, token) || !strings.Contains(out, "Internal") {
		t.Fatalf("log:\n%s", out)
	}
}
