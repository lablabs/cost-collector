# HTTP APIs: analytics and data

Status: base implemented, 2026-12-04. Split into two APIs, 2026-12-07.

`cost-collector` serves two HTTP APIs on the `--listen-address` port.
The **analytics** API is shaped for charts: rows over time, grouped. The **data** API is shaped for applications: resources, pagination and, later, realtime.
The third collector API is **ingest**: the agents send their reports over gRPC or NATS (see [grpc.md](grpc.md) and [nats.md](nats.md)).

| API | Path | Callers | Enable flag | Auth flags | Chart values | Default role |
|---|---|---|---|---|---|---|
| Analytics API | `/api/v1/analytics/` | Grafana, scripts, services | `--analytics-api-enabled` | `--auth-analytics-api-*` | `collector.analyticsApi.*` | `cost-reader` |
| Data API | `/api/v1/data/` | the platform UI, browsers | `--data-api-enabled` | `--auth-data-api-*` | `collector.dataApi.*` | `cost-user` |

The base has authentication, tenant checks, the error format and a Swagger UI.
The endpoints are `GET /api/v1/analytics/whoami`, `GET /api/v1/data/whoami` and the two [cost endpoints](#cost-endpoints) of the analytics API.
The designs are in [the data API design](../superpowers/specs/2026-12-04-public-api-design.md) and [the token design](../superpowers/specs/2026-12-07-token-types-design.md).

Both APIs are off by default. Each API always checks the token of each request. It has no mode without auth.
The collector does not issue tokens, rotate keys or revoke tokens. It loads the public JWK sets and verifies the tokens.

## Flags

Each flag has an env variable `COST_COLLECTOR_<FLAG>`, for example `COST_COLLECTOR_AUTH_ANALYTICS_API_JWKS_URL`.
See the rows in the [README](../../README.md#cost-collector). For the chart values, see the [README](../../README.md#helm-values).

The `--auth-analytics-api-*` and `--auth-data-api-*` flags work like the `--auth-ingest-*` flags of the agents in [auth.md](auth.md).

Each API has a mode flag: `--auth-analytics-api-mode` and `--auth-data-api-mode`. The values are `jwt` (default) and `custom`.
In mode `jwt`, the API checks the JWT against its JWK set (the rules below).
In mode `custom`, the API asks the external authorizer with `api` = `API_ANALYTICS` or `API_DATA` and `transport` = `TRANSPORT_HTTP`. The `--authorizer-*` flags set the client. See [auth.md](auth.md#modes) and [authorizer.md](authorizer.md).
In mode `custom`, an authorizer outage gives 503 `{"error":"auth service unavailable"}`. A deny gives 401.
The collector always checks the mode value, also for a disabled API. The mode takes effect only when the API is enabled.

Each API has its own JWK set source, refresh period and claim rules, and its own verifier.
The three verifiers do not change each other. They can load the same JWK set URL.

## Token rules

Each API checks the same things as the agent verifier: signature, `alg`, `kid`, `exp`, `nbf`, `iat`, `iss` and `aud`. See [auth.md](auth.md#token-format).
Two rules differ:

| Claim | Rule |
|---|---|
| role claim | Name from `--auth-<api>-role-claim` (default `role`). It must contain the value of `--auth-<api>-required-role`. |
| tenant claim | Name from `--auth-<api>-tenant-claim` (default `tenant_id`). A string or an array of strings. Each value is a tenant that the token may read. |

An API token has more than one tenant when the claim is an array.
The `--auth-ingest-*` verifier of the agents stays single-tenant. Its tenant claim must be a string.

## Token separation

A token must pass only one verifier: the agent verifier, the analytics API verifier or the data API verifier.
At start, the collector compares each pair of enabled verifiers in mode `jwt`. A verifier in mode `custom` is not compared: the `api` field of the request keeps it apart, and the authorizer is responsible. Start fails when both verifiers of a pair have all of these:

- the same JWK set source (the same file or the same URL),
- the same issuer, or both empty,
- the same audience, or both empty,
- the same required role.

One difference is enough. The default roles (`cost-agent`, `cost-reader`, `cost-user`) are different, so one shared JWK set works with the defaults.
The agent verifier counts only when it is in use: with `--ingest-nats-enabled` or a gRPC listener with `auth=token`.
The chart runs the same check at render time.

## Tenant path rule

An endpoint with one tenant uses the path `/api/v1/analytics/tenants/{tenant}/...` or `/api/v1/data/tenants/{tenant}/...`.
The `RequireTenant` middleware compares `{tenant}` with the tenants of the token.
If `{tenant}` is not in the token, the API answers `403` with `tenant not allowed`.
The handler never reads a tenant from the query string or the body.
The cost endpoints work over all tenants of the token and have no `{tenant}` (see [Cost endpoints](#tenant-rule-of-the-cost-endpoints)).

## Token places

| Place | Rule |
|---|---|
| `Authorization: Bearer <jwt>` | Always allowed. The scheme is not case-sensitive. |
| `Sec-WebSocket-Protocol: bearer.<jwt>` | Allowed only on a WebSocket upgrade request. Browsers cannot set an `Authorization` header on a WebSocket. |
| Query parameter | Never. A URL appears in logs and proxies. |

The `Authorization` header has priority.

## WebSocket rules

No WebSocket endpoint exists yet. A future endpoint must follow these rules:

- Echo only a subprotocol that is not a token (for example `cost.v1`). Never echo the `bearer.` value.
- Close the connection at `Principal.ExpiresAt`. A socket must not live longer than its token.
- Use `PrincipalFrom` and `RequireTenant` as for any other endpoint.

## Errors

Each error answer has the content type `application/json` and this body:

```json
{"error":"invalid token"}
```

| Status | `error` | Cause |
|---|---|---|
| `401` | `missing bearer token` | The request has no token. The answer has `WWW-Authenticate: Bearer`. |
| `401` | `invalid token` | The verifier rejected the token. The API gives no reason. The collector logs the reason. |
| `403` | `tenant not allowed` | `{tenant}` is not in the token. |
| `404` | `not found` | The path is not an API route, or its API is off. |
| `503` | `auth keys not loaded` | The verifier of the API has no JWK set yet. |
| `503` | `auth service unavailable` | The verifier could not decide, for example when the external authorizer does not answer. The answer has no `WWW-Authenticate` header. |

A request without a token gets `401`, also when no keys are loaded. The `503` check runs after the check for a token.
The answer for `invalid token` also has the header `WWW-Authenticate: Bearer error="invalid_token"`.

A URL source (`--auth-<api>-jwks-url`) can fail at start. The collector then still starts.
The API answers `503` until the first load works.
The collector logs `first load of the JWK set failed; the API answers 503 until a load works`.
A later failed reload logs `JWK set load failed, the last good set stays in use`. The API keeps the last good set.
A file source (`--auth-<api>-jwks-file`) must load at start. If the first read fails, the collector does not start.
A key source failure does not change `/readyz`. The same pod serves the ingest API, so the pod must stay in the gRPC and NATS Services.

## Swagger UI

The collector serves the API reference without a token:

- `/api/docs/` is the Swagger UI.
- `/api/docs/swagger.json` is the OpenAPI document.

The Swagger UI sends the token in the `Authorization` header. Use the Authorize button and enter `Bearer <jwt>`.

## Cost endpoints

The analytics API serves the cost allocation of [the cost model](cost-model.md). The role is `cost-reader`.
The routes are in `analyticsRoutes`. They need the analytics API (`--analytics-api-enabled`) and ClickHouse (`--clickhouse-url`).
Without ClickHouse, all cost endpoints answer `503` with `storage not configured`.

### Tenant rule of the cost endpoints

The cost paths have no `{tenant}`. The endpoints work over many tenants.
The tenants come only from the token. The claim can be a string or an array. The endpoint uses all tenants of the token.
No parameter selects a tenant. A request with the parameter `tenant` gets `400`.
A token without tenants gets `403` with `no tenant in token`.
Each row has the field `tenant`.

### `GET /api/v1/analytics/allocation`

| Parameter | Values | Default |
|---|---|---|
| `from`, `to` | Epoch milliseconds (Grafana `${__from}`, `${__to}`) or RFC3339. `from` must be before `to`. | required |
| `step` | Go duration or Grafana interval (`15m`, `1h`, `1d`, `1w`). The API rounds it up to a multiple of 15m, and to at least the largest report window of the range. The largest step is 366d. | none: one total for each group |
| `aggregate` | Comma list of keys. Pod keys: `cluster`, `namespace`, `workload`, `label:<key>`, `namespace_label:<key>`. Node keys: `node_pool`, `node_label:<key>`, `instance_type`, `capacity_type`, `price_source`, `node`. A key must not repeat. See [Node keys](#node-keys). | `cluster` |
| `cluster`, `namespace` | Filters. Repeat the parameter or use a comma list. | all |
| `filter` | Filter clauses. All keys. See [Filter syntax](#filter-syntax). | none |
| `exclude_daemonsets` | `all`, `none` or a comma list of namespaces | `all` |
| `format` | `long` or `wide`. `wide` needs `step`. | `long` |
| `metric` | `cost_per_hour` or `cost`. Used by `wide` only. | `cost_per_hour` |

Rules:

- Buckets start at UTC multiples of `step`. The API rounds `from` down and `to` up to the bucket edge.
- Each group has a value in each bucket. An empty bucket is `0`.
- `cost` is the cost in USD in the bucket. `cost_per_hour` is `cost` divided by the hours of the step. For totals it is `cost` divided by the hours of the range.
- `complete` is set for each row. It is `false` when the bucket ends after the last window that has `node_cost` rows for the cluster of that row.
- `data_until` is the latest such window end over the clusters in the answer, in epoch milliseconds. It is `null` when there is no data. Use it for display.
- `gaps.unpriced_nodes` counts the nodes with no price. `gaps.pods_without_node` counts the pods that no `node_cost` row can charge.

Long format:

```json
{
  "model": {"version": "v1", "basis": "pod_run_time", "exclude_daemonsets": "all", "idle": "not_provided", "currency": "USD"},
  "data_until": 1733569200000,
  "gaps": {"unpriced_nodes": 0, "pods_without_node": 0},
  "data": [
    {"time": 1733565600000, "step": "1h", "kind": "allocation", "tenant": "t1", "cluster": "c1",
     "namespace": "payments", "cost": 0.70, "cost_per_hour": 0.70, "pod_hours": 2.0, "complete": true,
     "cpu_cost": null, "ram_cost": null, "idle_cost": null, "efficiency": null}
  ]
}
```

- A group field has the name of its aggregate key: `namespace`, `workload`, `label:app`, `namespace_label:team`, `node_pool`. The `cluster` field is always present.
- `cluster_name` is the newest cluster name that the agent sent (`--cluster-name`). Without a name, it is the cluster ID.
- `kind` is `allocation`, `unallocated` or `node`. An `unallocated` row has no pod. Its pod group fields are `null`; its node group fields have the values of its node.
- A `node` row is the node cost of a group (see [Node keys](#node-keys)). It has `node_hours` instead of `pod_hours`, and no `cpu_cost`, `ram_cost`, `idle_cost` or `efficiency`.
- A total (no `step`) has no `time` and no `step`. It has `start` and `end`.
- `exclude_daemonsets` in `model` is `"all"`, `"none"` or the list of namespaces.
- `cpu_cost`, `ram_cost`, `idle_cost` and `efficiency` are `null` in v1.

Wide format (`format=wide`): `data` has one object for each bucket.
The object has `time` (epoch milliseconds) and one field for each series. The value is the `metric`.

```json
{"data": [{"time": 1733565600000, "payments": 0.70, "web": 0.70, "__unallocated__": 0}]}
```

- The series name is the group value. With more than one aggregate key, the name joins the values with `/`.
- A `cluster` group value is the cluster name. When two clusters in the answer have the same name, the name gets the first 8 characters of the cluster ID: `prod (3f2a9c1e)`. A cluster without a name keeps its ID.
- Series with the same name add up (for example one namespace in two clusters).
- A group value that is `null` has the name `__none__`. The unallocated cost has the name `__unallocated__`. A group value `time` has the name `__time__`, because `time` is the time field.
- With more than one tenant in the answer, each name starts with `<tenant>/`.
- Each object has all series. A missing value is `0`.

### `GET /api/v1/analytics/allocation/values`

This endpoint gives the values of a group field, for Grafana variables.

| Parameter | Values |
|---|---|
| `field` | Required. `cluster`, `namespace`, `workload`, `label:<key>` or `namespace_label:<key>`. `label` or `namespace_label` without a key lists the label keys. A node key gets `400`. |
| `from`, `to` | Required. Same format as above. |
| `cluster` | Optional filter. Repeat the parameter or use a comma list. |
| `filter` | Optional. Keys `cluster`, `namespace`, `workload`, `label[<k>]`. For a `namespace_label` field only `cluster` and `namespace`. Other keys get `400`. See [Filter syntax](#filter-syntax). |

The answer is `{"data": [{"value": "..."}]}`, sorted. For `field=cluster`, each item also has `text`: the cluster name, or the ID without a name. A Grafana variable shows `text` and sends `value`.

### `GET /api/v1/analytics/allocation/label-keys`

This endpoint lists the pod label keys, for the Grafana variable of the group label.

| Parameter | Values |
|---|---|
| `from`, `to` | Required. Same format as above. |
| `cluster` | Optional filter. Repeat the parameter or use a comma list. |
| `namespace` | Optional filter. Repeat the parameter or use a comma list. An empty list (`namespace=,`) means all namespaces. |
| `filter` | Optional. Keys `cluster`, `namespace`, `workload`, `label[<k>]`. Other keys get `400`. See [Filter syntax](#filter-syntax). |

The answer is `{"data": [{"key": "app.kubernetes.io/name", "cost_share": 0.62}]}`.
`cost_share` is the pod run time of the pods with the key, divided by the pod run time of all pods in the filter. It uses run time, not cost, so it does not need the node prices.
The list is sorted by `cost_share` (highest first), then by key.
The list leaves out a key with a value on almost every pod: more than 10 pods, more distinct values than 90% of these pods, and more distinct values than workloads. Such a key cannot group cost. The workload rule keeps a key like `app.kubernetes.io/name` when each workload has one pod.
The agent leaves out the noise keys before it sends them (`--pod-label-exclude`, see `README.md`).

### Filter syntax

The `filter` parameter uses a subset of the OpenCost filter v2 syntax.

```
filter  = clause { "+" clause }        "+" is AND
clause  = key op value { "," value }   "," between values is OR
op      = ":"  (equals one of)  |  "!:"  (equals none of)
value   = '"' text '"'                 \" and \\ are the escapes in the quotes
```

| Key | Kind |
|---|---|
| `namespace`, `workload`, `label[<k>]`, `namespace_label[<k>]` | pod key |
| `cluster`, `node_pool`, `node_label[<k>]`, `instance_type`, `capacity_type`, `price_source`, `node` | node key |

- `<k>` is the Kubernetes key as it is, for example `label[app.kubernetes.io/name]`.
- `""` matches a missing or empty value.
- `"*"` matches every value, also a missing one. This is not OpenCost syntax; it is for the Grafana All value. A clause with `:` and `"*"` counts as no clause: the answer is the same as without it, with the `unallocated` row. `!:"*"` gets `400`.
- Spaces around `+`, `,` and the operator are allowed. URL-encode the parameter (`+` is `%2B`, `"` is `%22`).
- A repeated `filter` parameter combines by AND. `cluster` and `namespace` combine with `filter` by AND.
- The limits are 20 clauses and 100 values.
- Not supported (`400`): the operators `~:`, `<~:`, `~>:` and their `!` forms, `|` and parentheses.

On `/allocation`:

- **Pod clauses** filter **after** the split, like `namespace`. Each pod keeps its share of the node cost. The answer has no `unallocated` row, because that cost belongs to no selected pod.
- **Node clauses** select the nodes **before** the split. The pod shares do not change. The answer keeps the `unallocated` row of the selected nodes, so `sum(allocation) + sum(unallocated)` is the cost of the selected nodes.
- With only node keys in `aggregate` and only node clauses, the answer is the node cost of the selected nodes. A pod clause makes it a pod split (`kind` `allocation`).
- `gaps.pods_without_node` does not count the pods of nodes that a node clause removes.

Examples (URL encoding left out):

| Need | Parameters |
|---|---|
| Production only, by team | `aggregate=label:example.com/team&filter=label[example.com/environment]:"prod"` |
| Node pools without the nodes that have no pool | `aggregate=cluster,node_pool&filter=node_pool!:""` |
| Pods without a team label | `aggregate=namespace,workload&filter=label[example.com/team]:""` |
| Production on spot nodes | `filter=label[example.com/environment]:"prod"+capacity_type:"spot"` |
| Teams that run production pods (Grafana variable) | `/allocation/values?field=label:example.com/team&filter=label[example.com/environment]:"prod"` |

### Node keys

The node keys group by the node of the cost:

| Key | Value |
|---|---|
| `node_pool` | The node label `karpenter.sh/nodepool`, else `eks.amazonaws.com/nodegroup`, else `karpenter.sh/provisioner-name`. `null` without these labels. |
| `node_label:<key>` | Any node label. |
| `instance_type`, `capacity_type`, `price_source`, `node` | Columns of `node_cost`: the EC2 instance type, `spot` or `on-demand`, the price source, the node name. |

- **Only node keys** (with or without `cluster`) and no `namespace` filter: the API reads `node_cost` without the pod split. The rows have `kind` `node`, and `model.basis` is `node_run_time`. The cost of a group is the full node cost (EC2 cost) of its nodes. Example: `aggregate=cluster,node_pool`.
- **Node keys and pod keys together**: the API splits the node cost to the pods. A pod row gets the node keys of its node. An `unallocated` row gets the node keys of its node. So `sum(allocation) + sum(unallocated)` of a node pool is the cost of the pool. Example: `aggregate=node_pool,label:app` gives the cost of each application in each node pool.

### Errors of the cost endpoints

All errors use the format `{"error":"..."}`.

| Status | Cause |
|---|---|
| `400` | A parameter is wrong. The message names it. Examples: `from must be before to`, `format=wide needs step`, `tenant is not a parameter; the token selects the tenants`, `unknown key "x"; use cluster, namespace, workload, label:<key> or namespace_label:<key>`, `step 15m gives 12000 buckets per group; the limit is 11000; use a step of at least 20m`, `filter: expected a quoted value at position 10`, `filter key "node_pool" is not supported on this endpoint yet`. |
| `401` | No token or an invalid token. |
| `403` | `no tenant in token`. |
| `500` | `internal error`. The collector logs the cause. |
| `503` | `storage not configured`, `auth keys not loaded` or `auth service unavailable`. |

### Grafana

The dashboard and the Infinity data source setup are in [deploy/grafana](../../deploy/grafana/README.md).

## Add an endpoint

1. Write a failing test in `internal/collector/api`.
2. Write the handler. Register it in `analyticsRoutes`, `dataRoutes` or both (`router.go`). Each function adds the base path and the `Authenticate` middleware of its API. Add `RequireTenant` for a path with `{tenant}`.
3. Add swag annotations on the handler: `@Summary`, `@Security BearerAuth`, `@Produce`, `@Success`, `@Failure` and `@Router`. The base path is `/api/v1`, so write `@Router /analytics/whoami [get]`. Add one `@Router` line for each API that serves the handler.
4. Use `ErrorResponse` for each error answer.
5. Run `mise run generate`. It runs `swag fmt` and `swag init`, and writes `internal/collector/api/docs`.
6. Commit the generated files with the code. Do not edit them by hand. `mise run generate:check` fails in CI when they differ.

## Development example

Make a key pair and a token with two tenants. Then start the collector and call the API:

```bash
# 1. Make a key pair.
cost-collector jwks generate --alg ES256 --kid dev-1 \
  --private-out private.jwks.json --public-out public.jwks.json

# 2. Sign an API token for the tenants "a" and "b".
cost-collector token sign --jwks private.jwks.json \
  --tenant-id a --tenant-id b --role cost-reader > api-token

# 3. Run the collector with the analytics API.
cost-collector serve \
  --analytics-api-enabled \
  --auth-analytics-api-jwks-file public.jwks.json

# 4. Call the analytics API.
curl -H "Authorization: Bearer $(cat api-token)" \
  http://127.0.0.1:8080/api/v1/analytics/whoami
```

The answer has this shape:

```json
{"subject":"...","tenants":["a","b"],"expires_at":"2026-12-04T12:00:00Z"}
```

`subject` is the `sub` claim, `tenants` has the tenants of the token and `expires_at` is the `exp` time.
The default `--listen-address` port is the one in the [README](../../README.md#cost-collector). Change the URL when you use another port.

## Testing in a cluster

The Kubernetes API server service proxy removes the `Authorization` header.
So the e2e tests check token routes with a short-lived `curl` pod in the cluster (`curlInCluster` in `test/e2e/helpers_test.go`).
Open routes, such as `/api/docs/`, still use the service proxy.
