# Cost model v1

Status: implemented, 2026-12-07. The design is in [the cost allocation design](../superpowers/specs/2026-12-07-cost-allocation-v1-design.md).

The cost model gives the cost of each Kubernetes node and the share of each pod.
The model follows OpenCost. Version 1 uses only the data that the agent sends today.

**Version 1 has no usage data and does not use requests.** The collector splits each node price between the pods of that node by pod run time.

The model values in each API answer are: `version = v1`, `basis = pod_run_time`, `idle = not_provided`, `currency = USD`.

## Step 1: Node price per window

The node cost job writes one row of `node_cost` for each node and report window.
The job reads the rows of `node_usage` and looks up the price at `window_start`.

| Node | Price table | Lookup |
|---|---|---|
| Spot (`capacity_type = spot`) | `ec2_spot_prices` | `region`, AZ ID, `instance_type`, `Linux/UNIX`. The last price at or before `window_start`. |
| On-demand, or no capacity type | `ec2_ondemand_prices` | `region`, `instance_type`, `Linux`, `Shared`. The last price at or before `window_start`. |
| Spot, but no spot price | `ec2_ondemand_prices` | As on-demand. `price_source = ondemand_fallback`. |
| No price found | none | `price_source = unpriced`, `price_per_hour = 0`. |

- The AZ ID comes from the node label `topology.k8s.aws/zone-id`. A zone name means a different zone in each AWS account. The AZ ID is the same in all accounts. A spot node without this label gets `ondemand_fallback`.
- AWS publishes a spot price only when it changes. The last row can be days old. This is correct.
- An on-demand window before the first stored publication uses the earliest stored publication of that key. List prices change rarely, so the error is small. The job can price the full history.
- `price_source` has one of these values: `spot`, `ondemand`, `ondemand_fallback`, `unpriced`.

`node_cost = price_per_hour x run_seconds / 3600`

## Step 2: Split by pod run time

For each node and window, the counted pods are the pods on that node, minus the DaemonSet pods that `exclude_daemonsets` removes.

```
pod_cost = node_cost x pod.run_seconds / sum(run_seconds of the counted pods on the node)
```

- A pod that is not counted pays 0.
- A node with no counted pod pays nothing to the pods. The node cost goes to the row `kind = unallocated`.
- A pod whose node has no `node_cost` row in that window pays nothing. The count is `gaps.pods_without_node`. It counts the excluded DaemonSet pods too.
- A node with `price_source = unpriced` costs 0. The count is `gaps.unpriced_nodes`.

### DaemonSet setting

A DaemonSet pod runs on every node. With a split by run time, such pods take a large share of each node.
In the test cluster, DaemonSet pods are 65% of the pods.
Most users want the application view, so the default hides them. The request parameter `exclude_daemonsets` sets the rule:

| Value | Meaning |
|---|---|
| `all` (default) | No DaemonSet pod pays. |
| `none` | DaemonSet pods share the node cost like all other pods. |
| `ns1,ns2` | Only DaemonSet pods in these namespaces pay nothing. |

A pod is a DaemonSet pod when `workload_kind = DaemonSet`.
The setting is a request parameter, so no stored copy exists for each rule.

## Step 3: Group and sum

The groups are `cluster`, `namespace`, `workload` (`<kind>/<name>`), `label:<key>` (pod label) and `namespace_label:<key>`.
A pod without the label is in the group with the value `null`.
The node keys (`node_pool`, `node_label:<key>`, `instance_type`, `capacity_type`, `price_source`, `node`) group by the node of the pod. An unallocated row has the node keys of its node. With only node keys, the answer is the node cost without the split (see [public-api.md](public-api.md#node-keys)).

**Invariant:** for the same cluster filter, `sum(allocation) + sum(unallocated) = sum(node_cost)`. This holds for every grouping and every DaemonSet setting.

The `namespace` filter removes pods after the split. It does not change the split. So a namespace has the same cost in every panel.
A response with a namespace filter has no `unallocated` row.
The pod clauses of the `filter` parameter work the same way. The node clauses select the nodes before the split: the invariant then holds for the selected nodes (see `public-api.md`, "Filter syntax").

### Worked example

Node X is on-demand at 1.00 USD/h. Node Y is spot at 0.40 USD/h. The window is 1 hour.
App A has one pod on X and one on Y. App B has one pod on X and one on Y. Each node has one DaemonSet pod. All pods run the full hour.

| `exclude_daemonsets` | App A | App B | DaemonSet | Unallocated | Total |
|---|---|---|---|---|---|
| `all` | 0.70 | 0.70 | 0 | 0 | 1.40 |
| `none` | 0.4667 | 0.4667 | 0.4667 | 0 | 1.40 |

## Node cost job

- The job runs in the collector with the job runner (`internal/collector/jobs`). One run happens for each trigger in the cluster.
- Flag `--cost-schedule` (default `0 5,20,35,50 * * * *`, every 15 minutes). Chart value `collector.cost.schedule`.
- Flag `--cost-recompute-period` (default `2h`, minimum `15m`). Each run recomputes the windows of this period, so late prices count. Chart value `collector.cost.recomputePeriod`.
- Each run also computes the windows of reports that arrived after the previous run, at any age. This covers the agent queue and collector outages.
- On the first run, or when `node_cost` is empty, the job fills the full history of `node_usage` in steps of one day.
- The job needs ClickHouse. Without `--clickhouse-url` it does not run.
- The job uses `--pricing-job-timeout` (default `30m`) as its run time limit. The price jobs use the same flag.
- A job error does not stop the collector.
- The table `node_cost` uses ReplacingMergeTree. A rerun is safe: the newest row wins. The serve user needs `INSERT` on `node_cost`.

The agent report window can be any value that divides one hour. The API does not assume 15 minutes.
It puts each `node_cost` row in the bucket of its `window_start`.

## Limits

- No usage data. No split by requests. No idle cost.
- No bill data: no savings plans, reserved instances or discounts. The price is the AWS list price.
- No EBS, load balancer, network, GPU or EKS control plane cost.
- Linux and shared tenancy only.
- A gap is visible in `gaps` and in the row field `complete`. It does not become a silent 0.
- At most 11,000 buckets for each group in one answer.

## Path to version 2 and 3

The response already has the fields for later versions. A later version fills them. No field changes its meaning.

| Version | Change |
|---|---|
| v2 (requests) | The node price becomes a vCPU price and a GiB price (OpenCost ratio CPU 0.031611 : RAM 0.004237). Pods pay their requests. The rest is `kind = idle`. The fields `cpu_cost`, `ram_cost` and `idle_cost` get values. `model.idle` changes. The agent already sends requests and capacity. Check that the request includes init containers and pod overhead. |
| v3 (usage) | The agent reads CPU and memory usage. Pods pay the larger of request and usage. `efficiency` gets a value. Then EBS, load balancers, GPU and the EKS fee. |
