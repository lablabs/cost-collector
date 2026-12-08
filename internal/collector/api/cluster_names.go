package api

import "net/http"

// clusterNames returns the cluster names of the tenants. A store error is logged, and the answer uses the cluster IDs.
func (h costHandlers) clusterNames(r *http.Request, tenantIDs []string) map[string]string {
	names, err := h.costs.ClusterNames(r.Context(), tenantIDs)
	if err != nil {
		h.log.Error(err, "cluster names query failed; the answer uses cluster IDs")
		return nil
	}
	return names
}

// nameOfCluster returns the name of a cluster ID in any tenant of names, or the ID when no agent sends a name.
func nameOfCluster(names map[string]string, cluster string) string {
	for k, n := range names {
		if len(k) > len(cluster) && k[len(k)-len(cluster)-1:] == "/"+cluster {
			return n
		}
	}
	return cluster
}
