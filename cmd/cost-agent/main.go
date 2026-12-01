// Command cost-agent runs in a customer cluster and watches cost-relevant objects.
// The command tree is in internal/agent/app.
package main

import (
	"fmt"
	"os"

	// Import all Kubernetes client auth plugins (e.g. OIDC, exec) for out-of-cluster runs.
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/lablabs/cost-collector/internal/agent/app"
)

func main() {
	if err := app.NewRootCommand().ExecuteContext(ctrl.SetupSignalHandler()); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
