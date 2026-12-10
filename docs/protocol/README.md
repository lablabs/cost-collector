# Protocol between cost-agent and cost-collector

Status: protocol v1 (windowed report) is implemented, 2026-12-03. The current contract is [v1-message-format.md](v1-message-format.md).

This folder defines what `cost-agent` sends to `cost-collector`, and how it sends it.

## Documents

| Document | Content | Status |
|---|---|---|
| [cost-agent-data.md](cost-agent-data.md) | The data model v1: which kinds and which fields the agent sends, and why. Each step is explained. | Draft, decided |
| [grpc.md](grpc.md) | The gRPC ingest API: listeners, metadata, identity, `grpcurl` examples, exposure | Decided |
| [auth.md](auth.md) | Agent token authentication: JWT format, JWK set sources, key rotation, the development CLI | Implemented |
| [http-apis.md](http-apis.md) | The HTTP APIs: token rules, tenant path rule, error format, Swagger UI, the cost endpoints, how to add an endpoint | Implemented |
| [cost-model.md](cost-model.md) | The cost model v1: node price lookup, split by pod run time, DaemonSet setting, node cost job, limits, path to v2 and v3 | Implemented |
| [authorizer.md](authorizer.md) | The custom authorizer contract (`cost.authz.v1`): rules, failure table, sequence per transport, test vectors | Contract |
| [nats.md](nats.md) | The NATS transport: subject, stream, consumer, accounts, callout, cluster sizing, exposure | Decided |
| [api.md](api.md) | The generated reference of the protobuf messages | Generated |
| [v1-message-format.md](v1-message-format.md) | Protocol v1: windowed report, unary gRPC `Report`, NATS message ID, agent and collector behaviour | Implemented |

Background research: [agent-collector-transport.md](../research/agent-collector-transport.md).

## Decisions

| # | Decision | Reason |
|---|---|---|
| 1 | v1 sends only Pod and Node. | Pod and Node tell what runs where, and when. |
| 2 | v1 sends requests, limits, capacity and allocatable. It sends no usage. | The agent measures no resource use yet. The cost model v1 does not use the requests ([cost-model.md](cost-model.md)). |
| 3 | Pod record: `uid`, `namespace`, `name`, `labels`, `node_name`, `phase`, `created_at`, `started_at`, `deleted_at`. | The minimum to know what runs where, and when |
| 4 | Node record: `uid`, `name`, `labels`, `provider_id`, `created_at`, `deleted_at`. | Labels and `providerID` contain the instance type, region, zone, spot flag, node pool and instance ID. |
| 5 | Pod labels: all, except a drop list of controller hashes and IDs. | The drop list has no allocation value. |
| 6 | Node labels: all. | The collector reads the price keys from them. |
| 7 | No annotations on Pod or Node. | Size, frequent changes, sensitive data and low value. An allow-list can come later. |
| 8 | The agent sends a record only when the record changes (hash per `uid`). | Node heartbeats and Pod status noise cause no send. |
| 9 | Time fields come from the Kubernetes object. | A late record must not change the time range. |
| 10 | The Pod record links to its Node by `node_name` only. The collector joins by `node_name` and time. | One send for each change. A Node change does not rewrite the Pods. |
| 11 | The collector caps the Pod end at the Node end. The agent does not generate Pod records. | A Pod cannot run longer than its Node. Kubernetes deletes the orphan Pods. |

[cost-agent-data.md](cost-agent-data.md) explains each decision.

## Transport

Decided: the agent sends each report chunk with **one unary gRPC call** to the collector, or publishes to **NATS JetStream** in the collector (mode `remote-nats`). See [the transport design](../superpowers/specs/2026-12-01-agent-collector-transport-design.md).

| Topic | Decision |
|---|---|
| Transport | Unary gRPC call (`cost.v1.IngestService/Report`), plaintext h2c behind an ingress or gateway that ends TLS. |
| Encoding | Protobuf. The schema is in `proto/cost/v1`. [api.md](api.md) is generated from it. |
| Authentication | Signed JWT, checked against a public JWK set ([auth.md](auth.md)). `authorization: Bearer <jwt>` on `tcp` listeners. No auth on `unix` listeners by default. |
| Identity | Tenant ID from the token. Cluster ID and cluster name from the fields `cluster_id` and `cluster_name` of `ReportRequest`. |
| Broker | NATS JetStream, embedded in the collector. Subject `cost.agent.v1.data.<tenant_id>`, stream `COST_INGEST`. Token check through the NATS auth callout. |

[grpc.md](grpc.md) has the listener syntax, the metadata, `grpcurl` examples and the exposure options.
[nats.md](nats.md) has the subject, the stream, the accounts, the cluster sizing and the exposure options.

## Open decisions

| Point | Question |
|---|---|
| Token rotation | The agent reads the token file once. A live reload is not decided. |

Closed: the transport (unary gRPC call or NATS JetStream), the encoding (protobuf), the authentication (signed JWT, with the Unix socket without a token) and the storage (ClickHouse, see [v1-message-format.md](v1-message-format.md)).
