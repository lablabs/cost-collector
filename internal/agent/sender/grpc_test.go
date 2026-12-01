package sender

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/collector/ingest"
	"github.com/lablabs/cost-collector/internal/identity"
)

// logBuf collects log lines in a goroutine-safe way.
type logBuf struct {
	mu    sync.Mutex
	lines []string
}

func (b *logBuf) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.lines = append(b.lines, prefix+" "+args)
	}, funcr.Options{})
}

func (b *logBuf) count(sub string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, l := range b.lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func (b *logBuf) waitFor(t *testing.T, sub string, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for b.count(sub) < n {
		if time.Now().After(deadline) {
			t.Fatalf("log %q seen %d times, want %d: %v", sub, b.count(sub), n, b.lines)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// startServer serves ingest on l until the returned cancel runs and the server has stopped.
func startServer(t *testing.T, spec string, l net.Listener, v identity.Verifier, log logr.Logger) (stop func()) {
	t.Helper()
	ls, err := ingest.ParseListenSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- ingest.ServeListeners(ctx, log, []ingest.Listener{{Spec: ls, L: l}}, v, time.Second)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
}

func TestMetadataKeysMatchCollector(t *testing.T) {
	if MDClusterID != ingest.MDClusterID || MDClusterName != ingest.MDClusterName {
		t.Fatal("metadata keys differ from the collector keys")
	}
}

func msg(id string) *costv1.ExampleMessage {
	return &costv1.ExampleMessage{Id: id, Text: "x"}
}

func TestGRPCSenderReconnects(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "ingest.sock")
	spec := "unix://" + sock
	l1, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var log1, log2 logBuf
	stop1 := startServer(t, spec, l1, nil, log1.logger())

	s, err := NewGRPCSender(GRPCConfig{
		Endpoint: spec, ClusterID: "c1",
		InitialBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
	}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	if err := s.Send(ctx, msg("1")); err != nil {
		t.Fatal(err)
	}
	log1.waitFor(t, "received", 1)

	stop1()
	l2, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, spec, l2, nil, log2.logger())

	deadline := time.Now().Add(10 * time.Second)
	for log2.count("received") < 1 {
		if time.Now().After(deadline) {
			t.Fatal("second server received nothing")
		}
		_ = s.Send(ctx, msg("2"))
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.Send(ctx, msg("3")); err != nil {
		t.Fatalf("send after reconnect: %v", err)
	}
}

func TestGRPCSenderSendsIdentity(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	spec := "tcp://" + l.Addr().String() + "?auth=token"
	var log logBuf
	startServer(t, spec, l, identity.NewDevVerifier(logr.Discard()), log.logger())

	token, err := identity.NewDevToken("acme", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewGRPCSender(GRPCConfig{
		Endpoint: l.Addr().String(), Token: token, ClusterID: "c1", ClusterName: "prod",
	}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), msg("1")); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	log.waitFor(t, `"tenantID"="acme" "clusterID"="c1" "clusterName"="prod"`, 1)
}

func TestGRPCSenderStalledPeer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var conns []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c) // Accept and never answer.
			mu.Unlock()
		}
	}()
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	}()

	s, err := NewGRPCSender(GRPCConfig{
		Endpoint: l.Addr().String(), ClusterID: "c1",
		InitialBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
		CloseTimeout: 200 * time.Millisecond,
	}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.Send(ctx, msg("1")); err == nil {
		t.Fatal("Send to a stalled peer returned nil")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Send took %v, want under 1s", d)
	}
	start = time.Now()
	_ = s.Close()
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Close took %v, want under 1s", d)
	}
}

func TestGRPCSenderRejectedGrowsBackoff(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, "tcp://"+l.Addr().String()+"?auth=token", l, identity.NewDevVerifier(logr.Discard()), logr.Discard())

	s, err := NewGRPCSender(GRPCConfig{
		Endpoint: l.Addr().String(), Token: "not-a-token", ClusterID: "c1",
		InitialBackoff: 10 * time.Millisecond, MaxBackoff: 80 * time.Millisecond,
	}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	gs := s.(*grpcSender)
	ctx := context.Background()
	errs := 0
	for i := 0; i < 12; i++ {
		err := s.Send(ctx, msg("1"))
		if err == nil {
			continue
		}
		errs++
		if c := status.Code(err); c != codes.Unauthenticated {
			t.Fatalf("code = %v, want Unauthenticated (%v)", c, err)
		}
	}
	if errs != 12 {
		t.Fatalf("%d errors in 12 sends, want all", errs)
	}
	if got := gs.currentBackoff(); got != 80*time.Millisecond {
		t.Fatalf("backoff = %v, want 80ms (max)", got)
	}
}

// blockingServer accepts a stream, sends the headers and then waits until the stream ends.
type blockingServer struct {
	costv1.UnimplementedIngestServiceServer
}

func (blockingServer) Send(stream costv1.IngestService_SendServer) error {
	if err := stream.SendHeader(metadata.MD{}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func TestGRPCSenderCloseTimeout(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	costv1.RegisterIngestServiceServer(gs, blockingServer{})
	go func() { _ = gs.Serve(l) }()
	defer gs.Stop()

	s, err := NewGRPCSender(GRPCConfig{
		Endpoint: l.Addr().String(), ClusterID: "c1", CloseTimeout: 200 * time.Millisecond,
	}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), msg("1")); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_ = s.Close()
	d := time.Since(start)
	if d < 150*time.Millisecond || d > time.Second {
		t.Fatalf("Close took %v, want about the 200ms CloseTimeout", d)
	}
}
