# Grafana dashboard: cost allocation

`cost-allocation.json` shows the cost of a cluster by namespace, workload and label.
It reads the external API of the cost-collector ([cost endpoints](../../docs/protocol/public-api.md#cost-endpoints)) with the Infinity data source.
The model is in [cost-model.md](../../docs/protocol/cost-model.md).

## Requirements

- Grafana 11 or 12.
- The plugin `yesoreyeram-infinity-datasource` (Infinity).
- A cost-collector with ClickHouse (`--clickhouse-url`), the external API (`--external-api-enabled`) and the node cost job. Grafana must reach its HTTP port.
- A token for the external API: role `cost-reader`, the tenants that you want to read.

## Set up the data source

1. Install the plugin: `grafana cli plugins install yesoreyeram-infinity-datasource`, or install it in the Grafana UI.
2. Add a data source of type Infinity.
3. Set **Base URL** to the HTTP address of the collector, for example `https://cost.example.com`. When Grafana runs in the same cluster, use the Service: `http://<release>-collector.<namespace>.svc.cluster.local:8080`. Then the collector needs no Ingress. The dashboard queries use paths that start with `/api/v1/external/`. Infinity adds the base URL.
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
| `exclude_daemonsets` | `all`, `none`, `kube-system` | The DaemonSet rule. See [cost-model.md](../../docs/protocol/cost-model.md#daemonset-setting). |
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
