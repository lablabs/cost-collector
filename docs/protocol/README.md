# Protocol between cost-agent and cost-collector

Status: draft, 2026-12-01.

This folder defines what `cost-agent` sends to `cost-collector`, and how it sends it.

## Documents

| Document | Content | Status |
|---|---|---|
| [cost-agent-data.md](cost-agent-data.md) | The data model v1: which kinds and which fields the agent sends, and why. Each step is explained. | Draft, decided |
| Protocol v1 (not written yet) | The transport, the message format and the sync rules | Open |

Background research: [agent-collector-transport.md](../research/agent-collector-transport.md).

## Decisions

| # | Decision | Reason |
|---|---|---|
| 1 | v1 sends only Pod and Node. | Pod and Node tell what runs where, and when. |
| 2 | v1 sends no requests, limits or usage. | v1 does not measure resource use yet. |
| 3 | Pod record: `uid`, `namespace`, `name`, `labels`, `node_name`, `phase`, `created_at`, `started_at`, `deleted_at`. | The minimum to know what runs where, and when |
| 4 | Node record: `uid`, `name`, `labels`, `provider_id`, `created_at`, `deleted_at`. | Labels and `providerID` contain the instance type, region, zone, spot flag, node pool and instance ID. |
| 5 | Pod labels: all, except a drop list of controller hashes and IDs. | The drop list has no allocation value. |
| 6 | Node labels: all. | The collector reads the price keys from them. |
| 7 | No annotations on Pod or Node. | Size, frequent changes, sensitive data and low value. An allow-list can come later. |
| 8 | The agent sends a record only when the record changes (hash per `uid`). | Node heartbeats and Pod status noise cause no send. |
| 9 | Time fields come from the Kubernetes object. | A late record must not change the time range. |

[cost-agent-data.md](cost-agent-data.md) explains each decision.

## Open decisions

### Transport and sync

| Option | How it works | Benefit | Cost |
|---|---|---|---|
| **A. Snapshot + changes over ConnectRPC (unary push)** | The agent collects changed records. It sends them in one HTTPS POST every 30 s. It also sends a full snapshot at start and every 6 hours. `session_id` and `seq` let the collector find lost data. | Port 443, works through proxies, no broker, tests run on `httptest`. Uses the same protobuf schema as gRPC. | Medium complexity |
| B. Snapshot + changes over a gRPC stream | The same records on one long-lived gRPC stream. The collector acknowledges each batch. | Low overhead per batch | Needs HTTP/2 end to end and a gRPC-capable load balancer |
| C. NATS JetStream | The agent publishes batches to a subject per cluster. A NATS cluster stores them. | The broker buffers when the collector is down. | A NATS cluster to run (3+ nodes), a second auth system |
| D. Full snapshot only, every N minutes | The agent sends all records every N minutes. There is no change tracking. | Simplest. No lost-data logic. | More traffic. The change time is known only within N minutes. |

Recommendation: **A**. The research found that comparable agents (Datadog, CAST AI, OpenCost) do not put a broker between the customer cluster and the central backend.

### Other open points

| Point | Question |
|---|---|
| Common record fields | Which fields does each message carry (for example `cluster_id`, `operation`, `observed_at`, `resource_version`)? |
| Encoding | Protobuf + zstd (recommended), or JSON + zstd? The size after compression is almost the same. Protobuf gives a typed contract. |
| Authentication | One bearer token per cluster, or mTLS? |
| Flush interval | How fresh must the data in the platform be? |
