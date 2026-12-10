package sender

import (
	"context"
	"errors"
	"net"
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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/collector/ingest"
	"github.com/lablabs/cost-collector/internal/collector/store"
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
		done <- ingest.ServeListeners(ctx, log, []ingest.Listener{{Spec: ls, L: l}}, v, store.Nop{}, time.Second)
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

// testReport returns a valid one-chunk report.
func testReport() *costv1.ReportRequest {
	ws := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	return &costv1.ReportRequest{
		WindowStart:  timestamppb.New(ws),
		WindowEnd:    timestamppb.New(ws.Add(15 * time.Minute)),
		ObservedFrom: timestamppb.New(ws),
		ObservedTo:   timestamppb.New(ws.Add(15 * time.Minute)),
		ComputedAt:   timestamppb.New(ws.Add(15*time.Minute + time.Second)),
		ClusterId:    "c1",
		ChunkCount:   1,
		Pods:         []*costv1.PodUsage{{Name: "web", RunSeconds: 60}},
	}
}

// fakeIngest records each Report call. fn sets the reply; nil means an empty response.
type fakeIngest struct {
	costv1.UnimplementedIngestServiceServer
	mu   sync.Mutex
	reqs []*costv1.ReportRequest
	mds  []metadata.MD
	fn   func(ctx context.Context) error
}

func (f *fakeIngest) Report(ctx context.Context, r *costv1.ReportRequest) (*costv1.ReportResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.mds = append(f.mds, md)
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		if err := fn(ctx); err != nil {
			return nil, err
		}
	}
	return &costv1.ReportResponse{}, nil
}

// startFake serves f on a local TCP port and returns the address.
func startFake(t *testing.T, f *fakeIngest) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	costv1.RegisterIngestServiceServer(gs, f)
	go func() { _ = gs.Serve(l) }()
	t.Cleanup(gs.Stop)
	return l.Addr().String()
}

func TestGRPCSendReport(t *testing.T) {
	f := &fakeIngest{}
	addr := startFake(t, f)
	s, err := NewGRPCSender(GRPCConfig{Endpoint: addr, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	r := testReport()
	if err := s.Send(context.Background(), mustChunk(t, r)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) != 1 || !proto.Equal(f.reqs[0], r) {
		t.Fatalf("server got %v, want one copy of the report", f.reqs)
	}
	md := f.mds[0]
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer tok" {
		t.Errorf("metadata authorization = %v, want %q", got, "Bearer tok")
	}
}

// TestGRPCNoClusterMetadata checks that the cluster goes in the message only, not in the metadata.
func TestGRPCNoClusterMetadata(t *testing.T) {
	f := &fakeIngest{}
	s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f), Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Send(context.Background(), mustChunk(t, testReport())); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	md := f.mds[0]
	for _, k := range []string{"cost-cluster-id", "cost-cluster-name"} {
		if got := md.Get(k); len(got) != 0 {
			t.Errorf("metadata %s = %v, want none", k, got)
		}
	}
	if len(md.Get("authorization")) != 1 {
		t.Errorf("metadata = %v, want authorization", md)
	}
}

func TestGRPCSendNoOptionalMetadata(t *testing.T) {
	f := &fakeIngest{}
	s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Send(context.Background(), mustChunk(t, testReport())); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if md := f.mds[0]; len(md.Get("authorization")) != 0 {
		t.Fatalf("metadata = %v, want no authorization", md)
	}
}

func TestGRPCSendError(t *testing.T) {
	f := &fakeIngest{fn: func(context.Context) error { return status.Error(codes.InvalidArgument, "bad report") }}
	s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	err = s.Send(context.Background(), mustChunk(t, testReport()))
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("Send = %v, want InvalidArgument", err)
	}
}

func TestGRPCSendCallTimeout(t *testing.T) {
	f := &fakeIngest{fn: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f), CallTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	start := time.Now()
	err = s.Send(context.Background(), mustChunk(t, testReport()))
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("Send = %v, want DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Send took %s, want about 100ms", d)
	}
}

func TestGRPCSendDefaultCallTimeout(t *testing.T) {
	s, err := NewGRPCSender(GRPCConfig{Endpoint: "127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if got := s.(*grpcSender).cfg.CallTimeout; got != 10*time.Second {
		t.Fatalf("CallTimeout = %s, want 10s", got)
	}
}

// TestGRPCSendCtxDeadline checks that a ctx deadline shorter than CallTimeout ends the call.
func TestGRPCSendCtxDeadline(t *testing.T) {
	f := &fakeIngest{fn: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f), CallTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.Send(ctx, mustChunk(t, testReport())); status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("Send = %v, want DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Send took %s, want about 100ms", d)
	}
}

// TestGRPCSendToCollector sends a report through the real ingest server with token auth.
func TestGRPCSendToCollector(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	spec := "tcp://" + l.Addr().String() + "?auth=token"
	var log logBuf
	startServer(t, spec, l, sharedIssuer(t).Verifier(t), log.logger())

	token := devToken(t, "acme")
	s, err := NewGRPCSender(GRPCConfig{
		Endpoint: l.Addr().String(), Token: token,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := testReport()
	r.ClusterName = "prod"
	for range 2 {
		// Unary calls carry the metadata on each call.
		if err := s.Send(context.Background(), mustChunk(t, r)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	log.waitFor(t, `"tenantID"="acme" "clusterID"="c1" "clusterName"="prod"`, 2)
	log.waitFor(t, `"chunk"="1/1" "pods"=1`, 2)
}

func TestGRPCSendRejectedToken(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, "tcp://"+l.Addr().String()+"?auth=token", l, sharedIssuer(t).Verifier(t), logr.Discard())
	s, err := NewGRPCSender(GRPCConfig{Endpoint: l.Addr().String(), Token: "not-a-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Send(context.Background(), mustChunk(t, testReport())); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("Send = %v, want Unauthenticated", err)
	}
}

func TestGRPCCloseClosesConnection(t *testing.T) {
	s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, &fakeIngest{})})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s.Send(context.Background(), mustChunk(t, testReport())); status.Code(err) != codes.Canceled {
		t.Fatalf("Send after Close = %v, want Canceled", err)
	}
}

func TestGRPCSendPermanentErrors(t *testing.T) {
	tests := []struct {
		code      codes.Code
		permanent bool
	}{
		{codes.InvalidArgument, true},
		{codes.ResourceExhausted, true},
		{codes.Unavailable, false},
		{codes.Unauthenticated, false},
		{codes.Internal, false},
	}
	for _, tc := range tests {
		t.Run(tc.code.String(), func(t *testing.T) {
			f := &fakeIngest{fn: func(context.Context) error { return status.Error(tc.code, "x") }}
			s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f)})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			err = s.Send(context.Background(), mustChunk(t, testReport()))
			if status.Code(err) != tc.code {
				t.Errorf("Send = %v, want code %s", err, tc.code)
			}
			if got := IsPermanent(err); got != tc.permanent {
				t.Errorf("IsPermanent(%v) = %v, want %v", err, got, tc.permanent)
			}
		})
	}
}

func TestGRPCSendBadChunkIsPermanent(t *testing.T) {
	f := &fakeIngest{}
	s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Send(context.Background(), Chunk{Data: []byte{0xff, 0xff, 0xff}}); !IsPermanent(err) {
		t.Fatalf("Send = %v, want a permanent error", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) != 0 {
		t.Fatalf("server got %d calls, want 0", len(f.reqs))
	}
}

func TestGRPCClassify(t *testing.T) {
	tests := []struct {
		name string
		code codes.Code
		want Class
	}{
		{"unauthenticated", codes.Unauthenticated, ClassTokenRejected},
		{"permission denied", codes.PermissionDenied, ClassTokenRejected},
		{"unavailable", codes.Unavailable, ClassUnavailable},
		{"deadline exceeded", codes.DeadlineExceeded, ClassUnavailable},
		{"internal", codes.Internal, ClassUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeIngest{fn: func(context.Context) error { return status.Error(tc.code, "detail "+tc.name) }}
			s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f)})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			err = s.Send(context.Background(), mustChunk(t, testReport()))
			if got := Classify(err); got != tc.want {
				t.Errorf("Classify(%v) = %v, want %v", err, got, tc.want)
			}
			if status.Code(err) != tc.code {
				t.Errorf("status.Code(%v) = %s, want %s", err, status.Code(err), tc.code)
			}
			if !strings.Contains(err.Error(), "detail "+tc.name) {
				t.Errorf("error %q has no status message", err)
			}
			if IsPermanent(err) {
				t.Errorf("IsPermanent(%v) = true", err)
			}
		})
	}
	t.Run("dial error", func(t *testing.T) {
		s, err := NewGRPCSender(GRPCConfig{Endpoint: "127.0.0.1:1", CallTimeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		err = s.Send(context.Background(), mustChunk(t, testReport()))
		if !errors.Is(err, ErrUnreachable) {
			t.Errorf("Send = %v, want ErrUnreachable", err)
		}
	})
	t.Run("permanent codes", func(t *testing.T) {
		f := &fakeIngest{fn: func(context.Context) error { return status.Error(codes.InvalidArgument, "bad") }}
		s, err := NewGRPCSender(GRPCConfig{Endpoint: startFake(t, f)})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		err = s.Send(context.Background(), mustChunk(t, testReport()))
		if errors.Is(err, ErrUnreachable) || errors.Is(err, ErrTokenRejected) {
			t.Errorf("Send = %v, want only a permanent error", err)
		}
	})
}

func TestGRPCSendRejectedTokenIsTokenRejected(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	startServer(t, "tcp://"+l.Addr().String()+"?auth=token", l, sharedIssuer(t).Verifier(t), logr.Discard())
	s, err := NewGRPCSender(GRPCConfig{Endpoint: l.Addr().String(), Token: "not-a-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Send(context.Background(), mustChunk(t, testReport())); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("Send = %v, want ErrTokenRejected", err)
	}
}
