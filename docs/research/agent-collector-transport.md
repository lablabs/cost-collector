# Data transport from cost-agent to cost-collector

Status: research, 2026-11-30. Superseded for the transport: the implementation uses one unary gRPC call for each report chunk, or NATS JetStream (see [grpc.md](../protocol/grpc.md) and [nats.md](../protocol/nats.md)). All versions and dates are as of this date.

## Question

How do we make the data that `cost-agent` sends to `cost-collector` as small as possible?
The first assumption is: protobuf messages over gRPC or NATS. Is this assumption correct, and what else makes the data smaller?

Constraints:

- Many customer clusters send to one central collector.
- The agents are in customer networks. Assume outbound connections only, and assume that port 443 is the only open port.
- Unit tests must run without a cluster (fake client, `httptest`). E2E tests run on kind (CLAUDE.md).

## Answer

The assumption is half correct. Protobuf is a good choice, but it is not the largest lever, and a broker (NATS) is not necessary.

The order of effect, from our measurement (see [Measurements](#measurements)):

1. **Send a pruned cost model, not Kubernetes objects.** A pruned pod is about 390 bytes. The full pod is about 6,300 bytes as JSON and 3,900 bytes as Kubernetes protobuf. This is a factor of 10 to 16.
2. **Send only changes that affect cost.** Hash the pruned record. Send it only when the hash changes. Node heartbeats and most pod status updates then send nothing. This removes most of the traffic per hour.
3. **Compress batches with zstd (or gzip).** A batch of pruned records gets 5 times smaller. Batches of full objects get 25 to 30 times smaller, because they contain much repetition.
4. **Protobuf instead of JSON** for the pruned model makes the raw data 2 times smaller. After batch compression the difference is less than 10%. Protobuf is still the right choice, for the typed schema, the schema-evolution rules and the tools (buf).

For the transport, use **ConnectRPC (`connect-go`) unary calls over HTTPS on port 443**, with a protobuf `Push(batch)` request and gzip or zstd compression. It is plain HTTP, so it works through any ingress or proxy, and the handler tests run on `httptest`. The same handler also accepts gRPC clients.

Do not use NATS for agent-to-collector now. It adds a central cluster to run and operate. Its main benefit (buffering when the collector is down) is not necessary, because the agent sends **state**, not a log of events (see [Sync model](#2-sync-model)).

[Recommendation](#recommendation) has the protocol, a `.proto` sketch and open questions.

## Current state in this repo

- `internal/agent/controller/watcher.go` has one `Watcher` reconciler. It watches Node, Pod, Deployment, Service, PersistentVolumeClaim and PersistentVolume. It only logs each event. `Reconcile` does nothing.
- The informer cache keeps full objects. There is no `cache.Options` transform.
- `cost-collector` serves `/healthz` and `/readyz` only. It has no ingest API.
- `go.mod` has `google.golang.org/protobuf` as an indirect dependency only (through client-go). It has no gRPC, ConnectRPC or NATS dependency.
- controller-runtime v0.25.3 already reads built-in types from the API server as protobuf: `createRestConfig` sets `runtime.ContentTypeProtobuf` when `ContentType` is empty and the type is in the client-go scheme ([apimachinery.go](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/client/apiutil/apimachinery.go)). This is inside the customer cluster. It does not change what the agent sends to the collector.
- The agent options already have `--leader-elect`. Only the leader runs the controllers, so only one agent per cluster sends data.

## Evaluation criteria

1. Bytes on the wire: full snapshot, and per hour of normal churn.
2. Delivery guarantee, and how the collector detects lost data.
3. Behaviour when the collector is down.
4. Backpressure.
5. Firewall fit: outbound only, port 443, works through HTTP proxies and ingress.
6. Multi-tenancy and authentication (one identity per cluster).
7. Operational cost (what we must run centrally).
8. Go library maturity.
9. Testability without a cluster.

## Findings per option

### 1. What to send

**Full objects contain much data that has no cost value.**
Our measured pod (Deployment pod with an app container and a sidecar) is 6,272 bytes as JSON. `managedFields` alone is 1,400 bytes of it. A node is 11,017 bytes as JSON. Most of that is `status.images` and `status.conditions`. Neither has cost value.

**Cost-relevant fields per kind** (first proposal, see the [`.proto` sketch](#sketch-proto)):

| Kind | Fields |
|---|---|
| Node | uid, name, `spec.providerID`, labels for instance type, zone, region, capacity type (`karpenter.sh/capacity-type`, `eks.amazonaws.com/capacityType`, `cloud.google.com/gke-spot`, `kubernetes.azure.com/scalesetpriority`), node pool, arch, os; `status.capacity` and `status.allocatable` (cpu, memory, ephemeral-storage, pods, GPU); creation time; ready flag |
| Pod | uid, namespace, name, `spec.nodeName`, `status.phase`, `status.qosClass`, owner references (kind, name), labels (for allocation), per-container requests and limits (also init containers and `spec.overhead`), creation time, `status.startTime`, deletion time, container finish times |
| Deployment | uid, namespace, name, labels, `spec.replicas` (for workload grouping) |
| Service | uid, namespace, name, `spec.type` (LoadBalancer has a cloud cost), labels |
| PersistentVolumeClaim | uid, namespace, name, storage class, requested size, `spec.volumeName`, phase |
| PersistentVolume | uid, name, storage class, capacity, CSI driver, volume handle (to join with cloud bills), zone (node affinity), reclaim policy, claim ref |

Time fields come from the object, not from the arrival time at the collector. Cost is resources × time, and a delayed batch must not change the cost.

**controller-runtime can prune before the cache** (verified in the v0.25.3 source):

- `cache.Options.DefaultTransform` applies to all types; `cache.ByObject.Transform` applies to one type. The transform runs "when objects of the transformation are about to be committed to the cache" ([cache.go, lines 160-239](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/cache/cache.go#L160-L239)).
- `cache.TransformStripManagedFields()` sets `managedFields` to nil. The godoc says it "can lead to a significant reduction in memory usage" ([cache.go, line 411](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/cache/cache.go#L411-L422)).
- client-go: since v1.27 the transform "sees the object before any other actor", so it can change the object in place. It must be idempotent if cached objects go through `Replace()` ([delta_fifo.go, lines 164-176](https://github.com/kubernetes/client-go/blob/v0.37.0/tools/cache/delta_fifo.go#L164-L176)).
- `builder.OnlyMetadata` watches with `PartialObjectMetadata`, so the API server sends only metadata ([options.go, lines 102-112](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/builder/options.go#L102-L112)). We need `spec` and `status` of every watched kind, so this option does not fit. It could fit a later kind where only labels and owners matter (for example ReplicaSet for owner resolution).

A transform reduces agent memory. It does **not** reduce the bytes from the API server to the agent, and it does not decide what goes to the collector. The pruned model must be a separate type that the agent builds from the cached object. A transform that clears `managedFields`, `status.images` (Node) and annotations is still useful for agent memory at scale (see `docs/research/k8s-scale-simulation.md`).

**Privacy is a second reason to prune.** Pod specs contain env values, args and image names. Datadog and CAST AI both clear `managedFields` and redact secret-like env vars before they send full objects ([Datadog data_scrubber.go](https://github.com/DataDog/datadog-agent/blob/4fc31dc188bba3a9765f03b8f6003d2385be4857/pkg/redact/data_scrubber.go#L27-L67), [CAST AI cleaner](https://github.com/castai/k8s-agent/blob/27ed37665455eca4838a4b4b0e9879913645f38e/internal/services/controller/handlers/transformers/cleaner/transformer.go#L17-L72)). An allow-list model never sends these fields, so it needs no redaction rules.

### 2. Sync model

**Options:**

| Model | Bytes | Gap detection | Restart behaviour |
|---|---|---|---|
| Full snapshot each interval | high, constant | not needed: each snapshot is complete | simple |
| Deltas only (upsert / delete) | low | needs sequence numbers | lost state after a restart of either side |
| Snapshot first, then deltas, plus a periodic snapshot | low | sequence numbers; collector asks for a snapshot | agent sends a snapshot; collector asks for one |

**State, not events.** The agent does not need to send every watch event. It needs to send the current pruned state of every object that changed. controller-runtime already supports this: the workqueue de-duplicates keys, and `Reconcile` reads the current object from the cache. So `Reconcile` can do this:

1. Get the object from the cache. If it is not found, record a delete (tombstone) for its key.
2. Build the pruned record. Hash its deterministic protobuf encoding (`proto.MarshalOptions{Deterministic: true}`, [godoc](https://pkg.go.dev/google.golang.org/protobuf/proto#MarshalOptions)).
3. If the hash equals the last sent hash for this key, stop.
4. Else put the key in a "dirty" set.

A flush loop sends the dirty set as one batch every N seconds. This gives coalescing (a pod that changes 5 times in one interval goes out once) and batching. The memory of the dirty set is limited by the number of objects, not by the length of an outage.

**Effect of the hash:** the kubelet reports node status at least every `nodeStatusReportFrequency` (default 5m), and more often when the status changes ([kubelet config reference](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/)). Each report changes `resourceVersion`. Datadog skips objects with an unchanged `resourceVersion` ([cache.go](https://github.com/DataDog/datadog-agent/blob/4fc31dc188bba3a9765f03b8f6003d2385be4857/pkg/orchestrator/cache.go#L21-L75)), but this does not stop heartbeat updates. A hash of the pruned record stops them, because heartbeat fields are not in the record.

**Do not use `resourceVersion` for ordering at the collector.** The Kubernetes docs say that clients must treat resource versions as opaque ([API concepts, "Resource versions"](https://kubernetes.io/docs/reference/using-api/api-concepts/#resource-versions)). Send it only as information. Use our own sequence numbers for gaps.

**Gap detection (proposal):**

- Each agent process creates a random `session_id` at start (and after it gets the leader lease).
- Each request has `seq`, starting at 1 and +1 per request in the session.
- The collector stores the last `(session_id, seq)` per cluster.
  - Same session, `seq == last + 1`: apply.
  - Same session, `seq <= last`: duplicate after a retry. Acknowledge, do not apply again.
  - Unknown session, or `seq > last + 1`: answer `resync_required`. The agent then sends a full snapshot.
- A collector that lost its state also answers `resync_required`.

CAST AI uses the same idea with a `Continuity-Token` header and a full snapshot on mismatch ([castai.go](https://github.com/castai/k8s-agent/blob/27ed37665455eca4838a4b4b0e9879913645f38e/pkg/castai/castai.go#L29-L30), [controller.go](https://github.com/castai/k8s-agent/blob/27ed37665455eca4838a4b4b0e9879913645f38e/internal/services/controller/controller.go#L394-L397)).

**Periodic snapshot.** Send a full snapshot every few hours as anti-entropy, even without a gap. The collector marks objects that are not in a complete snapshot as deleted at the snapshot time. At 1,000 nodes this costs about 2.3 MB compressed per snapshot (see [Size estimate](#size-estimate)).

### 3. Encoding

**Protobuf wire format** ([encoding spec](https://protobuf.dev/programming-guides/encoding/)):

- Each field is a tag `(field_number << 3) | wire_type` plus the value. Field names are not on the wire.
- Integers are varints: 7 bits per byte, 1 to 10 bytes.
- Field numbers 1 to 15 take one byte for the tag; 16 to 2047 take two ([proto3 guide](https://protobuf.dev/programming-guides/proto3/)). Give frequent fields numbers 1 to 15.
- Store quantities as integers (millicores, bytes), not as strings such as `"512Mi"`.
- Store UIDs as 16 raw bytes, not as the 36-character string. Measured effect: pruned pod 388 → 348 bytes, compressed batch 75 → 63 bytes per object, because random UIDs do not compress.

**Measured: protobuf vs JSON.** Full pod: JSON 6,272 bytes, Kubernetes protobuf 3,906 bytes. Pruned pod: JSON 778 bytes, protobuf 391 bytes. After zstd on a batch of 3,000 pods, pruned JSON is 83 bytes and pruned protobuf is 76 bytes per pod. So, after compression, protobuf saves little. Its value is the typed schema, the evolution rules and the code generation.

**Kubernetes protobuf is not a useful wire format for us.** Kubernetes serves `application/vnd.kubernetes.protobuf` with a 4-byte `k8s\x00` prefix and an `Unknown` envelope ([API concepts](https://kubernetes.io/docs/reference/using-api/api-concepts/#protobuf-encoding)). It is not available for CRDs. It still carries every field. CBOR (`application/cbor`) is alpha and off by default in v1.37.3 ([kube_features.go](https://github.com/kubernetes/kubernetes/blob/v1.37.3/staging/src/k8s.io/apiserver/pkg/features/kube_features.go)).

**Schema rules** ([proto3 guide, "Updating A Message Type"](https://protobuf.dev/programming-guides/proto3/#updating)):

- Never change the number of a field.
- `reserved` the number and name of a deleted field.
- Proto3 keeps unknown fields, so an old collector can receive a new agent message.
- Add fields; do not change types (only some integer types are compatible).

**Tools:**

- buf v1.75.0 (2026-10-22): `buf lint` (`STANDARD` rules), `buf breaking --against '.git#branch=main'`, `buf generate` from `buf.gen.yaml` ([lint](https://buf.build/docs/lint/), [breaking](https://buf.build/docs/breaking/), [generate](https://buf.build/docs/generate/), [releases](https://github.com/bufbuild/buf/releases)). Pin it in `mise.toml`.
- protobuf-go v1.36.12 (`protoc-gen-go`) ([proxy](https://proxy.golang.org/google.golang.org/protobuf/@latest)).
- `protoc-gen-connect-go` for ConnectRPC, or `protoc-gen-go-grpc` for grpc-go.

### 4. Compression

**Measured** (3,000 pods + 100 nodes in one message, synthetic but realistic objects, see [Measurements](#measurements)):

| Format | Raw | gzip-6 | zstd default | Bytes per object (zstd) |
|---|---|---|---|---|
| Full JSON | 19.9 MB | 963 KB | 716 KB | 231 |
| Full Kubernetes protobuf | 12.6 MB | 863 KB | 705 KB | 227 |
| Pruned protobuf | 1.22 MB | 278 KB | 231 KB | 75 |
| Pruned protobuf, UID as bytes | 1.10 MB | 251 KB | 195 KB | 63 |

- zstd (default level) is 17 to 26% smaller than gzip-6 on this data.
- Batch compression removes most of the difference between formats, because objects of one workload repeat. Our generator repeats more than a real cluster, so the full-object ratios are optimistic.
- Pruning still wins by a factor of 3 after compression, because random fields (UIDs, IPs, container IDs) do not compress.

**Small messages compress badly.** One pruned pod alone: 388 bytes raw, 314 bytes with zstd. With a 4 KiB zstd dictionary trained on 1,000 pruned pods: 178 bytes ([klauspost `dict` builder](https://github.com/klauspost/compress/tree/v1.20.5/dict), [`WithEncoderDict`](https://github.com/klauspost/compress/blob/v1.20.5/zstd/encoder_options.go)). Batching gives the same gain without a dictionary to version and distribute. So batch first; defer dictionaries.

**Library support:**

- grpc-go v1.85.0: gzip is in core (`encoding/gzip`, marked EXPERIMENTAL). zstd is not in core ([encoding/](https://github.com/grpc/grpc-go/tree/v1.85.0/encoding)). The third-party `mostynb/go-grpc-compression` has zstd, but its last release is v1.2.3 from 2024-06 ([repo](https://github.com/mostynb/go-grpc-compression)).
- connect-go: gzip is the default. You can register other compressors (`WithCompression` in v1, `connecthttp.WithCompressors` in v2). The core names `zstd` but does not ship it ([connect.go v2.0.2](https://github.com/connectrpc/connect-go/blob/v2.0.2/connect.go), [option.go v1.21.1](https://github.com/connectrpc/connect-go/blob/v1.21.1/option.go)). A zstd compressor is a few lines around `klauspost/compress/zstd` v1.20.5.
- NATS: core NATS has no message compression. The nats.go `Compression` option is "currently only supported for Websocket connections" ([nats.go](https://github.com/nats-io/nats.go/blob/v1.56.0/nats.go)). The server compresses routes and leafnode links with S2 since v2.10.0 ([release](https://github.com/nats-io/nats-server/releases/tag/v2.10.0), [opts.go](https://github.com/nats-io/nats-server/blob/v2.15.3/server/opts.go)). JetStream can compress stored data with S2 ([stream_config.go](https://github.com/nats-io/nats.go/blob/v1.56.0/jetstream/stream_config.go)). With a plain client connection, the agent must compress the payload itself.
- OTLP exporters use gzip by default; zstd is an option ([otlpexporter](https://github.com/open-telemetry/opentelemetry-collector/blob/8b726de5aff577e3e878506d85ef04d93bbaeea6/exporter/otlpexporter/factory.go#L42-L43), [compressiontype.go](https://github.com/open-telemetry/opentelemetry-collector/blob/8b726de5aff577e3e878506d85ef04d93bbaeea6/config/configcompression/compressiontype.go#L12-L18)).

### 5. Transport

#### gRPC (grpc-go v1.85.0, 2026-10-27)

- RPC types: unary, server streaming, client streaming, bidirectional ([core concepts](https://grpc.io/docs/what-is-grpc/core-concepts/)).
- Default max receive message size is 4 MB on client and server ([server.go](https://github.com/grpc/grpc-go/blob/v1.85.0/server.go), [clientconn.go](https://github.com/grpc/grpc-go/blob/v1.85.0/clientconn.go)).
- Keepalive: client pings are off by default. The server enforces a minimum ping interval of 5 min by default and sends GOAWAY `too_many_pings` if a client pings more often ([keepalive guide](https://grpc.io/docs/guides/keepalive/)). Long-lived streams through customer proxies need this tuning.
- Flow control applies to streams ([flow control guide](https://grpc.io/docs/guides/flow-control/)).
- Needs HTTP/2 end to end. An L4 load balancer pins a long-lived connection to one backend; an L7 balancer is needed to spread streams ([gRPC load balancing](https://grpc.io/blog/grpc-load-balancing/)). The ingress needs gRPC mode, for example `nginx.ingress.kubernetes.io/backend-protocol: "GRPC"` ([ingress-nginx gRPC](https://kubernetes.github.io/ingress-nginx/examples/grpc/)); note that ingress-nginx is retired ([Kubernetes blog](https://kubernetes.io/blog/2025/11/11/ingress-nginx-retirement/)).
- Customer HTTP proxies that terminate TLS often speak only HTTP/1.1. This is a risk for outbound-only agents. (We found no primary source with numbers; treat it as an assumption to verify with customers.)
- Tests: `bufconn` or a real listener.
- Verdict: works, but a client stream gives little over unary batches for data that we send every 15 to 60 seconds, and HTTP/2 end to end is a deployment risk.

#### ConnectRPC (connect-go v1.21.1, 2026-10-14; v2.0.2, 2026-10-21)

- One handler serves three protocols: Connect, gRPC and gRPC-Web ([README](https://github.com/connectrpc/connect-go/blob/v2.0.2/README.md)).
- Connect "works over HTTP/1.1 or HTTP/2". Only bidirectional streaming needs HTTP/2 ([protocol](https://connectrpc.com/docs/protocol/)).
- A unary Connect call is a normal `POST` with `Content-Type: application/proto` and `Content-Encoding`. Proxies, ingress controllers, Gateway API and WAFs handle it like any HTTPS request.
- The handler is an `http.Handler`. The collector can mount it next to `/healthz`. Unit tests use `httptest.NewServer` (CLAUDE.md pattern).
- v2 is new (October 2026). v1 "remains stable and supported indefinitely" ([README](https://github.com/connectrpc/connect-go/blob/v2.0.2/README.md), [v2 migration](https://github.com/connectrpc/connect-go/blob/v2.0.2/docs/v2-migration.md)).
- Verdict: same protobuf schema and tools as gRPC, fewer network constraints, simple tests.

#### NATS (nats-server v2.15.3, 2026-11-11; nats.go v1.56.0, 2026-11-17)

- **Core NATS** is at-most-once: a subscriber that is offline "never sees that message" ([core NATS](https://docs.nats.io/nats-concepts/core-nats)). Not enough alone for data that we must not lose.
- **JetStream** gives at-least-once with acks (default AckWait 30 s), publish dedup with the `Nats-Msg-Id` header in a duplicate window (default 2 min), and exactly-once with double ack on the consumer side ([streams](https://docs.nats.io/nats-concepts/jetstream/streams), [delivery](https://docs.nats.io/learn/jetstream/delivery-and-acknowledgment)). It also has a KV store and an object store ([KV](https://docs.nats.io/nats-concepts/jetstream/key-value-store), [object store](https://docs.nats.io/nats-concepts/jetstream/obj_store)).
- **Max payload** is 1 MB by default; the docs advise against values over 8 MB ([const.go](https://github.com/nats-io/nats-server/blob/v2.15.3/server/const.go), [configuration](https://docs.nats.io/running-a-nats-service/configuration)). A snapshot must be split into chunks.
- **Multi-tenancy:** accounts isolate subject spaces; decentralized JWT with NKeys (operator → account → user); auth callout since v2.10 ([accounts](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/accounts), [JWT](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/jwt), [auth callout](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/auth_callout)). This is strong, but it is a second identity system next to the identity provider.
- **Firewall:** client port 4222 and leafnode port 7422 by default. Leaf nodes connect outbound and can use WebSocket (`wss`, port 443) ([leaf nodes](https://docs.nats.io/running-a-nats-service/configuration/leafnodes), [websocket.go](https://github.com/nats-io/nats-server/blob/v2.15.3/server/websocket.go)). A leaf node per customer means one more server in each customer cluster.
- **Operations:** JetStream needs 3 or 5 servers, and R3 replication for production ([JetStream clustering](https://docs.nats.io/running-a-nats-service/configuration/clustering/jetstream_clustering)). The Helm chart has cluster and JetStream off by default ([values.yaml](https://github.com/nats-io/k8s/blob/nats-2.15.3/helm/charts/nats/values.yaml)).
- **Behaviour when the collector is down:** JetStream keeps messages. But our agent sends state; it does not need a durable event log (see [Sync model](#2-sync-model)).
- **Tests:** the server can run embedded in a Go test. This is possible but heavier than `httptest`.
- Verdict: good for a central fan-out later (collector → analysers). Too much operation and a second auth system for the agent link now.

#### Plain HTTPS POST (protobuf + zstd)

- Same bytes as a Connect unary call. We must write the content-type handling, error model and client code ourselves.
- Datadog and CAST AI both use HTTPS POST with an API-key header ([Datadog endpoints.go](https://github.com/DataDog/datadog-agent/blob/4fc31dc188bba3a9765f03b8f6003d2385be4857/comp/forwarder/defaultforwarder/endpoints/endpoints.go#L57-L62), [CAST AI castai.go](https://github.com/castai/k8s-agent/blob/27ed37665455eca4838a4b4b0e9879913645f38e/pkg/castai/castai.go#L163-L216)).
- Verdict: valid. ConnectRPC gives the same wire behaviour with generated client and server code.

#### OTLP as precedent

- The OpenTelemetry `k8sobjects` receiver turns each object into a log record (the full unstructured object) and exports OTLP protobuf over gRPC or HTTP with gzip by default ([unstructured_to_logdata.go](https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/1fb358e6ffd8aa45b1267591b7057a150303a30d/receiver/k8sobjectsreceiver/unstructured_to_logdata.go#L50-L85)). It does not prune.
- OTLP shows the design we copy: one protobuf schema, both gRPC and HTTP transports, compressed batches, retry in the exporter.
- Verdict: do not use OTLP logs as our schema. A typed cost model is much smaller and safer.

### 6. Prior art

| Product (version) | Transport | Encoding | Compression | Sync | Pruning |
|---|---|---|---|---|---|
| OpenCost v1.121.5 | files in a bucket (S3, GCS, Azure) | "bingen" binary, JSON option | gzip only in streaming mode | full window files (hourly, daily), export every 5 min | aggregated cost model, not objects ([pipeline.go](https://github.com/opencost/opencost/blob/v1.121.5/pkg/kubemodel/pipeline.go#L14), [encoder.go](https://github.com/opencost/opencost/blob/v1.121.5/core/pkg/exporter/encoder.go)) |
| Kubecost / IBM FinOps agent (chart 1.0.35) | same bucket model, `federated-store.yaml` | as OpenCost | as OpenCost | every 10 min | aggregated ([emitter.go](https://github.com/kubecost/ibm-finops-agent/blob/8b2f1b4795bb40a3f7b959dea0b4709af30cc2ca/kubecost/emitter.go#L52-L123), [config.go](https://github.com/kubecost/ibm-finops-agent/blob/8b2f1b4795bb40a3f7b959dea0b4709af30cc2ca/kubecost/config.go#L35-L42)) |
| Datadog orchestrator explorer (agent main, agent-payload v5.0.217) | HTTPS POST `/api/v2/orch`, `/api/v2/orchmanif` | protobuf envelope; manifests are JSON bytes inside | zstd | check every 10 s; skip unchanged `resourceVersion`; re-send after 3 min | `managedFields`, last-applied annotation, secret-like env ([agent.proto](https://github.com/DataDog/agent-payload/blob/v5.0.217/proto/process/agent.proto#L292-L314), [payload.go](https://github.com/DataDog/datadog-agent/blob/4fc31dc188bba3a9765f03b8f6003d2385be4857/pkg/process/util/api/payload.go#L39-L44)) |
| CAST AI k8s-agent (main@27ed376) | HTTPS POST `/agent-deltas` | JSON | gzip | first full snapshot, then deltas every 15 s; continuity token; resync on request | `managedFields`, secret-like env, annotation prefixes ([types.go](https://github.com/castai/k8s-agent/blob/27ed37665455eca4838a4b4b0e9879913645f38e/pkg/castai/types.go#L101-L122), [config.go](https://github.com/castai/k8s-agent/blob/27ed37665455eca4838a4b4b0e9879913645f38e/internal/config/config.go#L193-L200)) |
| Komodor agent (chart appVersion 0.2.250) | HTTPS and WebSocket (`wss://app.komodor.com`) | not public | not public | not public | secret redaction, jq selectors ([_communication.tpl](https://github.com/komodorio/helm-charts/blob/8855ce09272293df8ecd691463c35442d01e7823/charts/komodor-agent/templates/_communication.tpl#L5-L11), [values.yaml](https://github.com/komodorio/helm-charts/blob/8855ce09272293df8ecd691463c35442d01e7823/charts/komodor-agent/values.yaml#L189-L207)) |
| OTel `k8sobjects` receiver | OTLP gRPC or HTTP | protobuf | gzip default | pull (full list, default 1 h) or watch | none ([README](https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/1fb358e6ffd8aa45b1267591b7057a150303a30d/receiver/k8sobjectsreceiver/README.md#L57-L79)) |

Observations:

- None of these agents uses a message broker between the customer cluster and the SaaS. All use HTTPS (or OTLP over HTTP/gRPC) on port 443, or a bucket.
- The two agents that send objects (Datadog, CAST AI) send full JSON objects with pruning by deny-list. The two cost tools (OpenCost, Kubecost) send an aggregated model. Our pruned model is between these two.
- CAST AI's "snapshot, then deltas, then resync on token mismatch" is the same protocol that we propose.

## Measurements

Method (throw-away program, not in the repo): Go 1.27.4, `k8s.io/api` v0.37.0, `google.golang.org/protobuf` v1.36.12, `klauspost/compress` v1.20.5.

- 3,000 pods and 100 nodes. Each pod is a Deployment pod on EKS: app container with 9 env vars, probes and 2 ports; an Envoy sidecar; projected service-account volume; 2 `managedFields` entries; 5 conditions; 2 container statuses with random container IDs; 300 different workloads with different requests. Each node has 22 Karpenter/EKS labels, 4 conditions, 30 images in `status.images` and 2 `managedFields` entries.
- Full JSON: `encoding/json`. Full Kubernetes protobuf: the generated `Marshal()` of each object (without the 4-byte prefix and `Unknown` envelope).
- Pruned protobuf: encoded with `protowire` by hand, with the same bytes that `protoc-gen-go` produces for the fields in the [sketch](#sketch-proto). Pruned JSON: a Go struct with the same fields.
- Batch: all records in one message (length-prefixed, as a `repeated` field). gzip level 6 (stdlib), zstd `SpeedFastest` and `SpeedDefault`.

Per object, uncompressed (average bytes):

| Object | Full JSON | JSON without `managedFields` | Full k8s protobuf | Pruned JSON | Pruned protobuf |
|---|---|---|---|---|---|
| Pod | 6,272 | 4,864 | 3,906 | 778 | 391 (348 with UID as bytes; 312 with 2 labels only) |
| Node | 11,017 | 10,079 | 9,144 | n/a | 447 |

Batches, bytes:

| Batch | Raw | gzip-6 | zstd fastest | zstd default |
|---|---|---|---|---|
| 3,000 pods + 100 nodes, full JSON | 19,919,716 | 963,629 | 672,327 | 716,431 |
| same, JSON without `managedFields` | 15,601,916 | 895,954 | 652,672 | 709,169 |
| same, full k8s protobuf | 12,640,614 | 862,660 | 669,056 | 705,140 |
| same, pruned protobuf | 1,218,387 | 278,097 | 232,625 | 231,344 |
| same, pruned protobuf, UID as bytes | 1,096,387 | 251,090 | 191,540 | 195,064 |
| 3,000 pods, pruned JSON | 2,337,660 | 304,107 | 225,621 | 249,468 |
| 3,000 pods, pruned protobuf | 1,173,380 | 273,814 | 228,359 | 226,651 |
| 500 pods, full JSON | 3,136,040 | 159,091 | 110,885 | 121,236 |
| 500 pods, pruned protobuf | 195,550 | 45,821 | 38,883 | 41,339 |

Single messages (delta of one object), average bytes: pruned pod 388 raw, 319 gzip, 314 zstd, 178 zstd with a 4 KiB trained dictionary. Full JSON pod 6,272 raw, 2,126 zstd.

Limits of the measurement:

- The objects are synthetic. Real clusters have more variety (more labels, annotations, env, init containers), so real full objects are larger and compress less well. The pruned numbers depend less on this, because the pruned model has a fixed shape.
- We did not measure CPU time. zstd `SpeedFastest` gives almost the same size as `SpeedDefault` here.

## Size estimate

**This is an estimate, not a measurement.** Cluster: 1,000 nodes, 30,000 pods. Per-object sizes come from the measurement above.

Full snapshot:

| Format | Arithmetic | Result |
|---|---|---|
| Full JSON, raw | 30,000 × 6,272 + 1,000 × 11,017 | ≈ 199 MB |
| Full JSON, zstd batch | 31,000 × 231 | ≈ 7.2 MB (optimistic) |
| Pruned protobuf, raw | 30,000 × 391 + 1,000 × 447 | ≈ 12.2 MB |
| Pruned protobuf, zstd batch | 31,000 × 75 | ≈ 2.3 MB |

Churn per hour. Assumptions (not from a source): 10% of pods replaced per hour (3,000 new, 3,000 deleted). A full pod lifecycle gives about 8 watch events (create, bind, container creating, running, ready, terminating, terminated, delete). Each node sends 12 status updates per hour (one per 5 min, see the kubelet `nodeStatusReportFrequency`).

| Model | Arithmetic | Per hour | Per day |
|---|---|---|---|
| Every watch event, full JSON, raw | 24,000 × 6,272 + 12,000 × 11,017 | ≈ 283 MB | ≈ 6.8 GB |
| Every watch event, full JSON, zstd (ratio 27 from the batch measurement) | 283 MB / 27 | ≈ 10.5 MB | ≈ 250 MB |
| Pruned snapshot every 5 min, zstd | 12 × 2.3 MB | ≈ 28 MB | ≈ 660 MB |
| Pruned deltas with hash, zstd, plus snapshot every 6 h | pods: 3,000 × 4 upserts × 391 B + 3,000 × ~25 B deletes ≈ 4.8 MB raw; zstd ratio 5.3 → 0.9 MB; nodes: 0 (heartbeat fields are not in the record); snapshot: 2.3 MB / 6 h ≈ 0.4 MB | ≈ 1.3 MB | ≈ 31 MB |

The pruned delta model is about 200 times smaller than raw full events and about 8 times smaller than compressed full events. For 100 such clusters the collector receives about 3 GB per day.

## Comparison

| Criterion | ConnectRPC unary | gRPC client stream | NATS JetStream | Plain HTTPS POST |
|---|---|---|---|---|
| Bytes on wire | same (protobuf + gzip/zstd) | same | same, agent compresses itself; 1 MB max payload | same |
| Delivery guarantee | at-least-once with retries + `(session, seq)` dedup | same, per stream | at-least-once, dedup by `Nats-Msg-Id` | as ConnectRPC |
| Collector down | agent keeps dirty set; resync if too long | same | broker buffers | as ConnectRPC |
| Backpressure | HTTP status / `retry-after` style answer | HTTP/2 flow control | consumer pull rate; publish acks | HTTP status |
| Firewall, port 443, proxies | yes, HTTP/1.1 or HTTP/2 | needs HTTP/2 end to end | 4222/7422, or WebSocket on 443 | yes |
| Multi-tenancy, auth | bearer token per cluster, mTLS later | same | accounts, JWT, NKeys (second identity system) | same |
| Central operation | the collector only | collector + L7 LB for gRPC | NATS cluster (3+ nodes) + collector | the collector only |
| Go maturity | connect-go v1 stable; v2 new | grpc-go very mature | nats.go mature | stdlib |
| Unit tests without a cluster | `httptest` | `bufconn` | embedded server | `httptest` |

## Recommendation

### Build first

1. **Pruned cost model in protobuf.** Create `proto/lablabs/cost/v1/` with the sketch below. Add buf (lint, breaking, generate) and pin it in `mise.toml`. Add `buf lint` and `buf breaking` to `mise run lint`.
2. **Converter functions** in the agent: `corev1.Pod → costv1.Pod` and so on. Table tests with fake objects. This is pure code and easy to test first (TDD).
3. **Cache transform** in the agent: `DefaultTransform` that clears `managedFields`, plus `ByObject` for Node to clear `status.images`. This is for agent memory only.
4. **State outbox** in the `Watcher`: `Reconcile` converts, hashes and marks dirty. A flush loop sends a batch every `--flush-interval` (default 30s). Max 2,000 records per request, so a compressed request stays well under 1 MiB.
5. **Sync protocol**: `session_id` + `seq`, full snapshot at start and every `--snapshot-interval` (default 6h), `resync_required` from the collector. Snapshot chunks carry `snapshot_id`, chunk index and a `last` flag.
6. **Transport**: connect-go unary `IngestService.Push`, HTTPS, gzip first (built in). Add zstd (klauspost) as a registered compressor when the server side is ready. Auth: bearer token per cluster (the `--ingest-token` flag from `docs/research/cli-framework.md`). The collector derives the cluster identity from the token, not from the message.
7. **Collector**: mount the Connect handler next to `/healthz`. Store the last `(session_id, seq)` per cluster. Tests with `httptest` and an in-process agent client. E2E on kind: agent → collector through the in-cluster Service.

Every new flag needs validation tests, `values.yaml`, the deployment template and the README table (CLAUDE.md).

### Defer

- NATS / JetStream. Reconsider for a central fan-out from the collector to analysers, or if we need a durable log of raw events.
- gRPC streaming. A Connect handler already accepts gRPC clients if we need them later.
- zstd dictionaries. Batching gives the same effect.
- mTLS per cluster. Start with bearer tokens over TLS.
- Digest-based anti-entropy (send hashes, the collector asks for differences). A pruned snapshot is only about 2.3 MB at 1,000 nodes.

<a id="sketch-proto"></a>

### Sketch: `.proto`

```proto
syntax = "proto3";

package lablabs.cost.v1;

option go_package = "github.com/lablabs/cost-collector/gen/lablabs/cost/v1;costv1";

// IngestService receives cluster state from cost-agent.
service IngestService {
  // Push sends one batch: a snapshot chunk or a set of changes.
  rpc Push(PushRequest) returns (PushResponse);
}

message PushRequest {
  bytes session_id = 1;        // 16 random bytes, new per agent process and per leader term
  uint64 seq = 2;              // 1, 2, 3, ... per session; a retry repeats the same seq
  int64 sent_at_unix_ms = 3;
  oneof body {
    SnapshotChunk snapshot = 4;
    Changes changes = 5;
  }
  string agent_version = 15;
}

message PushResponse {
  uint64 acked_seq = 1;
  bool resync_required = 2;    // agent must send a full snapshot next
}

message SnapshotChunk {
  bytes snapshot_id = 1;       // 16 random bytes
  uint32 index = 2;            // 0, 1, 2, ...
  bool last = 3;               // collector applies the snapshot after the last chunk
  repeated Object objects = 4;
}

message Changes {
  repeated Object upserts = 1;
  repeated Ref deletes = 2;
}

message Ref {
  Kind kind = 1;
  bytes uid = 2;               // 16 bytes
  int64 deleted_at_unix = 3;   // from deletionTimestamp or observation time
}

enum Kind {
  KIND_UNSPECIFIED = 0;
  KIND_NODE = 1;
  KIND_POD = 2;
  KIND_DEPLOYMENT = 3;
  KIND_SERVICE = 4;
  KIND_PERSISTENT_VOLUME_CLAIM = 5;
  KIND_PERSISTENT_VOLUME = 6;
}

message Object {
  uint64 resource_version = 1; // information only; do not use for ordering
  oneof kind {
    Node node = 2;
    Pod pod = 3;
    Deployment deployment = 4;
    Service service = 5;
    PersistentVolumeClaim pvc = 6;
    PersistentVolume pv = 7;
  }
}

message Resources {
  uint64 cpu_millis = 1;
  uint64 memory_bytes = 2;
  uint64 ephemeral_storage_bytes = 3;
  uint64 pods = 4;
  map<string, uint64> extended = 5; // for example nvidia.com/gpu
}

message Node {
  bytes uid = 1;
  string name = 2;
  string provider_id = 3;
  string instance_type = 4;    // node.kubernetes.io/instance-type
  string region = 5;
  string zone = 6;
  CapacityType capacity_type = 7;
  string node_pool = 8;
  string arch = 9;
  Resources capacity = 10;
  Resources allocatable = 11;
  int64 created_at_unix = 12;
  bool ready = 13;
  map<string, string> labels = 16; // optional allow-list from agent config
}

enum CapacityType {
  CAPACITY_TYPE_UNSPECIFIED = 0;
  CAPACITY_TYPE_ON_DEMAND = 1;
  CAPACITY_TYPE_SPOT = 2;
  CAPACITY_TYPE_RESERVED = 3;
}

message Owner {
  string kind = 1;
  string name = 2;
}

message Container {
  string name = 1;
  Resources requests = 2;
  Resources limits = 3;
  bool init = 4;
  bool sidecar = 5;            // restartable init container
}

message Pod {
  bytes uid = 1;
  string namespace = 2;
  string name = 3;
  string node_name = 4;
  PodPhase phase = 5;
  QOSClass qos_class = 6;
  repeated Owner owners = 7;
  repeated Container containers = 8;
  Resources overhead = 9;
  int64 created_at_unix = 10;
  int64 started_at_unix = 11;
  int64 finished_at_unix = 12; // last container finish time, if all terminated
  int64 deleted_at_unix = 13;
  map<string, string> labels = 14;
}

enum PodPhase {
  POD_PHASE_UNSPECIFIED = 0;
  POD_PHASE_PENDING = 1;
  POD_PHASE_RUNNING = 2;
  POD_PHASE_SUCCEEDED = 3;
  POD_PHASE_FAILED = 4;
}

enum QOSClass {
  QOS_CLASS_UNSPECIFIED = 0;
  QOS_CLASS_GUARANTEED = 1;
  QOS_CLASS_BURSTABLE = 2;
  QOS_CLASS_BEST_EFFORT = 3;
}

message Deployment {
  bytes uid = 1;
  string namespace = 2;
  string name = 3;
  int32 replicas = 4;
  map<string, string> labels = 5;
}

message Service {
  bytes uid = 1;
  string namespace = 2;
  string name = 3;
  string type = 4;             // LoadBalancer has a cloud cost
  map<string, string> labels = 5;
}

message PersistentVolumeClaim {
  bytes uid = 1;
  string namespace = 2;
  string name = 3;
  string storage_class = 4;
  uint64 requested_bytes = 5;
  string volume_name = 6;
  string phase = 7;
  map<string, string> labels = 8;
}

message PersistentVolume {
  bytes uid = 1;
  string name = 2;
  string storage_class = 3;
  uint64 capacity_bytes = 4;
  string csi_driver = 5;
  string volume_handle = 6;    // joins with the cloud bill
  string zone = 7;
  string reclaim_policy = 8;
  string claim_namespace = 9;
  string claim_name = 10;
  int64 created_at_unix = 11;
}
```

Notes on the sketch:

- Field numbers 1 to 15 hold the fields that every record has.
- The owner chain Pod → ReplicaSet → Deployment needs ReplicaSets. Either watch ReplicaSets (metadata-only is enough) or resolve the Deployment name in the agent. This is an open question.

### Sync protocol, step by step

1. The agent becomes leader. It creates `session_id` and sets `seq = 1`.
2. It waits for the cache sync. It sends a snapshot in chunks of max 2,000 objects. Each chunk is one `Push`.
3. The collector applies the snapshot after the chunk with `last = true`. Objects of this cluster that are not in the snapshot are deleted at the snapshot time.
4. Each `--flush-interval`, the agent sends the dirty set as `Changes`. It clears an entry only after the collector acknowledges the `seq`.
5. On a network error or a 5xx answer, the agent retries the same request with the same `seq` and exponential backoff. New changes wait in the dirty set.
6. If the collector answers `resync_required`, or the outage is longer than `--snapshot-interval`, the agent starts again at step 2 with the same session and the next `seq`.
7. Each `--snapshot-interval`, the agent sends a full snapshot as anti-entropy.

### Open questions for you

1. Which labels must the collector receive for cost allocation? All pod labels, an allow-list in the chart, or none (namespace + owner only)? This changes the pod record between 310 and 390 bytes, and has privacy impact.
2. Do we need the Deployment name for each pod? Then we must watch ReplicaSets or resolve owners in the agent.
3. How fresh must the data in the UI be? This sets `--flush-interval` (proposal: 30s).
4. Is a bearer token per cluster enough at the start, or do customers require mTLS?
5. Do customers use HTTP proxies for outbound traffic? Then the agent needs `HTTPS_PROXY` support (Go's default transport reads it) and we must avoid HTTP/2-only protocols.
6. connect-go v1.21 (stable, long support) or v2.0 (new in October 2026, no migration later)?
7. Must the collector keep raw history of each object change (audit), or only the cost timeline? Raw history would make a durable log (for example JetStream) more useful.

## Sources

- controller-runtime v0.25.3: [cache.go](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/cache/cache.go), [builder/options.go](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/builder/options.go), [apiutil/apimachinery.go](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/client/apiutil/apimachinery.go)
- client-go v0.37.0: [tools/cache/delta_fifo.go](https://github.com/kubernetes/client-go/blob/v0.37.0/tools/cache/delta_fifo.go)
- Kubernetes: [API concepts](https://kubernetes.io/docs/reference/using-api/api-concepts/), [kubelet config reference](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/), [kube_features.go v1.37.3](https://github.com/kubernetes/kubernetes/blob/v1.37.3/staging/src/k8s.io/apiserver/pkg/features/kube_features.go), [ingress-nginx retirement](https://kubernetes.io/blog/2025/11/11/ingress-nginx-retirement/)
- Protocol Buffers: [encoding](https://protobuf.dev/programming-guides/encoding/), [proto3 guide](https://protobuf.dev/programming-guides/proto3/), [protobuf-go `MarshalOptions`](https://pkg.go.dev/google.golang.org/protobuf/proto#MarshalOptions)
- buf v1.75.0: [lint](https://buf.build/docs/lint/), [breaking](https://buf.build/docs/breaking/), [generate](https://buf.build/docs/generate/), [releases](https://github.com/bufbuild/buf/releases)
- grpc-go v1.85.0: [encoding/](https://github.com/grpc/grpc-go/tree/v1.85.0/encoding), [server.go](https://github.com/grpc/grpc-go/blob/v1.85.0/server.go), [keepalive](https://grpc.io/docs/guides/keepalive/), [flow control](https://grpc.io/docs/guides/flow-control/), [load balancing](https://grpc.io/blog/grpc-load-balancing/), [mostynb/go-grpc-compression](https://github.com/mostynb/go-grpc-compression)
- connect-go: [README v2.0.2](https://github.com/connectrpc/connect-go/blob/v2.0.2/README.md), [protocol](https://connectrpc.com/docs/protocol/), [option.go v1.21.1](https://github.com/connectrpc/connect-go/blob/v1.21.1/option.go), [v2 migration](https://github.com/connectrpc/connect-go/blob/v2.0.2/docs/v2-migration.md)
- NATS (server v2.15.3, nats.go v1.56.0): [core NATS](https://docs.nats.io/nats-concepts/core-nats), [streams](https://docs.nats.io/nats-concepts/jetstream/streams), [delivery](https://docs.nats.io/learn/jetstream/delivery-and-acknowledgment), [leaf nodes](https://docs.nats.io/running-a-nats-service/configuration/leafnodes), [configuration](https://docs.nats.io/running-a-nats-service/configuration), [accounts](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/accounts), [JWT](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/jwt), [JetStream clustering](https://docs.nats.io/running-a-nats-service/configuration/clustering/jetstream_clustering), [const.go](https://github.com/nats-io/nats-server/blob/v2.15.3/server/const.go), [opts.go](https://github.com/nats-io/nats-server/blob/v2.15.3/server/opts.go), [nats.go](https://github.com/nats-io/nats.go/blob/v1.56.0/nats.go)
- klauspost/compress v1.20.5: [zstd encoder options](https://github.com/klauspost/compress/blob/v1.20.5/zstd/encoder_options.go), [dict](https://github.com/klauspost/compress/tree/v1.20.5/dict)
- Prior art: [OpenCost v1.121.5](https://github.com/opencost/opencost/tree/v1.121.5), [IBM FinOps agent](https://github.com/kubecost/ibm-finops-agent/tree/8b2f1b4795bb40a3f7b959dea0b4709af30cc2ca), [Datadog agent](https://github.com/DataDog/datadog-agent/tree/4fc31dc188bba3a9765f03b8f6003d2385be4857/pkg/orchestrator), [DataDog agent-payload v5.0.217](https://github.com/DataDog/agent-payload/blob/v5.0.217/proto/process/agent.proto), [CAST AI k8s-agent](https://github.com/castai/k8s-agent/tree/27ed37665455eca4838a4b4b0e9879913645f38e), [Komodor helm-charts](https://github.com/komodorio/helm-charts/tree/8855ce09272293df8ecd691463c35442d01e7823), [OTel k8sobjects receiver](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/1fb358e6ffd8aa45b1267591b7057a150303a30d/receiver/k8sobjectsreceiver), [OTel collector](https://github.com/open-telemetry/opentelemetry-collector/tree/8b726de5aff577e3e878506d85ef04d93bbaeea6)
