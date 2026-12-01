// Package app holds the cost-agent command line: the Options, the cobra
// command tree and the run function.
package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/lablabs/cost-collector/internal/agent/clusterid"
	"github.com/lablabs/cost-collector/internal/agent/controller"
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
		"cost-agent runs in a customer cluster. It watches Pods and Nodes, and logs a\n"+
			"record when a cost-relevant field changes.\n\n"+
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
	if err := controller.NewPodReconciler(mgr.GetClient(), recordLog).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up pod reconciler: %w", err)
	}
	if err := controller.NewNodeReconciler(mgr.GetClient(), recordLog).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up node reconciler: %w", err)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return fmt.Errorf("add health check: %w", err)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return fmt.Errorf("add ready check: %w", err)
	}
	if o.Transport == "grpc" {
		if err := addSender(ctx, mgr, o, log); err != nil {
			return err
		}
	}
	return mgr.Start(ctx)
}

// addSender builds the gRPC sender and adds the example runnable to mgr.
func addSender(ctx context.Context, mgr ctrl.Manager, o *Options, log logr.Logger) error {
	token, tenant := "", "local"
	if o.CollectorTokenFile != "" {
		b, err := os.ReadFile(o.CollectorTokenFile)
		if err != nil {
			return fmt.Errorf("read collector token file: %w", err)
		}
		token = strings.TrimSpace(string(b))
		if tenant, err = identity.TenantFromToken(token); err != nil {
			return fmt.Errorf("collector token file %q: %w", o.CollectorTokenFile, err)
		}
		if !o.CollectorTLS {
			log.Info("WARNING: the collector token goes over a connection without TLS", "endpoint", o.CollectorEndpoint)
		}
	}
	// The API reader is a direct client. It works before the cache starts.
	idCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	clusterID, err := clusterid.Get(idCtx, mgr.GetAPIReader())
	if err != nil {
		return fmt.Errorf("find cluster ID: %w", err)
	}
	s, err := sender.NewGRPCSender(sender.GRPCConfig{
		Endpoint:    o.CollectorEndpoint,
		TLS:         o.CollectorTLS,
		CAFile:      o.CollectorCAFile,
		Token:       token,
		ClusterID:   clusterID,
		ClusterName: o.ClusterName,
	}, ctrl.Log.WithName("sender"))
	if err != nil {
		return fmt.Errorf("create sender: %w", err)
	}
	if err := mgr.Add(sender.NewExampleRunnable(s, o.SendInterval, ctrl.Log.WithName("sender"))); err != nil {
		return fmt.Errorf("add sender: %w", err)
	}
	log.Info("sender started", "transport", o.Transport, "endpoint", o.CollectorEndpoint,
		"tenantID", tenant, "clusterID", clusterID)
	return nil
}
