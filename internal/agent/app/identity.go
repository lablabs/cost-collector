package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/lablabs/cost-collector/internal/agent/clusterid"
	"github.com/lablabs/cost-collector/internal/identity"
)

// localTenant is the tenant ID of an agent without a token file.
const localTenant = "local"

// clusterIDTimeout limits the time to read the cluster ID from the API server.
const clusterIDTimeout = 30 * time.Second

// loadIdentity reads the collector token file and the cluster ID, and returns the agent identity and the token.
// The tenant is --tenant-id. Without --collector-token-file, the tenant is "local" and the token is empty.
// The agent does not parse the token; only the collector checks it.
// The reader must work before the manager cache starts, for example the manager API reader.
// log gets one Info line when --tenant-id is set without --collector-token-file.
func loadIdentity(ctx context.Context, reader client.Reader, o *Options, log logr.Logger) (identity.Identity, string, error) {
	id := identity.Identity{TenantID: localTenant, ClusterName: o.ClusterName}
	var token string
	if o.CollectorTokenFile == "" && o.TenantID != "" {
		log.Info("--tenant-id is ignored without --collector-token-file; the tenant is local", "tenantID", o.TenantID)
	}
	if o.CollectorTokenFile != "" {
		b, err := os.ReadFile(o.CollectorTokenFile)
		if err != nil {
			return identity.Identity{}, "", fmt.Errorf("read collector token file: %w", err)
		}
		token = strings.TrimSpace(string(b))
		id.TenantID = o.TenantID
	}
	idCtx, cancel := context.WithTimeout(ctx, clusterIDTimeout)
	defer cancel()
	clusterID, err := clusterid.Get(idCtx, reader)
	if err != nil {
		return identity.Identity{}, "", fmt.Errorf("find cluster ID: %w", err)
	}
	if err := identity.ValidSubjectToken("cluster_id", clusterID); err != nil {
		return identity.Identity{}, "", fmt.Errorf("invalid cluster ID from the kube-system namespace UID: %w", err)
	}
	id.ClusterID = clusterID
	return id, token, nil
}
