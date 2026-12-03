# Protocol v1: windowed report

Status: **implemented.** The implementation plan is `docs/superpowers/plans/2026-12-03-windowed-report.md`.

This document replaces the earlier event model (Hello, RecordBatch, SnapshotBegin/End, UPSERT/DELETE records). That model is rejected. The reasons are in [Rejected: the event model](#rejected-the-event-model).

## Where the code lives

| Part | Location |
|---|---|
| Proto | `proto/cost/v1/ingest.proto` (`IngestService.Report`, `ReportRequest`) |
| Report ID, validation, log fields | `internal/report` |
| Ledger and window build | `internal/agent/ledger` |
| Reconcilers that fill the ledger | `internal/agent/controller` (Pod, Node, Namespace) |
| Reporter, gRPC sender, NATS sender | `internal/agent/sender` |
| Collector gRPC | `internal/collector/ingest/server.go` |
| Collector NATS | `internal/collector/natsserver/consumer.go` |

## Model

1. The agent watches Pods, Nodes and Namespaces all the time. It keeps one **ledger** entry for each object.
2. Time is cut into **windows**. A window has a fixed length (default 15 min). Windows are aligned to UTC: a window starts at a multiple of the window length since the Unix epoch.
3. At the end of each window, the agent computes the **run time** of each Pod and Node in the window. It sends one **report**.
4. The collector stores the report rows as they come. The key of a Pod row is `(tenant, cluster, window_start, pod_uid)`. The row with the latest `computed_at` wins.

The agent sends nothing between window ends. A change in the cluster does not cause a send.

## Time rules

| Field | Source | Use |
|---|---|---|
| Pod `scheduled_at` | `status.conditions[type=PodScheduled, status=True].lastTransitionTime` | Start of the Pod run time |
| Pod `ended_at` | Phase `Succeeded` or `Failed`: see [End of a terminal Pod](#end-of-a-terminal-pod). Object deleted while running: the time when the agent sees the delete | End of the Pod run time. Empty while the Pod runs |
| Node `created_at` | `metadata.creationTimestamp` | Start of the Node run time |
| Node `ended_at` | The time when the agent sees the delete | End of the Node run time |
| `deletionTimestamp` | `metadata.deletionTimestamp` | Not used for time. It is a deadline, not an event |

An earlier end time always wins. A Pod that ended with phase `Succeeded` keeps that end time when it is deleted later.

### End of a terminal Pod

For phase `Succeeded` or `Failed`, the agent uses the first of these values that is set:

1. The latest `finishedAt` of the container statuses.
2. The latest `finishedAt` of the init container statuses.
3. `lastTransitionTime` of the `Ready` condition.
4. `scheduled_at`. The Pod then has a run time of 0 and is not in the report.

The agent never uses its own clock for the end of a terminal Pod. So a Pod that the agent sees late (for example at start) does not get run time up to that moment.

**Run time in a window** `[window_start, window_end)`:

```text
start = max(object start, window_start)
end   = min(object end, observed_to)      // object end is +inf while the object runs
run_seconds = floor(end - start) in seconds, when end > start
```

An object with `end <= start` is not in the report. An object with a run time below 1 s is in the report with `run_seconds = 0`. A Pod without `scheduled_at` (not scheduled) is not in the report.

The agent counts run time also before `observed_from`, for objects that it sees live. It knows their start time.

## Messages

The tenant comes from the token. The cluster ID and the cluster name come from the transport (gRPC metadata `cost-cluster-id`, `cost-cluster-name`; NATS subject and header `Cost-Cluster-Name`), as now. They are not in the message.

```proto
service IngestService {
  // Report sends one chunk of the report of one window. The response is the ack.
  rpc Report(ReportRequest) returns (ReportResponse);
}

message ReportRequest {
  google.protobuf.Timestamp window_start  = 1;
  google.protobuf.Timestamp window_end    = 2;
  google.protobuf.Timestamp observed_from = 3;  // agent start, when later than window_start
  google.protobuf.Timestamp observed_to   = 4;  // window_end, or the shutdown time
  google.protobuf.Timestamp computed_at   = 5;  // row version: the latest wins
  string agent_session = 6;                     // random, new at each agent start
  string agent_version = 7;
  uint32 chunk_index   = 8;                     // 0-based
  uint32 chunk_count   = 9;                     // >= 1
  repeated NodeUsage     nodes      = 20;       // chunk 0 only
  repeated NamespaceInfo namespaces = 21;       // chunk 0 only
  repeated PodUsage      pods       = 22;
}

message ReportResponse {}

enum EndReason {
  END_REASON_UNSPECIFIED = 0;
  END_REASON_SUCCEEDED   = 1;
  END_REASON_FAILED      = 2;
  END_REASON_DELETED     = 3;
}

message Workload { string kind = 1; string name = 2; }

message PodUsage {
  string uid = 1;
  string namespace = 2;
  string name = 3;
  map<string, string> labels = 4;
  string node_name = 5;
  string node_uid = 6;
  Workload workload = 7;
  map<string, int64> requests = 8;   // cpu: millicores; memory and others: base units
  map<string, int64> limits = 9;
  string qos_class = 10;
  google.protobuf.Timestamp scheduled_at = 11;
  google.protobuf.Timestamp ended_at = 12;   // unset while the Pod runs
  EndReason end_reason = 13;
  uint32 run_seconds = 14;
}

message NodeUsage {
  string uid = 1;
  string name = 2;
  string provider_id = 3;
  map<string, string> labels = 4;
  map<string, int64> capacity = 5;
  map<string, int64> allocatable = 6;
  google.protobuf.Timestamp created_at = 7;
  google.protobuf.Timestamp ended_at = 8;
  uint32 run_seconds = 9;
}

message NamespaceInfo {
  string uid = 1;
  string name = 2;
  map<string, string> labels = 3;
}
```

**Requests and limits** are the effective Pod values of Kubernetes: `max(sum of containers + sidecars, largest init container) + overhead`. The agent uses `k8s.io/component-helpers/resource.PodRequests` and `PodLimits`.

**Workload** is the controller owner reference. For an owner of kind `ReplicaSet` whose name ends with `-<pod-template-hash label>`, the agent removes the suffix and sets kind `Deployment`. A Pod without a controller owner has an empty workload.

**Node UID of a Pod** is the uid of the ledger Node with the name `node_name` at report time. It is empty when the agent does not know the Node.

## Report ID

Each chunk has one ID. The NATS sender uses it as `Nats-Msg-Id`. The collector logs it.

```text
<cluster_id>-<window_start unix seconds>-<computed_at unix nanoseconds>-<chunk_index>
```

All clusters share the stream `COST_INGEST`, and the dedup works per stream. So the ID has the cluster ID. A resend of the same chunk has the same ID, so JetStream drops it within the 2 min dedup window.

## Transports

| Transport | Call | Ack | Payload |
|---|---|---|---|
| gRPC | unary `IngestService.Report` with the metadata `authorization`, `cost-cluster-id`, `cost-cluster-name` | the response | `ReportRequest` |
| NATS | JetStream publish to `cost.agent.v1.data.<tenant>.<cluster>` with `Nats-Msg-Id = <report ID>` | the PubAck | `ReportRequest` (protobuf, no wrapper) |

The NATS subject, the stream `COST_INGEST` and the auth callout do not change.

A chunk has at most **1,000 Pods** and at most **512 KiB** (encoded size, with the header, and in chunk 0 the nodes and namespaces). The agent starts a new chunk when the next Pod does not fit. A single Pod larger than 512 KiB goes in its own chunk. The limit keeps a chunk below the NATS limit of 1 MiB. v1 has no compression.

## Agent behaviour

### Start

1. The agent becomes the leader (only the leader sends).
2. It sets `observed_from = now` and `agent_session` to a random ID.
3. It reads all Pods, Nodes and Namespaces from the synced cache into the ledger.
4. **Backfill:** for each of the last `--report-backfill-windows` complete windows (default 1, max 8), it builds a report from the ledger and queues it. `observed_from` of a backfill report is the agent start time, so it is later than its `window_end`. This marks it as "live objects only".

### Each window end

1. At `window_end + jitter`, the agent builds the report of `[window_start, window_end)` with `observed_to = window_end`. The jitter is random in `[0, min(30 s, window / 10))`.
2. `observed_from = max(agent start, window_start)`.
3. It queues the chunks and sends them.
4. It removes from the ledger the objects with `ended_at < window_end`.

### Send queue

- The queue is in memory. It keeps each chunk encoded (protobuf bytes), not as objects.
- It holds at most **96 reports** and at most **64 MiB** of chunks. When a limit is exceeded, the agent drops the oldest report and logs `dropped report`. It always keeps the newest report.
- The agent sends the chunks in order. On an error it waits and tries again: 1 s, doubled up to 5 min.
- **Permanent errors:** gRPC `InvalidArgument` or `ResourceExhausted`, and NATS max payload exceeded. A resend cannot fix them. The agent logs `dropped report chunk` with `windowStart` and `chunk`, removes the chunk and sends the next chunk at once, without a wait.
- After an ack, the agent removes the chunk.

### Shutdown

When the context ends (SIGTERM, lost leadership):

1. The agent builds a **partial report** of the open window with `observed_to = now`.
2. It sends the queue for at most **10 s**.
3. It closes the sender. The manager releases the Lease (`LeaderElectionReleaseOnCancel`).

### Known limits

- On lost leadership, controller-runtime can stop the process without this graceful shutdown. The partial report of the open window can then be lost. The next leader still reports the live objects of that window, but the Pods that ended in it can be lost.
- With `--transport=none`, the agent keeps no ledger. It only logs the records.

## Settings

| Flag | Default | Rule |
|---|---|---|
| `--report-window` | `15m` | At least `1s`. It must divide one hour exactly (3600 s % window = 0), so windows align to the hour. Production: 5m, 10m, 15m, 30m or 60m. Tests use 10s. |
| `--report-backfill-windows` | `1` | 0 to 8 |

`--send-interval` is removed. Helm: `agent.report.window`, `agent.report.backfillWindows`. `agent.transport.sendInterval` is removed.

## Collector behaviour

1. It checks the report: `window_start` and `window_end` set and `window_end > window_start`, `chunk_count >= 1`, `chunk_index < chunk_count`, `observed_to` set, `computed_at` set, and each `run_seconds <= window_end - window_start`.
2. A bad report: gRPC returns `InvalidArgument`. NATS terminates the message and logs `dropped`.
3. A good report: it logs one `received` line and acks. Fields: `transport`, `tenantID`, `clusterID`, `clusterName`, `id`, `windowStart`, `windowEnd`, `observedFrom`, `observedTo`, `chunk` (`i/n`), `pods`, `nodes`, `namespaces`.

ClickHouse storage is a later step with its own plan. The table design for it:

```sql
CREATE TABLE pod_usage
(
    tenant_id LowCardinality(String), cluster_id String, window_start DateTime,
    pod_uid UUID, namespace LowCardinality(String), pod_name String,
    workload_kind LowCardinality(String), workload_name String,
    node_uid String, node_name String, labels Map(String, String),
    requests Map(String, Int64), scheduled_at DateTime, ended_at Nullable(DateTime),
    run_seconds UInt32, computed_at DateTime64(3)
)
ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY toYYYYMM(window_start)
ORDER BY (tenant_id, cluster_id, window_start, pod_uid);
```

`node_usage` uses the same pattern with `node_uid`. `report_log` has one row per chunk.

## Restart cases

| Case | Live Pods | Pods that ended in the window | Result |
|---|---|---|---|
| Graceful restart | correct | correct, except the seconds of the handover | complete |
| Crash | correct | lost from window start to new agent start | partial window (`observed_from` shows it) |
| Long outage | correct for backfilled windows | lost | gap in `report_log` |
| Collector down | correct (queued) | correct (queued) | late, complete up to 96 reports or 64 MiB |

## Example: a Deployment Pod moves to another node

Deployment `shop/web`, request `cpu: 500m`. Pod `web-7d9f-abc` runs on `node-b` since 08:12:40. Window 10:00–10:15.

| Time | Event | Ledger |
|---|---|---|
| 10:07:30 | Drain evicts `abc` (`deletionTimestamp` 10:08:00) | no time change |
| 10:07:31 | `web-7d9f-xyz` is bound to `node-c` | `xyz.scheduled_at = 10:07:31` |
| 10:07:46 | `abc` is deleted | `abc.ended_at = 10:07:46`, `DELETED` |
| 10:15:05 | Report 10:00–10:15 | `abc` 466 s on node-b, `xyz` 449 s on node-c |
| 10:30:05 | Report 10:15–10:30 | `xyz` 900 s |

The two Pods overlap for 15 s. Both reserve resources in that time, so 915 Pod-seconds is correct.

## Rejected: the event model

The event model sent UPSERT and DELETE records with sessions, sequence numbers, snapshot markers and heartbeats. It is rejected because:

- A missed DELETE makes a Pod run for ever, unless extra snapshot rules close it.
- The collector must keep state and build intervals from events.
- It has five message types and ordering rules. The windowed report has one message.

Vantage, CloudZero and OpenCost also use periodic reports or samples, not change events.

## Later steps

- ClickHouse writer in the collector.
- A PersistentVolume for the send queue.
- Usage (avg and max CPU and memory per window) from kubelet `/metrics/resource`, as new `PodUsage` fields.
- zstd compression when the volume needs it.
- A time-weighted request value for in-place Pod resize. v1 sends the value at report time.
