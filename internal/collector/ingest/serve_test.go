package ingest

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

func testLogger() logr.Logger { return logr.Discard() }

func dial(t *testing.T, target string) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func sendOne(ctx context.Context, conn *grpc.ClientConn) (*costv1.SendResponse, error) {
	stream, err := costv1.NewIngestServiceClient(conn).Send(ctx)
	if err != nil {
		return nil, err
	}
	req := &costv1.SendRequest{Body: &costv1.SendRequest_Example{Example: &costv1.ExampleMessage{Id: "1", Text: "x"}}}
	if err := stream.Send(req); err != nil {
		// The real status comes from CloseAndRecv.
		_, rerr := stream.CloseAndRecv()
		return nil, rerr
	}
	return stream.CloseAndRecv()
}

// staleSocket leaves a socket file at path with no process that listens on it.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != os.ModeSocket {
		t.Fatalf("stale socket not left: %v, %v", fi, err)
	}
}

// shortTempDir returns a temporary directory with a short path.
// A unix socket path must be short (104 bytes on macOS); t.TempDir() can be longer.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ingest")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestServeRefusesNonSocketFile(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "ingest.sock")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, err := ParseListenSpec("unix://" + path)
	if err != nil {
		t.Fatal(err)
	}
	// The timeout stops Serve if it starts to listen by mistake.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err = Serve(ctx, testLogger(), []ListenSpec{spec}, nil, time.Second)
	if err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("Serve = %v, want an error that contains \"not a socket\"", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "data" {
		t.Fatalf("file changed: %q, %v", b, err)
	}
}

func TestServeUnixSocket(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "ingest.sock")
	staleSocket(t, sock)
	spec, err := ParseListenSpec("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, testLogger(), []ListenSpec{spec}, nil, time.Second) }()

	conn := dial(t, "unix://"+sock)
	var hresp *grpc_health_v1.HealthCheckResponse
	deadline := time.Now().Add(5 * time.Second)
	for {
		rctx, rcancel := context.WithTimeout(ctx, time.Second)
		hresp, err = grpc_health_v1.NewHealthClient(conn).Check(rctx, &grpc_health_v1.HealthCheckRequest{})
		rcancel()
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if hresp.Status != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Fatalf("health = %v", hresp.Status)
	}

	mctx := metadata.AppendToOutgoingContext(ctx, MDClusterID, "c1")
	resp, err := sendOne(mctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Received != 1 {
		t.Fatalf("Received = %d", resp.Received)
	}
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o660 {
		t.Fatalf("mode = %v, want 0660", fi.Mode().Perm())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket file should be removed, stat err = %v", err)
	}
}

func TestServeTCPNeedsToken(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	spec := ListenSpec{Raw: "tcp://" + l.Addr().String(), Network: "tcp", Address: l.Addr().String(), Auth: AuthToken}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ServeListeners(ctx, testLogger(), []Listener{{Spec: spec, L: l}}, identity.NewDevVerifier(testLogger()), time.Second)
	}()

	conn := dial(t, l.Addr().String())
	mctx := metadata.AppendToOutgoingContext(ctx, MDClusterID, "c1")
	if _, err := sendOne(mctx, conn); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("code = %v, want Unauthenticated (%v)", status.Code(err), err)
	}

	tok, _ := identity.NewDevToken("acme", time.Now().Add(time.Hour))
	mctx = metadata.AppendToOutgoingContext(ctx, MDClusterID, "c1", "authorization", "Bearer "+tok)
	resp, err := sendOne(mctx, conn)
	if err != nil || resp.Received != 1 {
		t.Fatalf("resp=%v err=%v", resp, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeListeners = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeListeners did not return")
	}
}

func TestServeListenersStopsWithOpenStream(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	spec := ListenSpec{Raw: "tcp://x", Network: "tcp", Address: l.Addr().String(), Auth: AuthNone}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ServeListeners(ctx, testLogger(), []Listener{{Spec: spec, L: l}}, nil, 200*time.Millisecond)
	}()

	conn := dial(t, l.Addr().String())
	sctx := metadata.AppendToOutgoingContext(context.Background(), MDClusterID, "c1")
	stream, err := costv1.NewIngestServiceClient(conn).Send(sctx)
	if err != nil {
		t.Fatal(err)
	}
	req := &costv1.SendRequest{Body: &costv1.SendRequest_Example{Example: &costv1.ExampleMessage{Id: "1"}}}
	if err := stream.Send(req); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeListeners = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeListeners did not return with an open stream")
	}
}

func TestServeListenersNeedsVerifier(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	spec := ListenSpec{Raw: "tcp://x", Network: "tcp", Address: l.Addr().String(), Auth: AuthToken}
	err = ServeListeners(context.Background(), testLogger(), []Listener{{Spec: spec, L: l}}, nil, time.Second)
	if err == nil {
		t.Fatal("want an error for a token listener without a verifier")
	}
}

func TestHealthAndReflectionStayOpen(t *testing.T) {
	for _, mode := range []AuthMode{AuthNone, AuthToken} {
		t.Run(string(mode), func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			spec := ListenSpec{Raw: "tcp://x", Network: "tcp", Address: l.Addr().String(), Auth: mode}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- ServeListeners(ctx, testLogger(), []Listener{{Spec: spec, L: l}}, identity.NewDevVerifier(testLogger()), time.Second)
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("ServeListeners = %v", err)
				}
			}()

			conn := dial(t, l.Addr().String())
			w, err := grpc_health_v1.NewHealthClient(conn).Watch(ctx, &grpc_health_v1.HealthCheckRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if r, err := w.Recv(); err != nil || r.Status != grpc_health_v1.HealthCheckResponse_SERVING {
				t.Fatalf("watch: %v %v", r, err)
			}

			rc, err := reflectionpb.NewServerReflectionClient(conn).ServerReflectionInfo(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := rc.Send(&reflectionpb.ServerReflectionRequest{
				MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{ListServices: ""}}); err != nil {
				t.Fatal(err)
			}
			if _, err := rc.Recv(); err != nil {
				t.Fatalf("reflection: %v", err)
			}
		})
	}
}

func TestServerSendsHeadersFirst(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseListenSpec("tcp://" + l.Addr().String() + "?auth=none")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeListeners(ctx, testLogger(), []Listener{{Spec: spec, L: l}}, nil, time.Second) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	conn := dial(t, l.Addr().String())
	cctx, ccancel := context.WithTimeout(ctx, 5*time.Second)
	defer ccancel()
	cctx = metadata.AppendToOutgoingContext(cctx, MDClusterID, "c1")
	stream, err := costv1.NewIngestServiceClient(conn).Send(cctx)
	if err != nil {
		t.Fatal(err)
	}
	// The client has sent no message. The headers must still arrive.
	md, err := stream.Header()
	if err != nil || md == nil {
		t.Fatalf("Header() = %v, %v; want headers before any message", md, err)
	}
	_, _ = stream.CloseAndRecv()
}

func TestServeListenersWarnsOnTCPWithoutAuth(t *testing.T) {
	for _, tt := range []struct {
		spec string
		warn bool
	}{
		{"tcp://127.0.0.1:9090?auth=none", true},
		{"tcp://127.0.0.1:9090", false},
		{"unix:///run/cost/grpc.sock", false},
	} {
		t.Run(tt.spec, func(t *testing.T) {
			spec, err := ParseListenSpec(tt.spec)
			if err != nil {
				t.Fatal(err)
			}
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			if spec.Network == "unix" {
				// Only the spec matters here. Do not remove a real file at close.
				spec.Address = filepath.Join(t.TempDir(), "grpc.sock")
			}
			var buf bytes.Buffer
			log := logr.FromSlogHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := ServeListeners(ctx, log, []Listener{{Spec: spec, L: l}}, identity.NewDevVerifier(logr.Discard()), time.Second); err != nil {
				t.Fatal(err)
			}
			got := strings.Contains(buf.String(), NoAuthWarning)
			if got != tt.warn {
				t.Fatalf("warning logged = %v, want %v; log: %q", got, tt.warn, buf.String())
			}
			if tt.warn && !strings.Contains(buf.String(), tt.spec) {
				t.Fatalf("warning does not name the listener: %q", buf.String())
			}
		})
	}
}
