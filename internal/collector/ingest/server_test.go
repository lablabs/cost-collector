package ingest

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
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
	"github.com/lablabs/cost-collector/internal/collector/store"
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
	return reportServerWith(t, auth, store.Nop{})
}

// fakeWriter records the batches it gets and returns err.
type fakeWriter struct {
	mu      sync.Mutex
	batches []store.Batch
	err     error
}

func (f *fakeWriter) Write(_ context.Context, b store.Batch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.batches = append(f.batches, b)
	return nil
}

func (f *fakeWriter) got() []store.Batch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.batches)
}

// reportServerWith is reportServer with a given store writer.
func reportServerWith(t *testing.T, auth AuthMode, w store.Writer) (*grpc.ClientConn, *logRecorder) {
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
		_ = ServeListeners(ctx, rec.logger(), []Listener{{Spec: spec, L: l}}, sharedIssuer(t).Verifier(t), w, time.Second)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return dial(t, target), rec
}

func validReport() *costv1.ReportRequest {
	ws := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	we := ws.Add(900 * time.Second)
	return &costv1.ReportRequest{
		ClusterId:   "c1",
		WindowStart: timestamppb.New(ws),
		WindowEnd:   timestamppb.New(we),
		ObservedTo:  timestamppb.New(we),
		ComputedAt:  timestamppb.New(we.Add(time.Second)),
		ChunkCount:  1,
		Pods:        []*costv1.PodUsage{{}, {}},
	}
}

func tokenCtx(t *testing.T) context.Context {
	t.Helper()
	return metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+signedToken(t))
}

func TestReportLogsReceived(t *testing.T) {
	conn, rec := reportServer(t, AuthToken)
	r := validReport()
	if _, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t), r); err != nil {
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
	_, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t), r)
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "chunk_count") {
		t.Fatalf("err = %v, want InvalidArgument with chunk_count", err)
	}
}

func TestReportNeedsToken(t *testing.T) {
	conn, _ := reportServer(t, AuthToken)
	ctx := context.Background()
	_, err := costv1.NewIngestServiceClient(conn).Report(ctx, validReport())
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("code = %v, want Unauthenticated (%v)", status.Code(err), err)
	}
}

func TestReportUnixListenerIsLocal(t *testing.T) {
	conn, rec := reportServer(t, AuthNone)
	ctx := context.Background()
	if _, err := costv1.NewIngestServiceClient(conn).Report(ctx, validReport()); err != nil {
		t.Fatal(err)
	}
	if rec.count(`"tenantID"="local"`) != 1 {
		t.Errorf("want one line with tenantID local: %v", rec.lines)
	}
}

func TestReportMissingClusterID(t *testing.T) {
	conn, _ := reportServer(t, AuthToken)
	r := validReport()
	r.ClusterId = ""
	_, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t), r)
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "cluster_id") {
		t.Fatalf("err = %v, want InvalidArgument with cluster_id", err)
	}
}

func TestReportClusterFromMessage(t *testing.T) {
	w := &fakeWriter{}
	conn, _ := reportServerWith(t, AuthToken, w)
	r := validReport()
	r.ClusterId, r.ClusterName = "c9", "prod"
	// The metadata key of the old protocol must have no effect.
	ctx := metadata.AppendToOutgoingContext(tokenCtx(t), "cost-cluster-id", "other", "cost-cluster-name", "other")
	if _, err := costv1.NewIngestServiceClient(conn).Report(ctx, r); err != nil {
		t.Fatal(err)
	}
	bs := w.got()
	if len(bs) != 1 {
		t.Fatalf("batches = %d, want 1", len(bs))
	}
	want := identity.Identity{TenantID: "acme", ClusterID: "c9", ClusterName: "prod"}
	if bs[0].Identity != want || bs[0].ReportID != report.ID("c9", r) {
		t.Errorf("batch = %+v, want identity %+v", bs[0], want)
	}
}

func TestServerReport_Writes(t *testing.T) {
	w := &fakeWriter{}
	conn, rec := reportServerWith(t, AuthToken, w)
	r := validReport()
	if _, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t), r); err != nil {
		t.Fatal(err)
	}
	bs := w.got()
	if len(bs) != 1 {
		t.Fatalf("batches = %d, want 1", len(bs))
	}
	b := bs[0]
	if b.Identity.TenantID != "acme" || b.Identity.ClusterID != "c1" || b.ReportID != report.ID("c1", r) ||
		b.Transport != "grpc" || b.ReceivedAt.IsZero() || b.Report == nil {
		t.Errorf("batch = %+v", b)
	}
	if rec.count(`"received"`) != 1 {
		t.Errorf("want one received line: %v", rec.lines)
	}
}

func TestServerReport_WriteError(t *testing.T) {
	w := &fakeWriter{err: errors.New("dial ch.internal:9000 refused")}
	conn, rec := reportServerWith(t, AuthToken, w)
	_, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t), validReport())
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("code = %v, want Unavailable (%v)", status.Code(err), err)
	}
	if strings.Contains(err.Error(), "ch.internal") {
		t.Errorf("error %q shows the store error", err)
	}
	for _, sub := range []string{`"store failed"`, `"transport"="grpc"`, `"tenantID"="acme"`, `"clusterID"="c1"`, "ch.internal"} {
		if rec.count(sub) != 1 {
			t.Errorf("log lines with %s = %d, want 1: %v", sub, rec.count(sub), rec.lines)
		}
	}
	if rec.count(`"received"`) != 0 {
		t.Errorf("received logged after a failed write: %v", rec.lines)
	}
}

func TestServerReport_InvalidNotWritten(t *testing.T) {
	w := &fakeWriter{}
	conn, _ := reportServerWith(t, AuthToken, w)
	r := validReport()
	r.ChunkCount = 0
	_, err := costv1.NewIngestServiceClient(conn).Report(tokenCtx(t), r)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
	if n := len(w.got()); n != 0 {
		t.Fatalf("batches = %d, want 0", n)
	}
}
