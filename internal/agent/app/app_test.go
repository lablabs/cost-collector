package app

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// execute runs the root command with args and returns its output and error.
func execute(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func TestHelpListsAgentAndControllerRuntimeFlags(t *testing.T) {
	out, err := execute(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--leader-elect", "--health-probe-bind-address", "--zap-devel", "--zap-log-level", "--kubeconfig", "COST_AGENT_"} {
		if !strings.Contains(out, flag) {
			t.Errorf("help does not contain %s:\n%s", flag, out)
		}
	}
}

func TestZapBoolFlagParses(t *testing.T) {
	// An empty probe address fails validation, so the agent does not start.
	// A parse error of --zap-devel would come first, with a different message.
	_, err := execute(t, "--zap-devel", "--zap-log-level=debug", "--health-probe-bind-address=")
	if err == nil || !strings.Contains(err.Error(), "--health-probe-bind-address") {
		t.Fatalf("error = %v, want validation error only", err)
	}
}

func TestEnvSetsFlag(t *testing.T) {
	t.Setenv("COST_AGENT_HEALTH_PROBE_BIND_ADDRESS", "")
	t.Setenv("COST_AGENT_ZAP_LOG_LEVEL", "loud")
	_, err := execute(t)
	if err == nil || !strings.Contains(err.Error(), "COST_AGENT_ZAP_LOG_LEVEL") {
		t.Fatalf("error = %v, want env parse error", err)
	}
}

func TestValidateJoinsErrors(t *testing.T) {
	o := NewOptions()
	o.ProbeAddr = ""
	o.LeaderElectionID = ""
	err := o.Validate()
	if err == nil || !strings.Contains(err.Error(), "--health-probe-bind-address") || !strings.Contains(err.Error(), "--leader-election-id") {
		t.Fatalf("Validate() = %v, want both errors", err)
	}
}

func TestManagerOptions(t *testing.T) {
	o := NewOptions()
	o.LeaderElectionNS = "cost"
	m := o.ManagerOptions()
	if !m.LeaderElection || m.LeaderElectionNamespace != "cost" || m.LeaderElectionID != "cost-agent.lablabs.io" || m.Scheme == nil {
		t.Fatalf("ManagerOptions() = %+v", m)
	}
}

func TestVersionSubcommand(t *testing.T) {
	out, err := execute(t, "version")
	if err != nil || !strings.Contains(out, "commit") {
		t.Fatalf("version output = %q, err = %v", out, err)
	}
}

func TestManagerOptionsUsesCacheTransforms(t *testing.T) {
	if n := len(NewOptions().ManagerOptions().Cache.ByObject); n != 3 {
		t.Fatalf("Cache.ByObject has %d entries, want 3", n)
	}
}

func TestValidateTransport(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"defaults", func(o *Options) {}, ""},
		{"grpc without endpoint", func(o *Options) { o.Transport = "grpc" }, "--collector-endpoint"},
		{"tls with unix endpoint", func(o *Options) {
			o.Transport, o.CollectorEndpoint, o.CollectorTLS = "grpc", "unix:///s", true
		}, "--collector-tls"},
		{"ca file without tls", func(o *Options) {
			o.Transport, o.CollectorEndpoint, o.CollectorCAFile = "grpc", "dns:///x:443", "/ca"
		}, "--collector-ca-file"},
		{"unknown transport", func(o *Options) { o.Transport = "kafka" }, "--transport"},
		{"grpc with nats url", func(o *Options) {
			o.Transport, o.CollectorEndpoint, o.NATSURL = "grpc", "dns:///x:443", "nats://n:4222"
		}, "--nats-url"},
		{"cluster name with space", func(o *Options) { o.ClusterName = "a b" }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			tt.mutate(o)
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want error that contains %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateNATSTransport(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"valid", func(o *Options) {}, ""},
		{"no url", func(o *Options) { o.NATSURL = "" }, "--nats-url"},
		{"no token file", func(o *Options) { o.CollectorTokenFile = "" }, "--collector-token-file"},
		{"collector tls", func(o *Options) { o.CollectorTLS = true }, "--collector-tls"},
		{"ws url", func(o *Options) { o.NATSURL = "ws://nats:8080" }, ""},
		{"wss url", func(o *Options) { o.NATSURL = "wss://nats.example.com:443" }, ""},
		{"url list", func(o *Options) { o.NATSURL = "nats://a:4222, nats://b:4222" }, ""},
		{"tls url", func(o *Options) { o.NATSURL = "tls://nats:4222" }, "--nats-url"},
		{"no scheme", func(o *Options) { o.NATSURL = "nats:4222" }, "--nats-url"},
		{"userinfo without scheme", func(o *Options) { o.NATSURL = "user:pass@nats:4222" }, "--nats-url"},
		{"user and password", func(o *Options) { o.NATSURL = "nats://user:pass@nats:4222" }, "--nats-url"},
		{"token user", func(o *Options) { o.NATSURL = "wss://tok@nats.example.com:443" }, "--nats-url"},
		{"no host", func(o *Options) { o.NATSURL = "nats://:4222" }, "--nats-url"},
		{"http url", func(o *Options) { o.NATSURL = "https://nats.example.com" }, "--nats-url"},
		{"bad list item", func(o *Options) { o.NATSURL = "nats://a:4222,tls://b:4222" }, "--nats-url"},
		{"ca file with wss url", func(o *Options) { o.NATSURL, o.CollectorCAFile = "wss://nats.example.com:443", "/ca" }, ""},
		{"ca file with tls url", func(o *Options) { o.NATSURL, o.CollectorCAFile = "tls://nats:4222", "/ca" }, "--collector-ca-file"},
		{"ca file with ws url", func(o *Options) { o.NATSURL, o.CollectorCAFile = "ws://nats:8080", "/ca" }, "--collector-ca-file"},
		{"ca file with mixed list", func(o *Options) {
			o.NATSURL, o.CollectorCAFile = "wss://a:443,nats://b:4222", "/ca"
		}, "--collector-ca-file"},
		{"ca file with plain url", func(o *Options) { o.CollectorCAFile = "/ca" }, "--collector-ca-file"},
		{"collector endpoint", func(o *Options) { o.CollectorEndpoint = "dns:///x:443" }, "--collector-endpoint"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.Transport, o.NATSURL, o.CollectorTokenFile = "nats", "nats://nats:4222", "/token"
			o.TenantID, o.ClusterName = "acme", "prod"
			tt.mutate(o)
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want error that contains %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateNATSURLHidesSecrets(t *testing.T) {
	for _, u := range []string{"nats://user:secret@nats:4222", "secret@nats:4222", "user:secret@nats:4222", "tls://user:secret@nats:4222"} {
		o := NewOptions()
		o.Transport, o.NATSURL, o.CollectorTokenFile = "nats", u, "/token"
		o.TenantID, o.ClusterName = "acme", "prod"
		err := o.Validate()
		if err == nil {
			t.Fatalf("Validate(%q) = nil, want an error", u)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("Validate(%q) = %v, want no secret in the error", u, err)
		}
	}
}

func TestValidateReportWindow(t *testing.T) {
	tests := []struct {
		window  time.Duration
		wantErr bool
	}{
		{15 * time.Minute, false},
		{10 * time.Second, false},
		{0, true},
		{500 * time.Millisecond, true},
		{1500 * time.Millisecond, true},
		{7 * time.Minute, true},
	}
	for _, tt := range tests {
		t.Run(tt.window.String(), func(t *testing.T) {
			o := NewOptions()
			o.ReportWindow = tt.window
			err := o.Validate()
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "--report-window") {
				t.Fatalf("Validate() = %v, want error that contains --report-window", err)
			}
		})
	}
}

func TestValidateReportBackfillWindows(t *testing.T) {
	tests := []struct {
		n       int
		wantErr bool
	}{
		{0, false},
		{8, false},
		{-1, true},
		{9, true},
	}
	for _, tt := range tests {
		o := NewOptions()
		o.ReportBackfillWindows = tt.n
		err := o.Validate()
		if !tt.wantErr {
			if err != nil {
				t.Errorf("n=%d: Validate() = %v, want nil", tt.n, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "--report-backfill-windows") {
			t.Errorf("n=%d: Validate() = %v, want error that contains --report-backfill-windows", tt.n, err)
		}
	}
}

func TestReportDefaults(t *testing.T) {
	o := NewOptions()
	if o.ReportWindow != 15*time.Minute || o.ReportBackfillWindows != 1 {
		t.Fatalf("defaults = %s, %d, want 15m0s, 1", o.ReportWindow, o.ReportBackfillWindows)
	}
}

func TestSendIntervalFlagRemoved(t *testing.T) {
	_, err := execute(t, "--send-interval=1s")
	if err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("error = %v, want unknown flag", err)
	}
}

func TestManagerOptionsReleaseOnCancel(t *testing.T) {
	if !NewOptions().ManagerOptions().LeaderElectionReleaseOnCancel {
		t.Fatal("LeaderElectionReleaseOnCancel = false, want true")
	}
}

func TestReportWindowEnv(t *testing.T) {
	t.Setenv("COST_AGENT_REPORT_WINDOW", "30m")
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"--health-probe-bind-address="})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	_ = cmd.ExecuteContext(context.Background())
	got, err := cmd.Flags().GetDuration("report-window")
	if err != nil {
		t.Fatal(err)
	}
	if got != 30*time.Minute {
		t.Fatalf("report-window = %s, want 30m0s", got)
	}
}

func TestPodLabelExcludeDefault(t *testing.T) {
	o := NewOptions()
	if !slices.Equal(o.PodLabelExclude, ledger.DefaultPodLabelExclude) {
		t.Fatalf("PodLabelExclude = %v, want %v", o.PodLabelExclude, ledger.DefaultPodLabelExclude)
	}
}

func TestPodLabelExcludeFlag(t *testing.T) {
	tests := []struct {
		args    []string
		want    []string
		wantErr bool
	}{
		{[]string{"--pod-label-exclude="}, []string{}, false},
		{[]string{"--pod-label-exclude=a,b"}, []string{"a", "b"}, false},
		{[]string{"--pod-label-exclude=a", "--pod-label-exclude=b"}, []string{"a", "b"}, false},
		{[]string{"--pod-label-exclude=a,,b"}, nil, true},
	}
	for _, tt := range tests {
		o := NewOptions()
		fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
		o.AddFlags(fs)
		if err := fs.Parse(tt.args); err != nil {
			t.Fatalf("%v: parse: %v", tt.args, err)
		}
		err := o.Validate()
		if tt.wantErr {
			if err == nil || !strings.Contains(err.Error(), "--pod-label-exclude") {
				t.Errorf("%v: Validate() = %v, want error that contains --pod-label-exclude", tt.args, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: Validate() = %v, want nil", tt.args, err)
		}
		if len(o.PodLabelExclude) != len(tt.want) || !slices.Equal(o.PodLabelExclude, tt.want) {
			t.Errorf("%v: PodLabelExclude = %q, want %q", tt.args, o.PodLabelExclude, tt.want)
		}
	}
}

func TestValidateTenantID(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"token file with tenant and cluster name", func(o *Options) {}, ""},
		{"token file without tenant", func(o *Options) { o.TenantID = "" }, "--tenant-id is required with --collector-token-file"},
		{"tenant with dot", func(o *Options) { o.TenantID = "a.b" }, `--tenant-id "a.b" must not contain`},
		{"token file without cluster name", func(o *Options) { o.ClusterName = "" }, "--cluster-name is required with --collector-token-file"},
		{"cluster name of 128 runes", func(o *Options) { o.ClusterName = strings.Repeat("é", 128) }, ""},
		{"cluster name of 129 runes", func(o *Options) { o.ClusterName = strings.Repeat("é", 129) }, "--cluster-name"},
		{"no token file", func(o *Options) { o.CollectorTokenFile, o.TenantID, o.ClusterName = "", "", "" }, ""},
		{"no token file, long cluster name", func(o *Options) {
			o.CollectorTokenFile, o.TenantID, o.ClusterName = "", "", strings.Repeat("a", 129)
		}, "--cluster-name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.Transport, o.CollectorEndpoint = "grpc", "dns:///collector:9090"
			o.CollectorTokenFile, o.TenantID, o.ClusterName = "/token", "acme", "prod"
			tt.mutate(o)
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want error that contains %q", err, tt.wantErr)
			}
		})
	}
}

func TestTenantIDFlagAndEnv(t *testing.T) {
	t.Setenv("COST_AGENT_TENANT_ID", "t1")
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"--health-probe-bind-address="})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	_ = cmd.ExecuteContext(context.Background())
	got, err := cmd.Flags().GetString("tenant-id")
	if err != nil {
		t.Fatal(err)
	}
	if got != "t1" {
		t.Fatalf("tenant-id = %q, want t1", got)
	}
}

func TestTokenTenantClaimFlagRemoved(t *testing.T) {
	if _, err := execute(t, "--token-tenant-claim=org"); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("error = %v, want unknown flag", err)
	}
}

func TestReadyFailureThresholdValidate(t *testing.T) {
	o := NewOptions()
	if o.ReadyFailureThreshold != 5 {
		t.Fatalf("default = %d, want 5", o.ReadyFailureThreshold)
	}
	for _, n := range []int{0, -1} {
		o.ReadyFailureThreshold = n
		err := o.Validate()
		if err == nil || !strings.Contains(err.Error(), "--ready-failure-threshold must be at least 1") {
			t.Errorf("n=%d: Validate() = %v, want --ready-failure-threshold must be at least 1", n, err)
		}
	}
	o.ReadyFailureThreshold = 1
	if err := o.Validate(); err != nil {
		t.Errorf("n=1: Validate() = %v, want nil", err)
	}
}

func TestReadyFailureThresholdFlag(t *testing.T) {
	o := NewOptions()
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	o.AddFlags(fs)
	if err := fs.Parse([]string{"--ready-failure-threshold=7"}); err != nil {
		t.Fatal(err)
	}
	if o.ReadyFailureThreshold != 7 {
		t.Fatalf("ReadyFailureThreshold = %d, want 7", o.ReadyFailureThreshold)
	}
}

func TestCollectorHealth(t *testing.T) {
	tests := []struct {
		name string
		set  func(o *Options)
		want bool
	}{
		{"local grpc", func(o *Options) { o.Transport = "grpc"; o.CollectorEndpoint = "unix:///run/c.sock" }, false},
		{"remote grpc", func(o *Options) {
			o.Transport = "grpc"
			o.CollectorEndpoint = "dns:///c:443"
			o.CollectorTokenFile = "/t"
		}, true},
		{"nats", func(o *Options) {
			o.Transport = "nats"
			o.NATSURL = "nats://c:4222"
			o.CollectorTokenFile = "/t"
		}, true},
	}
	for _, tc := range tests {
		o := NewOptions()
		tc.set(o)
		if got := collectorHealth(o, logr.Discard()) != nil; got != tc.want {
			t.Errorf("%s: collectorHealth != nil is %v, want %v", tc.name, got, tc.want)
		}
	}
}
