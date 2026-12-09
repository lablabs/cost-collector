package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

// CostReader reads allocation data for the analytics API.
type CostReader interface {
	Allocation(ctx context.Context, q costs.AllocationQuery) (costs.AllocationResult, error)
	Values(ctx context.Context, q costs.ValuesQuery) ([]string, error)
	ClusterNames(ctx context.Context, tenants []string) (map[string]string, error)
	LabelKeys(ctx context.Context, q costs.LabelKeysQuery) ([]costs.LabelKey, error)
}

// ValueItem is one item of the values answer. Text is set for the field cluster: the cluster name, or the ID without a name.
type ValueItem struct {
	Value string `json:"value"`
	Text  string `json:"text,omitempty"`
}

// ValuesResponse is the JSON body of the values endpoint.
type ValuesResponse struct {
	Data []ValueItem `json:"data"`
}

// costHandlers holds what the cost routes need.
type costHandlers struct {
	costs CostReader
	log   logr.Logger
}

// tenants returns the tenants of the token; it writes the error answer and returns false when there is none.
func tenants(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	p, ok := PrincipalFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "missing bearer token")
		return nil, false
	}
	if len(p.TenantIDs) == 0 {
		writeError(w, http.StatusForbidden, "no tenant in token")
		return nil, false
	}
	return p.TenantIDs, true
}

// storeError logs a store error and writes the 500 answer without the error text.
func (h costHandlers) storeError(w http.ResponseWriter, msg string, err error) {
	h.log.Error(err, msg)
	writeError(w, http.StatusInternalServerError, "internal error")
}

// writeJSON writes v as a 200 JSON answer.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// allocation answers the allocation query for the tenants of the token.
//
//	@Summary		Cost allocation of pods to groups
//	@Description	Splits the node cost over the pods by their run time and sums it by the aggregate keys. Pod keys: namespace, workload, label:<key>, namespace_label:<key>. Node keys: node_pool (node label karpenter.sh/nodepool, else eks.amazonaws.com/nodegroup, else karpenter.sh/provisioner-name), node_label:<key>, instance_type, capacity_type, price_source, node. With only node keys (and cluster) and no namespace filter, the answer is the node cost of each group: rows of kind node with node_hours. The tenants come from the token. The step is rounded up to a multiple of 15m and to the largest node cost window of the range; the rows report the step used. Filter syntax (OpenCost filter v2 subset): key:"v1","v2" matches one of the values, key!:"v" matches none; join clauses with + (AND); "" matches a missing value; "*" matches every value (for Grafana All). Repeated filter parameters combine by AND. Pod clauses (namespace, workload, label[k], namespace_label[k]) filter after the split: each pod keeps its share, and the answer has no unallocated row. Node clauses (cluster, node_pool, node_label[k], instance_type, capacity_type, price_source, node) select the nodes before the split: the unallocated row of the selected nodes stays. Example: filter=label[example.com/environment]:"prod"+node_pool!:""
//	@Security		BearerAuth
//	@Produce		json
//	@Param			from				query		string		true	"Start of the range: epoch milliseconds or RFC3339"
//	@Param			to					query		string		true	"End of the range (exclusive): epoch milliseconds or RFC3339"
//	@Param			step				query		string		false	"Bucket size, for example 15m, 1h, 1d or 1w; empty gives one total per group"
//	@Param			aggregate			query		string		false	"Comma list of cluster, namespace, workload, label:<key>, namespace_label:<key>, node_pool, node_label:<key>, instance_type, capacity_type, price_source, node"	default(cluster)
//	@Param			cluster				query		[]string	false	"Only these clusters; repeat or use a comma list"																												collectionFormat(multi)
//	@Param			namespace			query		[]string	false	"Only these namespaces; repeat or use a comma list"																												collectionFormat(multi)
//	@Param			filter				query		string		false	"Filter clauses joined with +; keys: cluster, namespace, workload, label[key], namespace_label[key], node_pool, node_label[key], instance_type, capacity_type, price_source, node; see the description for the syntax"
//	@Param			exclude_daemonsets	query		string		false	"all, none or a comma list of namespaces"	default(all)
//	@Param			format				query		string		false	"long or wide; wide needs step"				Enums(long, wide)			default(long)
//	@Param			metric				query		string		false	"Value of the wide format"					Enums(cost_per_hour, cost)	default(cost_per_hour)
//	@Success		200					{object}	allocationResponse
//	@Failure		400,401,403,500,503	{object}	ErrorResponse
//	@Router			/analytics/allocation [get]
func (h costHandlers) allocation(w http.ResponseWriter, r *http.Request) {
	tenantIDs, ok := tenants(w, r)
	if !ok {
		return
	}
	if h.costs == nil {
		writeError(w, http.StatusServiceUnavailable, "storage not configured")
		return
	}
	p, err := parseAllocationParams(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if p.Format == "wide" && p.Query.Step == 0 {
		writeError(w, http.StatusBadRequest, "format=wide needs step")
		return
	}
	p.Query.Tenants = tenantIDs
	res, err := h.costs.Allocation(r.Context(), p.Query)
	if err != nil {
		h.storeError(w, "allocation query failed", err)
		return
	}
	if step := p.Query.Step; step > 0 && res.MaxWindow > step {
		// A node cost window is longer than the step: one retry with a larger step, on a range aligned to it.
		step = roundStep(step, res.MaxWindow)
		if step != p.Query.Step {
			p.Query.Step = step
			p.Query.From, p.Query.To = alignRange(p.Query.From, p.Query.To, step)
			if err := checkBuckets(p.Query.From, p.Query.To, step); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if res, err = h.costs.Allocation(r.Context(), p.Query); err != nil {
				h.storeError(w, "allocation query failed", err)
				return
			}
		}
	}
	p.Names = h.clusterNames(r, tenantIDs)
	p.Nodes = costs.NodeOnly(p.Query)
	resp, err := shapeAllocation(p, res)
	if err != nil {
		h.storeError(w, "allocation shape failed", err)
		return
	}
	writeJSON(w, resp)
}

// values lists the values of one group field for the tenants of the token.
//
//	@Summary		Values of a group field
//	@Description	Lists the distinct non-empty values of one group field in the range. Filter syntax (OpenCost filter v2 subset): key:"v1","v2" matches one of the values, key!:"v" matches none; join clauses with + (AND); "" matches a missing value; "*" matches every value (for Grafana All). Repeated filter parameters combine by AND. Keys: cluster, namespace, workload, label[k]; for a namespace_label field only cluster and namespace. Other keys give 400. Example: field=label:example.com/team&filter=label[example.com/environment]:"prod"
//	@Security		BearerAuth
//	@Produce		json
//	@Param			from				query		string		true	"Start of the range: epoch milliseconds or RFC3339"
//	@Param			to					query		string		true	"End of the range (exclusive): epoch milliseconds or RFC3339"
//	@Param			field				query		string		true	"cluster, namespace, workload, label, label:<key>, namespace_label or namespace_label:<key>; label without key lists the label keys; for cluster, text is the cluster name"
//	@Param			cluster				query		[]string	false	"Only these clusters; repeat or use a comma list"	collectionFormat(multi)
//	@Param			filter				query		string		false	"Filter clauses joined with +; keys: cluster, namespace, workload, label[key]; for a namespace_label field only cluster and namespace; see the description for the syntax"
//	@Success		200					{object}	ValuesResponse
//	@Failure		400,401,403,500,503	{object}	ErrorResponse
//	@Router			/analytics/allocation/values [get]
func (h costHandlers) values(w http.ResponseWriter, r *http.Request) {
	tenantIDs, ok := tenants(w, r)
	if !ok {
		return
	}
	if h.costs == nil {
		writeError(w, http.StatusServiceUnavailable, "storage not configured")
		return
	}
	q, err := parseValuesParams(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	q.Tenants = tenantIDs
	vals, err := h.costs.Values(r.Context(), q)
	if err != nil {
		h.storeError(w, "values query failed", err)
		return
	}
	var names map[string]string
	if q.Field.Kind == costs.GroupCluster {
		names = h.clusterNames(r, tenantIDs)
	}
	items := make([]ValueItem, len(vals))
	for i, v := range vals {
		items[i] = ValueItem{Value: v}
		if q.Field.Kind == costs.GroupCluster {
			items[i].Text = nameOfCluster(names, v)
		}
	}
	writeJSON(w, ValuesResponse{Data: items})
}
