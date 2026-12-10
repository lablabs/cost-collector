package app

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/lablabs/cost-collector/internal/agent/controller"
	"github.com/lablabs/cost-collector/internal/agent/ledger"
	"github.com/lablabs/cost-collector/internal/identity"
)

const (
	// minReportWindow is the shortest allowed --report-window.
	minReportWindow = time.Second
	// maxBackfillWindows is the largest allowed --report-backfill-windows.
	maxBackfillWindows = 8
	// maxClusterNameRunes is the largest allowed number of characters in --cluster-name.
	maxClusterNameRunes = 128
)

// scheme holds the API types that the agent reads.
var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
}

// Options holds all settings of cost-agent.
type Options struct {
	MetricsAddr      string
	ProbeAddr        string
	LeaderElect      bool
	LeaderElectionID string
	LeaderElectionNS string
	// Transport selects how the agent sends data: none, grpc or nats.
	Transport string
	// NATSURL is the URL of the collector NATS server.
	NATSURL string
	// CollectorEndpoint is the gRPC target of the collector.
	CollectorEndpoint string
	// CollectorTLS enables TLS on the collector connection.
	CollectorTLS bool
	// CollectorCAFile is a CA bundle that verifies the collector certificate.
	CollectorCAFile string
	// CollectorTokenFile is the path of the JWT that the agent sends to the collector.
	CollectorTokenFile string
	// TenantID is the tenant of the agent. It is required with CollectorTokenFile.
	TenantID string
	// ClusterName is a display name for the cluster.
	ClusterName string
	// ReportWindow is the length of one report window. It divides one hour exactly.
	ReportWindow time.Duration
	// ReportBackfillWindows is the number of complete windows that the agent reports at start.
	ReportBackfillWindows int
	// PodLabelExclude holds the glob patterns of the pod label keys that the agent does not send.
	PodLabelExclude []string
	// ReadyFailureThreshold is the number of failed sends in a row that make the collector check fail.
	ReadyFailureThreshold int
	// Zap holds the controller-runtime log settings (--zap-* flags).
	Zap zap.Options
}

// NewOptions returns Options with the default values.
func NewOptions() *Options {
	return &Options{
		MetricsAddr:           "0",
		ProbeAddr:             ":8081",
		LeaderElect:           true,
		LeaderElectionID:      "cost-agent.lablabs.io",
		Transport:             "none",
		ReportWindow:          15 * time.Minute,
		ReportBackfillWindows: 1,
		PodLabelExclude:       slices.Clone(ledger.DefaultPodLabelExclude),
		ReadyFailureThreshold: 5,
	}
}

// AddFlags registers the agent flags and the controller-runtime --zap-* and --kubeconfig flags.
func (o *Options) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.MetricsAddr, "metrics-bind-address", o.MetricsAddr, "Address of the metrics endpoint, for example :8080. Use 0 to disable it.")
	fs.StringVar(&o.ProbeAddr, "health-probe-bind-address", o.ProbeAddr, "Address of the health probe endpoint (/healthz, /readyz).")
	fs.BoolVar(&o.LeaderElect, "leader-elect", o.LeaderElect, "Enable leader election. Only the leader runs the controllers.")
	fs.StringVar(&o.LeaderElectionID, "leader-election-id", o.LeaderElectionID, "Name of the leader election lease.")
	fs.StringVar(&o.LeaderElectionNS, "leader-election-namespace", o.LeaderElectionNS, "Namespace of the leader election lease. Empty means the pod namespace.")
	fs.StringVar(&o.Transport, "transport", o.Transport, "How the agent sends data to the collector: none, grpc or nats.")
	fs.StringVar(&o.NATSURL, "nats-url", o.NATSURL, "NATS URL of the collector: nats://, ws:// or wss://<host>:<port>, without user info. For example nats://collector-nats:4222 or wss://nats.example.com:443. Required for --transport=nats.")
	fs.StringVar(&o.CollectorEndpoint, "collector-endpoint", o.CollectorEndpoint, "gRPC target of the collector, for example dns:///collector:9090 or unix:///run/collector.sock. Required for --transport=grpc.")
	fs.BoolVar(&o.CollectorTLS, "collector-tls", o.CollectorTLS, "Use TLS for the gRPC collector connection (--transport=grpc only). Not allowed with a unix:// endpoint. For NATS, use a wss:// --nats-url.")
	fs.StringVar(&o.CollectorCAFile, "collector-ca-file", o.CollectorCAFile, "Path of a CA bundle that verifies the collector certificate. Requires --collector-tls, or a wss:// --nats-url.")
	fs.StringVar(&o.CollectorTokenFile, "collector-token-file", o.CollectorTokenFile, "Path of the file that holds the JWT for the collector. Required for --transport=nats.")
	fs.StringVar(&o.TenantID, "tenant-id", o.TenantID, "Tenant ID of the agent. It sets the NATS subject. Required with --collector-token-file. Without a token file, the tenant is local.")
	fs.StringVar(&o.ClusterName, "cluster-name", o.ClusterName, "Display name of the cluster, at most 128 characters. Required with --collector-token-file. The cluster ID comes from the kube-system namespace UID.")
	fs.DurationVar(&o.ReportWindow, "report-window", o.ReportWindow, "Length of one report window. At least 1s, and it must divide one hour exactly, for example 5m, 15m or 60m. The agent sends a report at each window end.")
	fs.IntVar(&o.ReportBackfillWindows, "report-backfill-windows", o.ReportBackfillWindows, "Number of complete windows before the start that the agent reports from the live objects, 0 to 8.")
	fs.IntVar(&o.ReadyFailureThreshold, "ready-failure-threshold", o.ReadyFailureThreshold, "Number of failed sends in a row that make the readiness check collector fail. At least 1. The agent has this check only with --collector-token-file or --nats-url.")
	fs.StringSliceVar(&o.PodLabelExclude, "pod-label-exclude", o.PodLabelExclude, "Glob patterns of the pod label keys that the agent does not send: * matches any characters (also /), ? matches one character. A value replaces the default list; an empty value sends all labels.")

	// controller-runtime binds its flags to a stdlib FlagSet. Copy them into pflag.
	// Use a new FlagSet, not flag.CommandLine: in tests that one also holds the -test.* flags.
	gfs := flag.NewFlagSet("controller-runtime", flag.ContinueOnError)
	o.Zap.BindFlags(gfs)
	config.RegisterFlags(gfs)
	fs.AddGoFlagSet(gfs)
}

// Validate returns all problems in Options as one joined error.
func (o *Options) Validate() error {
	var errs []error
	if o.ProbeAddr == "" {
		errs = append(errs, errors.New("--health-probe-bind-address must not be empty"))
	}
	if o.MetricsAddr == "" {
		errs = append(errs, errors.New("--metrics-bind-address must not be empty; use 0 to disable metrics"))
	}
	if o.LeaderElect && o.LeaderElectionID == "" {
		errs = append(errs, errors.New("--leader-election-id must not be empty when --leader-elect is true"))
	}
	errs = append(errs, o.validateIdentity()...)
	if _, err := ledger.NewLabelFilter(o.PodLabelExclude); err != nil {
		errs = append(errs, fmt.Errorf("--pod-label-exclude: %w; remove the empty item", err))
	}
	switch o.Transport {
	case "none":
	case "grpc":
		if o.CollectorEndpoint == "" {
			errs = append(errs, errors.New("--collector-endpoint must not be empty when --transport is grpc"))
		}
		if o.NATSURL != "" {
			errs = append(errs, errors.New("--nats-url is not allowed when --transport is grpc; use --collector-endpoint"))
		}
	case "nats":
		errs = append(errs, o.validateNATS()...)
	default:
		errs = append(errs, fmt.Errorf("--transport must be none, grpc or nats, got %q", o.Transport))
	}
	if o.CollectorTLS && strings.HasPrefix(o.CollectorEndpoint, "unix:") {
		errs = append(errs, errors.New("--collector-tls is not allowed with a unix:// endpoint"))
	}
	if o.Transport != "nats" && o.CollectorCAFile != "" && !o.CollectorTLS {
		errs = append(errs, errors.New("--collector-ca-file requires --collector-tls"))
	}
	// Windows align to the hour, so a window is whole seconds and 3600 s % window = 0.
	if o.ReportWindow < minReportWindow || o.ReportWindow%time.Second != 0 || time.Hour%o.ReportWindow != 0 {
		errs = append(errs, fmt.Errorf("--report-window must be whole seconds, at least %s, and divide one hour exactly, got %s", minReportWindow, o.ReportWindow))
	}
	if o.ReportBackfillWindows < 0 || o.ReportBackfillWindows > maxBackfillWindows {
		errs = append(errs, fmt.Errorf("--report-backfill-windows must be 0 to %d, got %d", maxBackfillWindows, o.ReportBackfillWindows))
	}
	if o.ReadyFailureThreshold < 1 {
		errs = append(errs, fmt.Errorf("--ready-failure-threshold must be at least 1, got %d", o.ReadyFailureThreshold))
	}
	return errors.Join(errs...)
}

// validateIdentity returns the problems of --tenant-id and --cluster-name.
// A token file needs both, because the collector serves more than one tenant and cluster.
func (o *Options) validateIdentity() []error {
	var errs []error
	if o.CollectorTokenFile != "" {
		if o.TenantID == "" {
			errs = append(errs, errors.New("--tenant-id is required with --collector-token-file"))
		}
		if o.ClusterName == "" {
			errs = append(errs, errors.New("--cluster-name is required with --collector-token-file"))
		}
	}
	if o.TenantID != "" {
		if err := identity.ValidSubjectToken("--tenant-id", o.TenantID); err != nil {
			errs = append(errs, err)
		}
	}
	if n := utf8.RuneCountInString(o.ClusterName); n > maxClusterNameRunes {
		errs = append(errs, fmt.Errorf("--cluster-name must be at most %d characters, got %d", maxClusterNameRunes, n))
	}
	return errs
}

// validateNATS returns the problems of the --transport=nats settings.
// The --nats-url scheme selects TLS, so --collector-tls is not allowed, and --collector-ca-file needs wss://.
func (o *Options) validateNATS() []error {
	var errs []error
	if o.NATSURL == "" {
		errs = append(errs, errors.New("--nats-url must not be empty when --transport is nats"))
	}
	if o.CollectorTokenFile == "" {
		errs = append(errs, errors.New("--collector-token-file must not be empty when --transport is nats"))
	}
	if o.CollectorEndpoint != "" {
		errs = append(errs, errors.New("--collector-endpoint is not allowed when --transport is nats; use --nats-url"))
	}
	if o.CollectorTLS {
		errs = append(errs, errors.New("--collector-tls is not allowed when --transport is nats; use a wss:// --nats-url"))
	}
	allWSS := true
	if o.NATSURL != "" {
		for i, raw := range strings.Split(o.NATSURL, ",") {
			scheme, err := checkNATSURL(strings.TrimSpace(raw))
			if err != nil {
				errs = append(errs, fmt.Errorf("invalid --nats-url (item %d): %w", i+1, err))
			}
			allWSS = allWSS && scheme == "wss"
		}
	}
	if o.CollectorCAFile != "" && !allWSS {
		errs = append(errs, errors.New("--collector-ca-file requires a wss:// --nats-url when --transport is nats"))
	}
	return errs
}

// checkNATSURL returns the scheme of one NATS URL, or an error when the URL is not usable.
// The error never contains the URL, because the URL can hold a secret.
func checkNATSURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("cannot parse the URL")
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "nats", "ws", "wss":
	default:
		return scheme, errors.New("use nats://, ws:// or wss://<host>:<port>; the embedded server has no tls:// listener")
	}
	if u.User != nil {
		return scheme, errors.New("the URL must not contain user info; the agent sends the token from --collector-token-file")
	}
	if u.Opaque != "" || u.Hostname() == "" {
		return scheme, errors.New("the URL must contain a host")
	}
	return scheme, nil
}

// ManagerOptions converts Options into controller-runtime manager options.
func (o *Options) ManagerOptions() ctrl.Options {
	return ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: o.MetricsAddr},
		HealthProbeBindAddress:  o.ProbeAddr,
		LeaderElection:          o.LeaderElect,
		LeaderElectionID:        o.LeaderElectionID,
		LeaderElectionNamespace: o.LeaderElectionNS,
		// Release the Lease at shutdown, so the next leader starts at once.
		LeaderElectionReleaseOnCancel: true,
		Cache:                         controller.CacheOptions(),
	}
}
