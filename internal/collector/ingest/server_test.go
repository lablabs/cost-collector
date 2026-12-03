package ingest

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
	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/report"
)

// logRecorder collects the log lines of a logr.Logger for tests.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *logRecorder) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, prefix+" "+args)
	}, funcr.Options{})
}

func (r *logRecorder) count(sub string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, l := range r.lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// reportServer serves one listener and returns a client connection and the log recorder.
func reportServer(t *testing.T, auth AuthMode) (*grpc.ClientConn, *logRecorder) {
	t.Helper()
	rec := &logRecorder{}
	var spec ListenSpec
	var l net.Listener
	var err error
	var target string
	if auth == AuthNone {
		path := filepath.Join(shortTempDir(t), "c.sock")
		l, err = net.Listen("unix", path)
		spec = ListenSpec{Raw: "unix://" + path, Network: "unix", Address: path, Auth: AuthNone}
		target = "unix://" + path
	} else {
		l, err = net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			spec = ListenSpec{Raw: "tcp://" + l.Addr().String(), Network: "tcp", Address: l.Addr().String(), Auth: AuthToken}
			target = l.Addr().String()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ServeListeners(ctx, rec.logger(), []Listener{{Spec: spec, L: l}}, identity.NewDevVerifier(testLogger()), time.Second)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return dial(t, target), rec
}

func validReport() *costv1.ReportRequest {
	ws := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	we := ws.Add(900 * time.Second)
	return &costv1.ReportRequest{
		WindowStart: timestamppb.New(ws),
		WindowEnd:   timestamppb.New(we),
		ObservedTo:  timestamppb.New(we),
		ComputedAt:  timestamppb.New(we.Add(time.Second)),
		ChunkCount:  1,
		Pods:        []*costv1.PodUsage{{}, {}},
	}
}

func tokenCtx(t *testing.T, clusterID string) context.Context {
	t.Helper()
	return metadata.AppendToOutgoingContext(context.Background(), MDClusterID, clusterID, "authorization", "Bearer "+devToken(t, "acme"))
}

func TestReportLogsReceived(t *testing.T) {
	conn, rec := reportServer(t, AuthToken)
	r := validReport()
	if _, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t, "c1"), r); err != nil {
		t.Fatal(err)
	}
	want := report.ID("c1", r)
	if !strings.HasSuffix(want, "-0") {
		t.Fatalf("ID = %q, want suffix -0", want)
	}
	for _, sub := range []string{`"received"`, `"transport"="grpc"`, `"tenantID"="acme"`, `"clusterID"="c1"`, `"id"="` + want + `"`, `"pods"=2`, `"chunk"="1/1"`} {
		if rec.count(sub) != 1 {
			t.Errorf("log lines with %s = %d, want 1: %v", sub, rec.count(sub), rec.lines)
		}
	}
}

func TestReportInvalid(t *testing.T) {
	conn, _ := reportServer(t, AuthToken)
	r := validReport()
	r.ChunkCount = 0
	_, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t, "c1"), r)
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "chunk_count") {
		t.Fatalf("err = %v, want InvalidArgument with chunk_count", err)
	}
}

func TestReportNeedsToken(t *testing.T) {
	conn, _ := reportServer(t, AuthToken)
	ctx := metadata.AppendToOutgoingContext(context.Background(), MDClusterID, "c1")
	_, err := costv1.NewIngestServiceClient(conn).Report(ctx, validReport())
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("code = %v, want Unauthenticated (%v)", status.Code(err), err)
	}
}

func TestReportUnixListenerIsLocal(t *testing.T) {
	conn, rec := reportServer(t, AuthNone)
	ctx := metadata.AppendToOutgoingContext(context.Background(), MDClusterID, "c1")
	if _, err := costv1.NewIngestServiceClient(conn).Report(ctx, validReport()); err != nil {
		t.Fatal(err)
	}
	if rec.count(`"tenantID"="local"`) != 1 {
		t.Errorf("want one line with tenantID local: %v", rec.lines)
	}
}

func TestReportBadClusterID(t *testing.T) {
	conn, _ := reportServer(t, AuthToken)
	_, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t, "a.b"), validReport())
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument (%v)", status.Code(err), err)
	}
}
