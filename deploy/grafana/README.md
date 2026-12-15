# Grafana dashboard: cost allocation

`cost-allocation.json` shows the cost of a cluster by namespace, workload and label.
It reads the analytics API of the cost-collector (`/api/v1/analytics/allocation`) with the Infinity data source.
The cost model is in the [README](../../README.md#how-it-works).

## Requirements

- Grafana 11 or 12.
- The plugin `yesoreyeram-infinity-datasource` (Infinity).
- A cost-collector with ClickHouse (`--clickhouse-url`), the analytics API (`--analytics-api-enabled`) and the node cost job. Grafana must reach its HTTP port.
- A token for the analytics API: role `cost-reader`, the tenants that you want to read.

## Set up the data source

1. Install the plugin: `grafana cli plugins install yesoreyeram-infinity-datasource`, or install it in the Grafana UI.
2. Add a data source of type Infinity.
3. Set **Base URL** to the HTTP address of the collector, for example `https://cost.example.com`. When Grafana runs in the same cluster, use the Service: `http://<release>-collector.<namespace>.svc.cluster.local:8080`. Then the collector needs no Ingress. The dashboard queries use paths that start with `/api/v1/analytics/`. Infinity adds the base URL. If the collector runs with another `collector.http.apiBasePath`, replace `/api/v1` in the queries of the dashboard JSON before you import it.
4. Under **Network**, set **Allowed hosts** to the same address. Infinity blocks all other hosts.
5. Under **Headers**, add a secure header with the name `Authorization` and the value `Bearer <token>`. Replace `<token>` with the token. Grafana stores the value encrypted.
6. Select **Save & test**.

Never put the token in the dashboard JSON or in a repository.

## Import the dashboard

1. In Grafana, select **Dashboards > New > Import**.
2. Upload `cost-allocation.json`.
3. Select your Infinity data source for the input `DS_INFINITY`.
4. Select **Import**.

## Variables

| Variable | Values | Meaning |
|---|---|---|
| `cluster` | From the collector (`field=cluster`). Multi-select, with All. All sends an empty list (`allValue` is `,`), which means no filter. | Clusters to show. |
| `namespace` | From the collector (`field=namespace`). Multi-select, with All. All sends an empty list (`allValue` is `,`), so the unallocated row stays in the answer. | Namespaces to show. |
| `exclude_daemonsets` | `all`, `none`, `kube-system` | The DaemonSet rule. |
| `step` | `15m`, `1h`, `6h`, `1d` | Bucket size of the time series. |

## Panels

| Panel | Query | Notes |
|---|---|---|
| Unallocated cost and gaps | long, total, `kind = unallocated`, and the `gaps` object | A value above 0 means a node with no counted pod, a node with no price, or a pod with no node row. A namespace filter is not used here. |
| Cluster cost per hour | wide, `aggregate=cluster` | The sum of the node costs. |
| Cost per hour by namespace | wide, `aggregate=namespace`, stacked | The series `__unallocated__` is the node cost that no pod pays. The series `__none__` is a group value that is `null`. |
| Top workloads | long, total, `aggregate=workload` | Sorted by cost. |
| Cost by app label | long, total, `aggregate=label:app`, horizontal bar chart | Change the key in the URL and in the column selector to use another pod label. Write the selector without quotes or backticks, for example `label:app`. The bar without a name is the cost of the pods without the label. |

Each query uses the JSON type, the backend parser, the root selector `data` and the time macros `${__from}` and `${__to}` (epoch milliseconds).
The wide panels let Grafana convert the `time` field.

## Check the numbers

- The cluster panel must equal the sum of the namespace panel plus `__unallocated__`.
- The total of the namespace panel does not change when you change `exclude_daemonsets`. Only the split between namespaces changes.
- The data of the last 15 to 30 minutes is not complete. The field `complete` is `false` for these buckets.

## Known limits

- The dashboard is tested on Grafana 12.4.5 with Infinity 4.1.8, against the test cluster data (3 days, 60 nodes).
- The panel queries need the API to answer for the time range. A range longer than 11,000 buckets at the selected `step` gives an error. Use a larger `step`.

# Provisioned dashboards (`dashboards/`)

`provision.sh` installs each dashboard of `dashboards/` into a Grafana. Run it again after each change to a JSON file: it replaces the dashboards.
`cost-allocation.json` is not in `dashboards/`, so the script does not change it.

```bash
mise run grafana:provision      # or: deploy/grafana/provision.sh
```

The script does these steps. Each step is safe to repeat.

1. It checks the login and the Infinity plugin. A wrong login gives HTTP 401, a missing plugin gives HTTP 404.
2. It creates or updates the Infinity data source `EKS Cost Collector` (uid `eks-cost-collector-infinity`) with the collector URL, the allowed host and the secure header `Authorization: Bearer <token>`.
3. It creates the folder `Cost Collector` (uid `cost-collector`) when it is missing.
4. It imports each `dashboards/*.json` into the folder with overwrite. It sets the input `DS_INFINITY` to the data source. The fixed `uid` of a dashboard makes the import replace the old version.

## Settings

The script reads these environment variables. When `GRAFANA_PASSWORD` is not set, it reads the `GRAFANA_*` variables of `.envrc` in the repository root.

| Variable | Meaning | Default |
|---|---|---|
| `GRAFANA_URL` | Grafana address (required) | `https://grafana.example.com` |
| `GRAFANA_USER` | Grafana admin user | `admin` |
| `GRAFANA_PASSWORD` | Grafana admin password | required |
| `GRAFANA_COLLECTOR_URL` | Collector HTTP address that Grafana can reach, for example `http://cost-collector-collector.cost-collector.svc.cluster.local:8080` | required |
| `GRAFANA_COLLECTOR_TOKEN` | Cost-reader token of the analytics API. Grafana stores it encrypted. | required |

## EKS Cost Collector v1 (`dashboards/eks-cost-collector-v1.json`)

Uid `eks-cost-collector-v1`. The dashboard is a first version; the panels change as we iterate.
Each panel has a description (the `i` icon next to the title).

| Variable | Values | Meaning |
|---|---|---|
| `cluster` | From the collector (`field=cluster`), multi-select with All | Clusters to show. The list shows the cluster name (`text`), and the query sends the cluster ID (`value`). |
| `interval` | `1m`, `15m`, `1h`, `1d` | Bucket size of the time series. The API raises it to the largest report window in the range, and today to a multiple of 15m. So `1m` gives 15m buckets until the API accepts 1m steps. |
| `namespace` | From the collector (`field=namespace`, for the selected clusters), multi-select with All | Namespaces of the application panel and of the `app_label` list. The node pool panel ignores it. |
| `app_label` | From the collector (`/allocation/label-keys`, for the selected clusters and namespaces), or a typed key | The pod label that names the application. The list is sorted by the share of the pod run time that has the key. |

| Panel | Query |
|---|---|
| Application cost per interval | wide, `metric=cost`, `aggregate=label:${app_label}`. `(no label)` is the cost of the pods without the label. `(unallocated)` is the node cost that no pod pays. The line `Total` is the sum of all series. With all namespaces, it is the same as the `Total` of the node pool panel. With a namespace filter, it is lower. |
| Node pool cost per interval | wide, `metric=cost`, `aggregate=cluster,node_pool`. The EC2 node cost (spot price for spot nodes, on-demand price for other nodes) per cluster and node pool. The pool is `karpenter.sh/nodepool`, else `eks.amazonaws.com/nodegroup`. `(no node pool)` is the nodes without these labels. The line `Total` is the sum of all pools. It ignores the namespace filter. |

The time series panels align the buckets to UTC multiples of the interval. The first bucket can start before the time range, so the legend Total can include a little time before the range.

## Filter variables

The API parameter `filter` takes the OpenCost filter syntax (see the Swagger UI at `/api/docs`). Use it to limit panels and the lists of other variables by a label.

Example: a variable `environment` (pod label `example.com/environment`) limits the panels and the `team` list.

| Setting | Value |
|---|---|
| `environment` query | `/api/v1/analytics/allocation/values?field=label:example.com/environment&from=${__from}&to=${__to}&cluster=${cluster:csv}` |
| `environment` options | Multi-select, Include All, custom all value `"*"` (with the quotes) |
| `team` query | `/api/v1/analytics/allocation/values?field=label:example.com/team&from=${__from}&to=${__to}&cluster=${cluster:csv}&filter=label[example.com/environment]:${environment:doublequote}` |
| Panel URL | `...&aggregate=label:example.com/team&filter=label[example.com/environment]:${environment:doublequote}` |

- `${environment:doublequote}` gives `"prod","staging"`.
- All sends the custom all value as it is, without the `doublequote` format (Grafana `template_srv.ts`). So All sends `"*"`, and the clause does nothing: the answer is the same as without the filter, with the `unallocated` row.
- Join two clauses with `%2B`, not `+`. In a URL, `+` is a space. Example: `&filter=label[example.com/environment]:${environment:doublequote}%2Bcapacity_type:"spot"`.
- Repeated `filter` parameters also combine by AND: `&filter=...&filter=...`.
- `/values` and `/allocation/label-keys` accept only the keys `cluster`, `namespace`, `workload` and `label[<k>]`.

## Cluster names

The agent flag `--cluster-name` sets the name (chart value `agent.clusterName`). The collector stores it in `report_log.cluster_name`.
The API takes the newest name of each cluster ID. It puts the name in the `text` of `/allocation/values?field=cluster` and in the wide series names.
When two clusters have the same name, the series name gets the first 8 characters of the ID. A cluster without a name shows its ID.

Planned next: real 1m steps. They need an API change.
