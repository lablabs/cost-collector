package app

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/lablabs/cost-collector/internal/agent/controller"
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
	// Transport selects how the agent sends data: none or grpc.
	Transport string
	// CollectorEndpoint is the gRPC target of the collector.
	CollectorEndpoint string
	// CollectorTLS enables TLS on the collector connection.
	CollectorTLS bool
	// CollectorCAFile is a CA bundle that verifies the collector certificate.
	CollectorCAFile string
	// CollectorTokenFile is the path of the JWT that the agent sends to the collector.
	CollectorTokenFile string
	// ClusterName is a display name for the cluster.
	ClusterName string
	// SendInterval is the time between two sends to the collector.
	SendInterval time.Duration
	// Zap holds the controller-runtime log settings (--zap-* flags).
	Zap zap.Options
}

// NewOptions returns Options with the default values.
func NewOptions() *Options {
	return &Options{
		MetricsAddr:      "0",
		ProbeAddr:        ":8081",
		LeaderElect:      true,
		LeaderElectionID: "cost-agent.lablabs.io",
		Transport:        "none",
		SendInterval:     30 * time.Second,
	}
}

// AddFlags registers the agent flags and the controller-runtime --zap-* and --kubeconfig flags.
func (o *Options) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.MetricsAddr, "metrics-bind-address", o.MetricsAddr, "Address of the metrics endpoint, for example :8080. Use 0 to disable it.")
	fs.StringVar(&o.ProbeAddr, "health-probe-bind-address", o.ProbeAddr, "Address of the health probe endpoint (/healthz, /readyz).")
	fs.BoolVar(&o.LeaderElect, "leader-elect", o.LeaderElect, "Enable leader election. Only the leader runs the controllers.")
	fs.StringVar(&o.LeaderElectionID, "leader-election-id", o.LeaderElectionID, "Name of the leader election lease.")
	fs.StringVar(&o.LeaderElectionNS, "leader-election-namespace", o.LeaderElectionNS, "Namespace of the leader election lease. Empty means the pod namespace.")
	fs.StringVar(&o.Transport, "transport", o.Transport, "How the agent sends data to the collector: none or grpc.")
	fs.StringVar(&o.CollectorEndpoint, "collector-endpoint", o.CollectorEndpoint, "gRPC target of the collector, for example dns:///collector:9090 or unix:///run/collector.sock. Required for --transport=grpc.")
	fs.BoolVar(&o.CollectorTLS, "collector-tls", o.CollectorTLS, "Use TLS for the collector connection. Not allowed with a unix:// endpoint.")
	fs.StringVar(&o.CollectorCAFile, "collector-ca-file", o.CollectorCAFile, "Path of a CA bundle that verifies the collector certificate. Requires --collector-tls.")
	fs.StringVar(&o.CollectorTokenFile, "collector-token-file", o.CollectorTokenFile, "Path of the file that holds the JWT for the collector.")
	fs.StringVar(&o.ClusterName, "cluster-name", o.ClusterName, "Display name of the cluster. The cluster ID comes from the kube-system namespace UID.")
	fs.DurationVar(&o.SendInterval, "send-interval", o.SendInterval, "Time between two sends to the collector. For now the agent sends example messages.")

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
	switch o.Transport {
	case "none":
	case "grpc":
		if o.CollectorEndpoint == "" {
			errs = append(errs, errors.New("--collector-endpoint must not be empty when --transport is grpc"))
		}
	default:
		errs = append(errs, fmt.Errorf("--transport must be none or grpc, got %q", o.Transport))
	}
	if o.CollectorTLS && strings.HasPrefix(o.CollectorEndpoint, "unix:") {
		errs = append(errs, errors.New("--collector-tls is not allowed with a unix:// endpoint"))
	}
	if o.CollectorCAFile != "" && !o.CollectorTLS {
		errs = append(errs, errors.New("--collector-ca-file requires --collector-tls"))
	}
	if o.SendInterval <= 0 {
		errs = append(errs, errors.New("--send-interval must be positive"))
	}
	return errors.Join(errs...)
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
		Cache:                   controller.CacheOptions(),
	}
}
