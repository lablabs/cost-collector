// Package app holds the cost-agent command line: the Options, the cobra
// command tree and the run function.
package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/uuid"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/lablabs/cost-collector/internal/agent/controller"
	"github.com/lablabs/cost-collector/internal/agent/ledger"
	"github.com/lablabs/cost-collector/internal/agent/sender"
	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/version"
)

// EnvPrefix is the prefix of all cost-agent environment variables.
const EnvPrefix = "COST_AGENT"

// NewRootCommand builds the cost-agent command tree. The root command runs the agent.
func NewRootCommand() *cobra.Command {
	o := NewOptions()
	root := cliutil.NewRoot("cost-agent", "Watch cost-relevant Kubernetes objects",
		"cost-agent runs in a customer cluster. It watches Pods, Nodes and Namespaces, and logs a\n"+
			"record when a cost-relevant field changes. When --transport is not none, the leader\n"+
			"sends a report to the collector at each window end (--report-window).\n\n"+
			cliutil.EnvUsage(EnvPrefix, "zap-log-level"),
		EnvPrefix)
	root.Args = cobra.NoArgs
	root.RunE = func(cmd *cobra.Command, _ []string) error {
		if err := o.Validate(); err != nil {
			return err
		}
		return run(cmd.Context(), o)
	}
	// Local flags: "cost-agent version --help" does not list them.
	o.AddFlags(root.Flags())
	root.AddCommand(cliutil.NewVersionCommand())
	return root
}

// run starts the controller manager with the Pod and Node reconcilers and blocks until ctx is done.
// With a transport, it also adds the ledger, the Namespace reconciler and the Reporter.
func run(ctx context.Context, o *Options) error {
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&o.Zap)))
	log := ctrl.Log.WithName("setup")
	log.Info("starting cost-agent", "version", version.String())

	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("load kubeconfig: %w", err)
	}
	mgr, err := ctrl.NewManager(cfg, o.ManagerOptions())
	if err != nil {
		return fmt.Errorf("create manager: %w", err)
	}
	recordLog := ctrl.Log.WithName("records")
	// Without a transport, nothing reads or prunes the ledger, so the reconcilers get no ledger.
	var l *ledger.Ledger
	if o.Transport != "none" {
		f, err := ledger.NewLabelFilter(o.PodLabelExclude)
		if err != nil {
			return fmt.Errorf("pod label filter: %w", err)
		}
		l = ledger.New(ledger.WithPodLabelFilter(f))
	}
	if err := controller.NewPodReconciler(mgr.GetClient(), l, recordLog).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up pod reconciler: %w", err)
	}
	if err := controller.NewNodeReconciler(mgr.GetClient(), l, recordLog).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up node reconciler: %w", err)
	}
	if l != nil {
		if err := controller.NewNamespaceReconciler(mgr.GetClient(), l).SetupWithManager(mgr); err != nil {
			return fmt.Errorf("set up namespace reconciler: %w", err)
		}
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return fmt.Errorf("add health check: %w", err)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return fmt.Errorf("add ready check: %w", err)
	}
	if l != nil {
		if err := addReporter(ctx, mgr, l, o, log); err != nil {
			return err
		}
	}
	return mgr.Start(ctx)
}

// addReporter builds the sender of o.Transport and adds the Reporter to mgr.
func addReporter(ctx context.Context, mgr ctrl.Manager, l *ledger.Ledger, o *Options, log logr.Logger) error {
	// The API reader is a direct client. It works before the cache starts.
	id, token, err := loadIdentity(ctx, mgr.GetAPIReader(), o, log)
	if err != nil {
		return err
	}
	s, endpoint, err := newSender(o, id, token, log)
	if err != nil {
		return fmt.Errorf("create sender: %w", err)
	}
	health := collectorHealth(o, ctrl.Log.WithName("reporter"))
	if health != nil {
		if err := mgr.AddReadyzCheck("collector", health.Check); err != nil {
			_ = s.Close()
			return fmt.Errorf("add collector ready check: %w", err)
		}
	}
	r := sender.NewReporter(l, controller.SeedLedger(mgr.GetClient()), s, sender.ReporterConfig{
		Window:          o.ReportWindow,
		BackfillWindows: o.ReportBackfillWindows,
		Session:         string(uuid.NewUUID()),
		AgentVersion:    version.String(),
		ClusterID:       id.ClusterID,
		ClusterName:     id.ClusterName,
		Health:          health,
	}, ctrl.Log.WithName("reporter"))
	if err := mgr.Add(r); err != nil {
		_ = s.Close()
		return fmt.Errorf("add reporter: %w", err)
	}
	log.Info("reporter added", "transport", o.Transport, "endpoint", endpoint,
		"tenantID", id.TenantID, "clusterID", id.ClusterID, "clusterName", id.ClusterName,
		"window", o.ReportWindow, "backfillWindows", o.ReportBackfillWindows)
	return nil
}

// collectorHealth returns the Health of the collector ready check for a remote collector (a token file or a
// NATS URL). It returns nil for a local collector without a token: that collector runs in the same pod.
func collectorHealth(o *Options, log logr.Logger) *sender.Health {
	if o.CollectorTokenFile == "" && o.NATSURL == "" {
		return nil
	}
	return sender.NewHealth(o.ReadyFailureThreshold, log)
}

// newSender builds the sender of o.Transport and returns it with the endpoint that it connects to.
func newSender(o *Options, id identity.Identity, token string, log logr.Logger) (sender.Sender, string, error) {
	slog := ctrl.Log.WithName("sender")
	if o.Transport == "nats" {
		url := sender.RedactURL(o.NATSURL)
		if strings.HasPrefix(o.NATSURL, "nats://") || strings.HasPrefix(o.NATSURL, "ws://") {
			log.Info("WARNING: the collector token goes over a connection without TLS", "endpoint", url)
		}
		s, err := sender.NewNATSSender(sender.NATSConfig{
			URL:       o.NATSURL,
			Token:     token,
			TenantID:  id.TenantID,
			ClusterID: id.ClusterID,
			CAFile:    o.CollectorCAFile,
		}, slog)
		return s, url, err
	}
	if token != "" && !o.CollectorTLS {
		log.Info("WARNING: the collector token goes over a connection without TLS", "endpoint", o.CollectorEndpoint)
	}
	s, err := sender.NewGRPCSender(sender.GRPCConfig{
		Endpoint: o.CollectorEndpoint,
		TLS:      o.CollectorTLS,
		CAFile:   o.CollectorCAFile,
		Token:    token,
	})
	return s, o.CollectorEndpoint, err
}
