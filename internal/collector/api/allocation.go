package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/go-logr/logr"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

// CostReader reads allocation data for the external API.
type CostReader interface {
	Allocation(ctx context.Context, q costs.AllocationQuery) (costs.AllocationResult, error)
	Values(ctx context.Context, q costs.ValuesQuery) ([]string, error)
}

// ValueItem is one item of the values answer.
type ValueItem struct {
	Value string `json:"value"`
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
//	@Description	Splits the node cost over the pods by their requests and sums it by the aggregate keys. The tenants come from the token. The step is rounded up to a multiple of 15m and to the largest node cost window of the range; the rows report the step used.
//	@Security		BearerAuth
//	@Produce		json
//	@Param			from				query		string		true	"Start of the range: epoch milliseconds or RFC3339"
//	@Param			to					query		string		true	"End of the range (exclusive): epoch milliseconds or RFC3339"
//	@Param			step				query		string		false	"Bucket size, for example 15m, 1h, 1d or 1w; empty gives one total per group"
//	@Param			aggregate			query		string		false	"Comma list of cluster, namespace, workload, label:<key>, namespace_label:<key>"	default(cluster)
//	@Param			cluster				query		[]string	false	"Only these clusters; repeat or use a comma list"									collectionFormat(multi)
//	@Param			namespace			query		[]string	false	"Only these namespaces; repeat or use a comma list"									collectionFormat(multi)
//	@Param			exclude_daemonsets	query		string		false	"all, none or a comma list of namespaces"											default(all)
//	@Param			format				query		string		false	"long or wide; wide needs step"														Enums(long, wide)			default(long)
//	@Param			metric				query		string		false	"Value of the wide format"															Enums(cost_per_hour, cost)	default(cost_per_hour)
//	@Success		200					{object}	allocationResponse
//	@Failure		400,401,403,500,503	{object}	ErrorResponse
//	@Router			/external/allocation [get]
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
	resp, err := shapeAllocation(p, res)
	if err != nil {
		h.storeError(w, "allocation shape failed", err)
		return
	}
	writeJSON(w, resp)
}

// values lists the values of one group field for the tenants of the token.
//
//	@Summary	Values of a group field
//	@Security	BearerAuth
//	@Produce	json
//	@Param		from				query		string		true	"Start of the range: epoch milliseconds or RFC3339"
//	@Param		to					query		string		true	"End of the range (exclusive): epoch milliseconds or RFC3339"
//	@Param		field				query		string		true	"cluster, namespace, workload, label, label:<key>, namespace_label or namespace_label:<key>; label without key lists the label keys"
//	@Param		cluster				query		[]string	false	"Only these clusters; repeat or use a comma list"	collectionFormat(multi)
//	@Success	200					{object}	ValuesResponse
//	@Failure	400,401,403,500,503	{object}	ErrorResponse
//	@Router		/external/allocation/values [get]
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
	items := make([]ValueItem, len(vals))
	for i, v := range vals {
		items[i] = ValueItem{Value: v}
	}
	writeJSON(w, ValuesResponse{Data: items})
}
