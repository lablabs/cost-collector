package app

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nkeys"
	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/lablabs/cost-collector/internal/collector/natsserver"
	"github.com/lablabs/cost-collector/internal/identity"
)

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// execute runs the root command with args and returns its output and error.
func execute(ctx context.Context, t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out syncBuffer
	err := executeTo(ctx, &out, args...)
	return out.String(), err
}

// executeTo runs the root command with args and writes its output and log to out.
func executeTo(ctx context.Context, out *syncBuffer, args ...string) error {
	cmd := NewRootCommand()
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs(args)
	return cmd.ExecuteContext(ctx)
}

func TestServeHelpListsFlagsAndEnv(t *testing.T) {
	out, err := execute(context.Background(), t, "serve", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"--listen-address", "--shutdown-timeout", "--log-level", "COST_COLLECTOR_"} {
		if !strings.Contains(out, s) {
			t.Errorf("help does not contain %s:\n%s", s, out)
		}
	}
}

func TestServeRejectsInvalidLogOptions(t *testing.T) {
	_, err := execute(context.Background(), t, "--log-level", "loud", "--log-format", "xml", "serve")
	if err == nil || !strings.Contains(err.Error(), "--log-level") || !strings.Contains(err.Error(), "--log-format") {
		t.Fatalf("error = %v, want both validation errors", err)
	}
}

func TestEnvSetsFlag(t *testing.T) {
	t.Setenv("COST_COLLECTOR_LOG_LEVEL", "loud")
	_, err := execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "--log-level") {
		t.Fatalf("error = %v, want invalid --log-level from env", err)
	}
}

func TestRootWithoutSubcommandPrintsHelp(t *testing.T) {
	out, err := execute(context.Background(), t)
	if err != nil || !strings.Contains(out, "serve") {
		t.Fatalf("output = %q, err = %v", out, err)
	}
}

func TestServeAnswersHealthAndStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir())
	waitReady(t, addr, errc)
	cancel()
	waitStopped(t, errc, 5*time.Second)
}

func TestServeWithoutNATSFlagStartsPrivateNATS(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	var out syncBuffer
	errc := make(chan error, 1)
	go func() {
		errc <- executeTo(ctx, &out, "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir())
	}()
	waitReady(t, addr, errc)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(out.String(), "job stream ready") {
		if time.Now().After(deadline) {
			t.Fatalf("log does not contain \"job stream ready\":\n%s", out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	waitStopped(t, errc, 20*time.Second)
}

func TestServePrivateNATSFatalKeepsServing(t *testing.T) {
	fatal := make(chan string, 1)
	orig := natsFatal
	natsFatal = func(*natsserver.Embedded) <-chan string { return fatal }
	t.Cleanup(func() { natsFatal = orig })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	var out syncBuffer
	errc := make(chan error, 1)
	go func() {
		errc <- executeTo(ctx, &out, "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir())
	}()
	waitReady(t, addr, errc)
	fatal <- "store failed"
	end := time.Now().Add(time.Second)
	for time.Now().Before(end) {
		select {
		case err := <-errc:
			t.Fatalf("serve returned %v after a private NATS fatal error, want it to keep serving", err)
		case <-time.After(100 * time.Millisecond):
		}
		resp, err := http.Get("http://" + addr + "/healthz")
		if err != nil {
			t.Fatalf("healthz: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("healthz status = %d", resp.StatusCode)
		}
	}
	if !strings.Contains(out.String(), "NATS server failed; price jobs stop") {
		t.Errorf("log does not contain the fatal message:\n%s", out.String())
	}
	cancel()
	waitStopped(t, errc, 20*time.Second)
}

func TestDevTokenCommand(t *testing.T) {
	out, err := execute(context.Background(), t, "dev-token", "--tenant-id", "acme")
	if err != nil {
		t.Fatal(err)
	}
	got, err := identity.TenantFromToken(strings.TrimSpace(out))
	if err != nil || got != "acme" {
		t.Fatalf("tenant = %q, err = %v, output = %q", got, err, out)
	}
}

func TestDevTokenCommandValidates(t *testing.T) {
	for _, args := range [][]string{
		{"dev-token", "--tenant-id", "a.b"},
		{"dev-token"},
		{"dev-token", "--tenant-id", "acme", "--ttl", "-1s"},
	} {
		if _, err := execute(context.Background(), t, args...); err == nil {
			t.Errorf("args %v: want an error", args)
		}
	}
}

func TestDevTokenCommandTenantFromEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_TENANT_ID", "envco")
	out, err := execute(context.Background(), t, "dev-token", "--ttl", "1h")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := identity.TenantFromToken(strings.TrimSpace(out)); got != "envco" {
		t.Fatalf("tenant = %q", got)
	}
}

func TestValidateGRPCListen(t *testing.T) {
	tests := []struct {
		name    string
		specs   []string
		wantErr string
	}{
		{"none", nil, ""},
		{"valid", []string{"tcp://:9090", "unix:///run/cost/grpc.sock"}, ""},
		{"duplicate", []string{"tcp://:9090", "tcp://:9090?auth=none"}, "duplicate"},
		{"duplicate unix spellings", []string{"unix:///run/a.sock", "unix:///run//a.sock"}, "duplicate"},
		{"duplicate unix dotdot", []string{"unix:///run/a.sock", "unix:///run/../run/a.sock"}, "duplicate"},
		{"bad auth", []string{"tcp://:9090?auth=maybe"}, "auth=maybe"},
		{"relative unix", []string{"unix://relative.sock"}, "relative.sock"},
		{"bad spec", []string{"http://:9090"}, "http://:9090"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.GRPCListen = tt.specs
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				if len(o.GRPCListenSpecs()) != len(tt.specs) {
					t.Fatalf("GRPCListenSpecs() = %v", o.GRPCListenSpecs())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestGRPCListenFlagAndEnv(t *testing.T) {
	out, err := execute(context.Background(), t, "serve", "--help")
	if err != nil || !strings.Contains(out, "--grpc-listen") {
		t.Fatalf("help = %q, err = %v", out, err)
	}
	t.Setenv("COST_COLLECTOR_GRPC_LISTEN", "http://:1")
	_, err = execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "http://:1") {
		t.Fatalf("error = %v, want invalid spec from env", err)
	}
}

func TestNewVerifierWarnsAtWarnLevel(t *testing.T) {
	for _, level := range []string{"warn", "error"} {
		o := NewOptions()
		o.LogLevel = level
		o.GRPCListen = []string{"unix:///run/cost/grpc.sock", "tcp://:9090"}
		if err := o.Validate(); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if v := newVerifier(o.newLogger(&buf), o); v == nil {
			t.Fatalf("level %s: want a verifier for a token listener", level)
		}
		if !strings.Contains(buf.String(), identity.DevWarning) {
			t.Errorf("level %s: start-up warning missing: %q", level, buf.String())
		}
	}
}

func TestNewVerifierOnlyWhenNeeded(t *testing.T) {
	o := NewOptions()
	o.GRPCListen = []string{"unix:///run/cost/grpc.sock", "tcp://:9090?auth=none"}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if v := newVerifier(o.newLogger(&buf), o); v != nil {
		t.Fatal("want no verifier without a token listener")
	}
	if buf.Len() != 0 {
		t.Fatalf("want no log output, got %q", buf.String())
	}
}

func TestDevTokenCommandTTLSetsExpiry(t *testing.T) {
	out, err := execute(context.Background(), t, "dev-token", "--tenant-id", "acme", "--ttl", "1h")
	if err != nil {
		t.Fatal(err)
	}
	exp, ok := identity.ExpiryFromToken(strings.TrimSpace(out))
	if !ok {
		t.Fatalf("token has no exp: %q", out)
	}
	if d := time.Until(exp) - time.Hour; d < -time.Minute || d > time.Minute {
		t.Fatalf("exp = %v, want about now+1h", exp)
	}
}

func TestHelpDescribesListeners(t *testing.T) {
	out, err := execute(context.Background(), t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "only serves health endpoints") || !strings.Contains(out, "gRPC") || !strings.Contains(out, "embedded NATS") {
		t.Errorf("root help is stale:\n%s", out)
	}
	out, err = execute(context.Background(), t, "serve", "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "gRPC listeners") {
		t.Errorf("serve help does not name the gRPC listeners:\n%s", out)
	}
	if short := NewRootCommand().Commands(); !slices.ContainsFunc(short, func(c *cobra.Command) bool {
		return c.Name() == "serve" && strings.Contains(c.Short, "embedded NATS")
	}) {
		t.Error("serve short help does not name the embedded NATS server")
	}
}

func TestValidateNATS(t *testing.T) {
	valid := func(o *Options) {
		o.NATS = NATSOptions{
			Enabled:        true,
			ServerName:     "cost-0",
			ClientListen:   ":4222",
			ClusterName:    "cost",
			ClusterListen:  ":6222",
			Routes:         []string{"nats://a:6222", "nats://b:6222", "nats://c:6222"},
			StoreDir:       "/data/nats",
			StreamReplicas: 3,
			IssuerSeedFile: "/etc/nats/seed",
		}
	}
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"valid three routes", func(o *Options) {}, ""},
		{"no server name", func(o *Options) { o.NATS.ServerName = "" }, "--nats-server-name"},
		{"no issuer seed file", func(o *Options) { o.NATS.IssuerSeedFile = "" }, "--nats-callout-issuer-seed-file"},
		{"replicas 2", func(o *Options) { o.NATS.StreamReplicas = 2 }, "1, 3 or 5"},
		{"replicas 3 without routes", func(o *Options) {
			o.NATS.Routes = nil
			o.NATS.ClusterListen = ""
		}, "nodes"},
		{"routes without cluster listen", func(o *Options) { o.NATS.ClusterListen = "" }, "--nats-cluster-listen"},
		{"route not nats url", func(o *Options) { o.NATS.Routes[0] = "http://a:6222" }, "--nats-routes"},
		{"route without port", func(o *Options) { o.NATS.Routes[0] = "nats://a" }, "--nats-routes"},
		{"route with credentials", func(o *Options) { o.NATS.Routes[0] = "nats://u:p@a:6222" }, "--nats-routes"},
		{"private single node without seed", func(o *Options) {
			o.NATS = NATSOptions{ClientListen: ":4222", ClusterName: "cost", StoreDir: "/data/nats", StreamReplicas: 1}
		}, ""},
		{"private cluster without seed", func(o *Options) {
			o.NATS.Enabled = false
			o.NATS.IssuerSeedFile = ""
		}, "--nats-callout-issuer-seed-file is required"},
		{"private cluster without server name", func(o *Options) {
			o.NATS.Enabled = false
			o.NATS.ServerName = ""
		}, "--nats-server-name"},
		{"private checks replicas", func(o *Options) {
			o.NATS.Enabled = false
			o.NATS.StreamReplicas = 2
		}, "1, 3 or 5"},
		{"private checks routes", func(o *Options) {
			o.NATS.Enabled = false
			o.NATS.Routes[0] = "bad"
		}, "--nats-routes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			valid(o)
			tt.mutate(o)
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateNATSRoutesHidesSecrets(t *testing.T) {
	for _, r := range []string{"nats://u:secret@a", "http://u:secret@a:6222", "nats://u:secret@a:bad port"} {
		o := NewOptions()
		o.NATS = NATSOptions{Enabled: true, ServerName: "cost-0", ClientListen: ":4222", ClusterListen: ":6222",
			Routes: []string{r}, StoreDir: "/data/nats", StreamReplicas: 1, IssuerSeedFile: "/seed"}
		err := o.Validate()
		if err == nil || !strings.Contains(err.Error(), "--nats-routes") {
			t.Fatalf("route %q: Validate() = %v, want a --nats-routes error", r, err)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("route %q: error %q contains the password", r, err)
		}
	}
}

func TestNATSDefaults(t *testing.T) {
	n := NewOptions().NATS
	if n.Enabled || n.ClientListen != ":4222" || n.ClusterName != "cost" || n.StoreDir != "/data/nats" || n.StreamReplicas != 1 {
		t.Fatalf("defaults = %+v", n)
	}
}

func TestDevIssuerSeedCommand(t *testing.T) {
	out, err := execute(context.Background(), t, "dev-issuer-seed")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("output %q is not newline-terminated", out)
	}
	kp, err := nkeys.FromSeed([]byte(strings.TrimSpace(out)))
	if err != nil {
		t.Fatalf("FromSeed: %v", err)
	}
	prefix, _, err := nkeys.DecodeSeed([]byte(strings.TrimSpace(out)))
	if err != nil || prefix != nkeys.PrefixByteAccount {
		t.Fatalf("prefix = %v, err = %v", prefix, err)
	}
	_ = kp
}

func TestReadyzWaitsForReady(t *testing.T) {
	var ready atomic.Bool
	h := readyHandler(ready.Load)
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("not ready: status = %d, want 503", rec.Code)
	}
	ready.Store(true)
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ready: status = %d, want 200", rec.Code)
	}
}

// writeSeed writes a new account seed to a file and returns its path.
func writeSeed(t *testing.T) string {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(path, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// freeAddr returns a 127.0.0.1 TCP address with a port that is free at the time of the call.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// natsArgs returns the serve flags of a single NATS node with a random client port.
func natsArgs(t *testing.T) []string {
	return []string{"--nats-enabled", "--nats-server-name", "test-0", "--nats-client-listen", "127.0.0.1:-1",
		"--nats-store-dir", t.TempDir(), "--nats-callout-issuer-seed-file", writeSeed(t)}
}

// startServe runs the root command with args in the background and returns its error channel.
func startServe(ctx context.Context, t *testing.T, args ...string) <-chan error {
	t.Helper()
	errc := make(chan error, 1)
	go func() {
		_, err := execute(ctx, t, args...)
		errc <- err
	}()
	return errc
}

// waitReady waits until GET /readyz on addr returns 200.
func waitReady(t *testing.T, addr string, errc <-chan error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not become ready: %v", err)
		}
		select {
		case err := <-errc:
			t.Fatalf("serve returned early: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// waitStopped waits at most limit for serve to return and fails the test unless it returns nil.
func waitStopped(t *testing.T, errc <-chan error, limit time.Duration) {
	t.Helper()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("serve returned %v, want nil after cancel", err)
		}
	case <-time.After(limit):
		t.Fatalf("serve did not stop within %s", limit)
	}
}

func TestServeWithNATSBecomesReadyAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, append([]string{"--log-level", "error", "serve", "--listen-address", addr}, natsArgs(t)...)...)
	waitReady(t, addr, errc)
	cancel()
	waitStopped(t, errc, 20*time.Second)
}

// TestServeShutdownWithOpenGRPCStream checks that the HTTP, gRPC and NATS shutdowns share one budget:
// an open gRPC stream uses the full timeout, and serve still returns nil.
func TestServeStopsOnNATSFatal(t *testing.T) {
	fatal := make(chan string, 1)
	orig := natsFatal
	natsFatal = func(*natsserver.Embedded) <-chan string { return fatal }
	t.Cleanup(func() { natsFatal = orig })

	addr := freeAddr(t)
	errc := startServe(context.Background(), t, append([]string{"--log-level", "error", "serve", "--listen-address", addr}, natsArgs(t)...)...)
	waitReady(t, addr, errc)
	fatal <- "store failed"
	select {
	case err := <-errc:
		if err == nil || !strings.Contains(err.Error(), "store failed") {
			t.Fatalf("serve returned %v, want the NATS fatal error", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not stop after a NATS fatal error")
	}
}

func TestServeShutdownWithOpenGRPCStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, grpcAddr := freeAddr(t), freeAddr(t)
	const timeout = time.Second
	errc := startServe(ctx, t, append([]string{"--log-level", "error", "serve", "--listen-address", addr,
		"--shutdown-timeout", timeout.String(), "--grpc-listen", "tcp://" + grpcAddr + "?auth=none"}, natsArgs(t)...)...)
	waitReady(t, addr, errc)

	conn, err := grpc.NewClient(grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// A health watch is a stream that stays open.
	w, err := grpc_health_v1.NewHealthClient(conn).Watch(context.Background(), &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Recv(); err != nil {
		t.Fatalf("watch: %v", err)
	}

	cancel()
	waitStopped(t, errc, timeout+3*time.Second)
}

func TestServeWithNATSRejectsBadSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(path, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, seed := range []string{path, filepath.Join(t.TempDir(), "missing")} {
		_, err := execute(context.Background(), t, "--log-level", "error", "serve", "--listen-address", freeAddr(t),
			"--nats-enabled", "--nats-server-name", "test-0", "--nats-client-listen", "127.0.0.1:-1",
			"--nats-store-dir", t.TempDir(), "--nats-callout-issuer-seed-file", seed)
		if err == nil || !strings.Contains(err.Error(), "seed") {
			t.Errorf("seed file %s: error = %v, want a seed error", seed, err)
		}
	}
}

func TestNewVerifierForNATS(t *testing.T) {
	o := NewOptions()
	o.NATS.Enabled = true
	if v := newVerifier(logr.Discard(), o); v == nil {
		t.Fatal("want a verifier when NATS is enabled")
	}
}
