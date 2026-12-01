package app

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/lablabs/cost-collector/internal/identity"
)

// execute runs the root command with args and returns its output and error.
func execute(ctx context.Context, t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(ctx)
	return out.String(), err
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
	errc := make(chan error, 1)
	go func() {
		_, err := execute(ctx, t, "--log-level", "error", "serve", "--listen-address", "127.0.0.1:18089")
		errc <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://127.0.0.1:18089/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("readyz status = %d", resp.StatusCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("serve returned %v, want nil after cancel", err)
	}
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
	if strings.Contains(out, "only serves health endpoints") || !strings.Contains(out, "gRPC") {
		t.Errorf("root help is stale:\n%s", out)
	}
	out, err = execute(context.Background(), t, "serve", "--help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "gRPC listeners") {
		t.Errorf("serve help does not name the gRPC listeners:\n%s", out)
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
		{"disabled is not checked", func(o *Options) {
			o.NATS.Enabled = false
			o.NATS.ServerName = ""
			o.NATS.StreamReplicas = 2
			o.NATS.Routes = []string{"bad"}
		}, ""},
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
