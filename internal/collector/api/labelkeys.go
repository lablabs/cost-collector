package api

import (
	"net/http"
	"net/url"

	"github.com/lablabs/cost-collector/internal/collector/costs"
)

// LabelKeyItem is one pod label key and the share of the pod run time of the pods that have it.
type LabelKeyItem struct {
	Key       string  `json:"key"`
	CostShare float64 `json:"cost_share"`
}

// LabelKeysResponse is the JSON body of the label keys endpoint.
type LabelKeysResponse struct {
	Data []LabelKeyItem `json:"data"`
}

// labelKeys lists the pod label keys of the tenants of the token, sorted by run time share.
//
//	@Summary		Pod label keys by run time share
//	@Description	Lists the pod label keys in the range, sorted by cost_share: the share of the pod run time of the pods that have the key. Keys with a value on almost every pod (more than 10 pods, more distinct values than 90% of them, and more distinct values than workloads) are left out. Filter syntax (OpenCost filter v2 subset): key:"v1","v2" matches one of the values, key!:"v" matches none; join clauses with + (AND); "" matches a missing value; "*" matches every value (for Grafana All). Repeated filter parameters combine by AND. Keys: cluster, namespace, workload, label[k]; other keys give 400. The cost_share is relative to the filtered pods. Example: filter=label[example.com/environment]:"prod"
//	@Security		BearerAuth
//	@Produce		json
//	@Param			from				query		string		true	"Start of the range: epoch milliseconds or RFC3339"
//	@Param			to					query		string		true	"End of the range (exclusive): epoch milliseconds or RFC3339"
//	@Param			cluster				query		[]string	false	"Only these clusters; repeat or use a comma list"	collectionFormat(multi)
//	@Param			namespace			query		[]string	false	"Only these namespaces; repeat or use a comma list"	collectionFormat(multi)
//	@Param			filter				query		string		false	"Filter clauses joined with +; keys: cluster, namespace, workload, label[key]; see the description for the syntax"
//	@Success		200					{object}	LabelKeysResponse
//	@Failure		400,401,403,500,503	{object}	ErrorResponse
//	@Router			/analytics/allocation/label-keys [get]
func (h costHandlers) labelKeys(w http.ResponseWriter, r *http.Request) {
	tenantIDs, ok := tenants(w, r)
	if !ok {
		return
	}
	if h.costs == nil {
		writeError(w, http.StatusServiceUnavailable, "storage not configured")
		return
	}
	q, err := parseLabelKeysParams(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	q.Tenants = tenantIDs
	keys, err := h.costs.LabelKeys(r.Context(), q)
	if err != nil {
		h.storeError(w, "label keys query failed", err)
		return
	}
	items := make([]LabelKeyItem, len(keys))
	for i, k := range keys {
		items[i] = LabelKeyItem{Key: k.Key, CostShare: k.CostShare}
	}
	writeJSON(w, LabelKeysResponse{Data: items})
}

// parseLabelKeysParams reads and checks the parameters of the label keys endpoint; the error text is the 400 message.
func parseLabelKeysParams(v url.Values) (costs.LabelKeysQuery, error) {
	if v.Has("tenant") {
		return costs.LabelKeysQuery{}, errTenantParam
	}
	from, to, err := parseRange(v)
	if err != nil {
		return costs.LabelKeysQuery{}, err
	}
	filter, err := parseFilter(filterParam(v))
	if err != nil {
		return costs.LabelKeysQuery{}, err
	}
	if err := checkFilterKeys(filter, podDataFilterKeys...); err != nil {
		return costs.LabelKeysQuery{}, err
	}
	return costs.LabelKeysQuery{From: from, To: to, Clusters: splitList(v["cluster"]), Namespaces: splitList(v["namespace"]), Filter: filter}, nil
}
