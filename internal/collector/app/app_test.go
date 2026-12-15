package app

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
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

	"github.com/lablabs/cost-collector/internal/auth/authtest"
	"github.com/lablabs/cost-collector/internal/collector/natsserver"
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
			o.IngestGRPCListen = tt.specs
			if len(tt.specs) > 0 {
				o.IngestAuth.JWKSFile = "/etc/jwks.json"
			}
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				if len(o.IngestGRPCListenSpecs()) != len(tt.specs) {
					t.Fatalf("IngestGRPCListenSpecs() = %v", o.IngestGRPCListenSpecs())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestIngestGRPCListenFlagAndEnv(t *testing.T) {
	out, err := execute(context.Background(), t, "serve", "--help")
	if err != nil || !strings.Contains(out, "--ingest-grpc-listen") {
		t.Fatalf("help = %q, err = %v", out, err)
	}
	t.Setenv("COST_COLLECTOR_INGEST_GRPC_LISTEN", "http://:1")
	_, err = execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "http://:1") {
		t.Fatalf("error = %v, want invalid spec from env", err)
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
			IngestEnabled:  true,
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
		{"issuer seed format secret", func(o *Options) { o.NATS.IssuerSeedFormat = "secret" }, ""},
		{"issuer seed format nkey", func(o *Options) { o.NATS.IssuerSeedFormat = "nkey" }, ""},
		{"bad issuer seed format", func(o *Options) { o.NATS.IssuerSeedFormat = "pem" }, "--nats-callout-issuer-seed-format"},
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
			o.NATS.IngestEnabled = false
			o.NATS.IssuerSeedFile = ""
		}, "--nats-callout-issuer-seed-file is required"},
		{"private cluster without server name", func(o *Options) {
			o.NATS.IngestEnabled = false
			o.NATS.ServerName = ""
		}, "--nats-server-name"},
		{"private checks replicas", func(o *Options) {
			o.NATS.IngestEnabled = false
			o.NATS.StreamReplicas = 2
		}, "1, 3 or 5"},
		{"private checks routes", func(o *Options) {
			o.NATS.IngestEnabled = false
			o.NATS.Routes[0] = "bad"
		}, "--nats-routes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			valid(o)
			tt.mutate(o)
			if o.NATS.IngestEnabled {
				o.IngestAuth.JWKSFile = "/etc/jwks.json"
			}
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
		o.NATS = NATSOptions{IngestEnabled: true, ServerName: "cost-0", ClientListen: ":4222", ClusterListen: ":6222",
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
	if n.IngestEnabled || n.ClientListen != ":4222" || n.ClusterName != "cost" || n.StoreDir != "/data/nats" || n.StreamReplicas != 1 {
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
	return []string{"--ingest-nats-enabled", "--nats-server-name", "test-0", "--nats-client-listen", "127.0.0.1:-1",
		"--nats-store-dir", t.TempDir(), "--nats-callout-issuer-seed-file", writeSeed(t),
		"--auth-ingest-jwks-file", writeJWKS(t)}
}

// jwksJSON returns the public JWK set of a new issuer as JSON.
func jwksJSON(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(authtest.NewIssuer(t, "ES256").Public)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// writeJWKS writes a public JWK set to a file and returns its path.
func writeJWKS(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "jwks.json")
	if err := os.WriteFile(path, jwksJSON(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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

// probeClient sends each request on its own connection. A shared keep-alive client can leave a dialed but
// unused connection open, and http.Server.Shutdown waits up to 5 s for such a connection.
var probeClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// waitReady waits until GET /readyz on addr returns 200.
func waitReady(t *testing.T, addr string, errc <-chan error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := probeClient.Get("http://" + addr + "/readyz")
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
		"--shutdown-timeout", timeout.String(), "--ingest-grpc-listen", "tcp://" + grpcAddr + "?auth=none"}, natsArgs(t)...)...)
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
			"--ingest-nats-enabled", "--nats-server-name", "test-0", "--nats-client-listen", "127.0.0.1:-1",
			"--nats-store-dir", t.TempDir(), "--nats-callout-issuer-seed-file", seed, "--auth-ingest-jwks-file", writeJWKS(t))
		if err == nil || !strings.Contains(err.Error(), "seed") {
			t.Errorf("seed file %s: error = %v, want a seed error", seed, err)
		}
	}
}

func TestAuthOptionsValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"needed, no source", func(o *Options) {}, "--auth-ingest-jwks-file"},
		{"needed, file", func(o *Options) { o.IngestAuth.JWKSFile = "/k.json" }, ""},
		{"needed, url", func(o *Options) { o.IngestAuth.JWKSURL = "https://issuer.example.com/jwks.json" }, ""},
		{"both sources", func(o *Options) { o.IngestAuth.JWKSFile = "/k.json"; o.IngestAuth.JWKSURL = "https://p/j" }, "only one"},
		{"ca file without url", func(o *Options) { o.IngestAuth.JWKSFile = "/k.json"; o.IngestAuth.JWKSCAFile = "/ca.pem" }, "--auth-ingest-jwks-ca-file needs"},
		{"ca file with url", func(o *Options) { o.IngestAuth.JWKSURL = "https://p/j"; o.IngestAuth.JWKSCAFile = "/ca.pem" }, ""},
		{"http url", func(o *Options) { o.IngestAuth.JWKSURL = "http://p/j" }, "https"},
		{"short refresh", func(o *Options) { o.IngestAuth.JWKSFile = "/k"; o.IngestAuth.JWKSRefreshInterval = 30 * time.Second }, "refresh-interval"},
		{"zero min refresh", func(o *Options) { o.IngestAuth.JWKSFile = "/k"; o.IngestAuth.JWKSMinRefreshInterval = 0 }, "min-refresh-interval"},
		{"empty tenant claim", func(o *Options) { o.IngestAuth.JWKSFile = "/k"; o.IngestAuth.TenantClaim = "" }, "tenant claim"},
		{"hs256", func(o *Options) { o.IngestAuth.JWKSFile = "/k"; o.IngestAuth.Algorithms = []string{"HS256"} }, "HS256"},
		{"not needed, source set", func(o *Options) {
			o.IngestGRPCListen = []string{"unix:///run/g.sock"}
			o.IngestAuth.JWKSFile = "/k"
		}, "--auth-ingest-jwks-*"},
		{"not needed, nothing set", func(o *Options) { o.IngestGRPCListen = []string{"unix:///run/g.sock"} }, ""},
		{"nats needs a source", func(o *Options) {
			o.IngestGRPCListen = nil
			o.NATS = NATSOptions{IngestEnabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
		}, "--auth-ingest-jwks-file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.IngestGRPCListen = []string{"tcp://:9090"}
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

func TestClickHouseFlagEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_CLICKHOUSE_PASSWORD_FILE", "/x")
	_, err := execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "--clickhouse-password-file") {
		t.Fatalf("error = %v, want the password file flag from env", err)
	}
}

func TestMigrateCommand_RequiresURL(t *testing.T) {
	for _, sub := range []string{"up", "down", "status"} {
		_, err := execute(context.Background(), t, "migrate", sub)
		if err == nil || !strings.Contains(err.Error(), "--clickhouse-url") {
			t.Errorf("migrate %s: error = %v, want --clickhouse-url required", sub, err)
		}
	}
}

func TestMigrateCommand_ValidatesFlags(t *testing.T) {
	_, err := execute(context.Background(), t, "migrate", "status",
		"--clickhouse-url", "clickhouse://h:9000", "--clickhouse-database", "a-b")
	if err == nil || !strings.Contains(err.Error(), "--clickhouse-database") {
		t.Fatalf("error = %v, want invalid database", err)
	}
}

func TestMigrateCommand_URLFromEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_CLICKHOUSE_URL", "clickhouse://h:9000")
	t.Setenv("COST_COLLECTOR_CLICKHOUSE_DATABASE", "a-b")
	_, err := execute(context.Background(), t, "migrate", "status")
	// The env URL passes the URL check; the next error is the database name from env.
	if err == nil || strings.Contains(err.Error(), "--clickhouse-url is required") || !strings.Contains(err.Error(), "--clickhouse-database") {
		t.Fatalf("error = %v, want the env URL accepted and the env database rejected", err)
	}
}

func TestMigrateCommand_Tree(t *testing.T) {
	root := NewRootCommand()
	m, _, err := root.Find([]string{"migrate"})
	if err != nil || m.Name() != "migrate" {
		t.Fatalf("Find migrate = %v, %v", m, err)
	}
	var names []string
	for _, c := range m.Commands() {
		names = append(names, c.Name())
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"down", "status", "up"}) {
		t.Fatalf("subcommands = %v, want [down status up]", names)
	}
	flags := []string{"clickhouse-url", "clickhouse-database", "clickhouse-username", "clickhouse-username-file",
		"clickhouse-password", "clickhouse-password-file"}
	for _, c := range m.Commands() {
		for _, f := range flags {
			if c.InheritedFlags().Lookup(f) == nil {
				t.Errorf("migrate %s: missing flag --%s", c.Name(), f)
			}
		}
	}
	if serve, _, _ := root.Find([]string{"serve"}); serve.Flags().Lookup("clickhouse-migrate") != nil {
		t.Error("serve has a --clickhouse-migrate flag")
	}
	out, err := execute(context.Background(), t, "migrate")
	if err != nil || !strings.Contains(out, "Available Commands") {
		t.Fatalf("migrate alone: out = %q, err = %v, want help", out, err)
	}
}

func TestAuthFlagDefaults(t *testing.T) {
	a := NewOptions().IngestAuth
	if a.JWKSRefreshInterval != 15*time.Minute || a.JWKSMinRefreshInterval != time.Minute || a.ClockSkew != time.Minute ||
		a.TenantClaim != "tenant_id" || a.RoleClaim != "role" || a.RequiredRole != "cost-agent" ||
		!slices.Equal(a.Algorithms, []string{"ES256", "EdDSA", "RS256"}) {
		t.Fatalf("defaults = %+v", a)
	}
}

func TestAuthFlagsFromEnvAndFlag(t *testing.T) {
	out, err := execute(context.Background(), t, "serve", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"auth-ingest-jwks-file", "auth-ingest-jwks-url", "auth-ingest-jwks-ca-file", "auth-ingest-jwks-refresh-interval",
		"auth-ingest-jwks-min-refresh-interval", "auth-ingest-issuer", "auth-ingest-audience", "auth-ingest-tenant-claim", "auth-ingest-role-claim",
		"auth-ingest-required-role", "auth-ingest-algorithms", "auth-ingest-clock-skew"} {
		if !strings.Contains(out, "--"+f) {
			t.Errorf("help lacks --%s", f)
		}
	}
	// The env variable sets the flag: the invalid algorithm shows in the validation error.
	t.Setenv("COST_COLLECTOR_AUTH_INGEST_ALGORITHMS", "HS256")
	_, err = execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "HS256") {
		t.Fatalf("error = %v, want the algorithm error from env", err)
	}
}

func TestAuthJWKSFileFromEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_AUTH_INGEST_JWKS_FILE", "/nonexistent")
	_, err := execute(context.Background(), t, "serve", "--ingest-grpc-listen", "tcp://"+freeAddr(t), "--listen-address", freeAddr(t))
	if err == nil || !strings.Contains(err.Error(), "/nonexistent") {
		t.Fatalf("error = %v, want a load error for the env path", err)
	}
}

func TestServeRejectsMissingJWKSFile(t *testing.T) {
	_, err := execute(context.Background(), t, "--log-level", "error", "serve", "--listen-address", freeAddr(t),
		"--ingest-grpc-listen", "tcp://"+freeAddr(t), "--auth-ingest-jwks-file", "/nonexistent")
	if err == nil || !strings.Contains(err.Error(), "JWK set") {
		t.Fatalf("error = %v, want a JWK set load error", err)
	}
}

func TestNewVerifierOnlyWhenNeeded(t *testing.T) {
	o := NewOptions()
	o.IngestGRPCListen = []string{"unix:///run/cost/grpc.sock", "tcp://:9090?auth=none"}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	gv, nv, ready, err := newIngestVerifiers(t.Context(), logr.Discard(), o, nil)
	if gv != nil || nv != nil || ready != nil || err != nil {
		t.Fatalf("newIngestVerifiers() = %v, %v, %v, %v; want all nil", gv, nv, ready != nil, err)
	}
}

func TestNewVerifierForNATSWithFile(t *testing.T) {
	o := NewOptions()
	o.NATS = NATSOptions{IngestEnabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
	o.IngestAuth.JWKSFile = writeJWKS(t)
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	gv, nv, ready, err := newIngestVerifiers(t.Context(), logr.Discard(), o, nil)
	if err != nil || gv == nil || gv != nv || ready == nil || !ready() {
		t.Fatalf("newIngestVerifiers() = %v, %v, %v, %v; want one ready JWT verifier for both", gv, nv, ready != nil, err)
	}
}

func TestServeReadyWaitsForJWKSURL(t *testing.T) {
	var status atomic.Int64
	status.Store(http.StatusInternalServerError)
	body := jwksJSON(t)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
		if status.Load() == http.StatusOK {
			_, _ = w.Write(body)
		}
	}))
	defer ts.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
		"--ingest-grpc-listen", "tcp://"+freeAddr(t), "--auth-ingest-jwks-url", ts.URL, "--auth-ingest-jwks-ca-file", caFile,
		"--auth-ingest-jwks-min-refresh-interval", "100ms")

	readyz := func() int {
		resp, err := probeClient.Get("http://" + addr + "/readyz")
		if err != nil {
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	deadline := time.Now().Add(10 * time.Second)
	for readyz() != http.StatusServiceUnavailable {
		if time.Now().After(deadline) {
			t.Fatal("/readyz did not answer 503 while the JWK set URL fails")
		}
		time.Sleep(20 * time.Millisecond)
	}
	status.Store(http.StatusOK)
	waitReady(t, addr, errc)
	cancel()
	waitStopped(t, errc, 5*time.Second)
}

// apiGet sends GET path with an optional bearer token and returns the status and the body.
func apiGet(t *testing.T, addr, path, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	return resp.StatusCode, b.String()
}

// apiToken signs a token for the API with the given role and tenants.
func apiToken(t *testing.T, iss *authtest.Issuer, role string, tenants []string) string {
	t.Helper()
	return iss.Token(t, map[string]any{
		"tenant_id": tenants, "role": role, "sub": "alice",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	})
}

// writeIssuerJWKS writes the public JWK set of iss to a file and returns its path.
func writeIssuerJWKS(t *testing.T, iss *authtest.Issuer) string {
	t.Helper()
	b, err := json.Marshal(iss.Public)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "jwks.json")
	if err := os.WriteFile(keyFile, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return keyFile
}

func TestServeAPI(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	keyFile := writeIssuerJWKS(t, iss)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
		"--analytics-api-enabled", "--auth-analytics-api-jwks-file", keyFile,
		"--data-api-enabled", "--auth-data-api-jwks-file", keyFile)
	waitReady(t, addr, errc)

	reader := apiToken(t, iss, "cost-reader", []string{"t1", "t2"})
	user := apiToken(t, iss, "cost-user", []string{"t1"})
	tests := []struct {
		path, token string
		want        int
	}{
		{"/api/v1/analytics/whoami", reader, http.StatusOK},
		{"/api/v1/analytics/whoami", user, http.StatusUnauthorized},
		{"/api/v1/analytics/whoami", apiToken(t, iss, "cost-agent", []string{"t1"}), http.StatusUnauthorized},
		{"/api/v1/data/whoami", user, http.StatusOK},
		{"/api/v1/data/whoami", reader, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		if code, body := apiGet(t, addr, tt.path, tt.token); code != tt.want {
			t.Errorf("%s = %d %s, want %d", tt.path, code, body, tt.want)
		}
	}
	if _, body := apiGet(t, addr, "/api/v1/analytics/whoami", reader); !strings.Contains(body, "t1") || !strings.Contains(body, "t2") {
		t.Fatalf("analytics whoami = %s, want both tenants", body)
	}
	if code, _ := apiGet(t, addr, "/healthz", "x"); code != http.StatusOK {
		t.Fatalf("/healthz with a bearer header = %d, want 200", code)
	}
	cancel()
	waitStopped(t, errc, 5*time.Second)
}

func TestServeAPIBasePath(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
		"--http-api-base-path", "/cost-collector/v1",
		"--analytics-api-enabled", "--auth-analytics-api-jwks-file", writeIssuerJWKS(t, iss))
	waitReady(t, addr, errc)
	reader := apiToken(t, iss, "cost-reader", []string{"t1"})
	for path, want := range map[string]int{
		"/cost-collector/v1/analytics/whoami": http.StatusOK,
		"/api/v1/analytics/whoami":            http.StatusNotFound,
	} {
		if code, body := apiGet(t, addr, path, reader); code != want {
			t.Errorf("%s = %d %s, want %d", path, code, body, want)
		}
	}
	if code, body := apiGet(t, addr, "/api/docs/swagger.json", ""); code != http.StatusOK || !strings.Contains(body, `"basePath": "/cost-collector/v1"`) {
		t.Errorf("swagger.json = %d, basePath not /cost-collector/v1: %.200s", code, body)
	}
	cancel()
	waitStopped(t, errc, 5*time.Second)
}

func TestServeAPIDocsDisabled(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
		"--http-api-docs-enabled=false",
		"--analytics-api-enabled", "--auth-analytics-api-jwks-file", writeIssuerJWKS(t, iss))
	waitReady(t, addr, errc)
	for _, path := range []string{"/api/docs", "/api/docs/swagger.json"} {
		if code, _ := apiGet(t, addr, path, ""); code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, code)
		}
	}
	if code, _ := apiGet(t, addr, "/api/v1/analytics/whoami", apiToken(t, iss, "cost-reader", []string{"t1"})); code != http.StatusOK {
		t.Errorf("analytics whoami with docs off = %d, want 200", code)
	}
	cancel()
	waitStopped(t, errc, 5*time.Second)
}

func TestHTTPAPIDocsEnabledByDefault(t *testing.T) {
	if !NewOptions().HTTPAPIDocsEnabled {
		t.Fatal("HTTPAPIDocsEnabled is false by default, want true")
	}
}

func TestValidateHTTPAPIBasePath(t *testing.T) {
	for _, tc := range []struct {
		base string
		ok   bool
	}{
		{"/api/v1", true},
		{"/cost-collector/v1", true},
		{"/v1", true},
		{"", false},
		{"/", false},
		{"api/v1", false},
		{"/api/v1/", false},
		{"/api//v1", false},
		{"/api/v 1", false},
		{"/api/docs", false},
		{"/api/docs/v1", false},
		{"/healthz", false},
		{"/readyz/v1", false},
	} {
		o := NewOptions()
		o.HTTPAPIBasePath = tc.base
		err := o.Validate()
		if tc.ok && err != nil {
			t.Errorf("%q: unexpected error %v", tc.base, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "--http-api-base-path")) {
			t.Errorf("%q: error %v, want one about --http-api-base-path", tc.base, err)
		}
	}
}

func TestServeAPIDisabledAnswers404(t *testing.T) {
	iss := authtest.NewIssuer(t, "ES256")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	// Only the analytics API is on. The data API and the old path answer 404.
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
		"--analytics-api-enabled", "--auth-analytics-api-jwks-file", writeIssuerJWKS(t, iss))
	waitReady(t, addr, errc)
	for _, path := range []string{"/api/v1/data/whoami", "/api/v1/whoami"} {
		if code, _ := apiGet(t, addr, path, apiToken(t, iss, "cost-user", []string{"t1"})); code != http.StatusNotFound {
			t.Fatalf("%s = %d, want 404", path, code)
		}
	}
	cancel()
	waitStopped(t, errc, 5*time.Second)
}

func TestServeAPIKeySourceDownKeepsReadyz(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := freeAddr(t)
	errc := startServe(ctx, t, "--log-level", "error", "serve", "--listen-address", addr, "--nats-store-dir", t.TempDir(),
		"--data-api-enabled", "--auth-data-api-jwks-url", ts.URL, "--auth-data-api-jwks-ca-file", caFile)
	waitReady(t, addr, errc)
	if code, body := apiGet(t, addr, "/api/v1/data/whoami", "x"); code != http.StatusServiceUnavailable {
		t.Fatalf("whoami with a failing key source = %d %s, want 503", code, body)
	}
	cancel()
	waitStopped(t, errc, 5*time.Second)
}
