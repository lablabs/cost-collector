package authz

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
)

func TestClientConnectParams(t *testing.T) {
	b := connectParams.Backoff
	if b.BaseDelay != 250*time.Millisecond || b.Multiplier != 1.6 || b.Jitter != 0.2 || b.MaxDelay != 5*time.Second {
		t.Fatalf("backoff %+v", b)
	}
	if connectParams.MinConnectTimeout != time.Second {
		t.Fatalf("min connect timeout %v", connectParams.MinConnectTimeout)
	}
}

// serveTCP serves f on addr ("127.0.0.1:0" picks a free port) and returns the server and the bound address.
func serveTCP(t *testing.T, f *fakeAuthz, addr string) (*grpc.Server, string) {
	t.Helper()
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	authzv1.RegisterAuthorizerServiceServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	return srv, lis.Addr().String()
}

func TestClientRecoversAfterOutage(t *testing.T) {
	f := &fakeAuthz{}
	f.setHandler(answer(allow(0, time.Time{}, "t1")))
	srv, addr := serveTCP(t, f, "127.0.0.1:0")
	c, err := NewClient(Config{Address: "passthrough:///" + addr, TokenFile: writeSecret(t, testSecret+"\n"), Insecure: true, Timeout: time.Second}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
		t.Fatal(err)
	}

	// Stop the authorizer and keep calling it, so the reconnect backoff grows.
	srv.Stop()
	outageEnd := time.Now().Add(8 * time.Second)
	for time.Now().Before(outageEnd) {
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err == nil {
			t.Fatal("want an error while the authorizer is down")
		}
		time.Sleep(200 * time.Millisecond)
	}

	srv2, _ := serveTCP(t, f, addr)
	t.Cleanup(srv2.Stop)
	restart := time.Now()
	for {
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err == nil {
			break
		}
		if time.Since(restart) > 10*time.Second {
			t.Fatalf("client did not recover within 10s after the restart")
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("recovered %v after the restart", time.Since(restart))
}
