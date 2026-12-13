# Architecture

This page explains how the parts of cost-collector work together: what runs where, how the data moves, and how each request is authenticated.

> The project is under active development. The protocol, the APIs and the chart values can change until version 1.0.

## Components

| Part | Runs | Job |
|---|---|---|
| **cost-agent** | In each Kubernetes cluster that you want to measure | Watches Nodes, Pods and Namespaces with read-only access. Keeps a ledger of what ran where. Sends one report at the end of each window (default 15 minutes). |
| **cost-collector** | Centrally, once for all clusters | Receives the reports, stores them in ClickHouse, loads EC2 prices, computes the node cost and serves the HTTP APIs. |
| **Embedded NATS** | Inside each cost-collector pod | Runs the job schedules (stream `COST_JOBS`). In mode `remote-nats` it also receives the agent reports (stream `COST_INGEST`). |
| **ClickHouse** | Your own ClickHouse server | Stores the reports, the prices and the node cost. Optional: without it, the collector only validates and logs the reports. |
| **Identity provider** | Your own service | Issues the tokens. In auth mode `jwt` it publishes a JWK set. In auth mode `custom` it is the authorizer. |
| **Grafana and other clients** | Anywhere | Read the cost data from the analytics API. |

## The big picture

```mermaid
flowchart LR
    subgraph C1["Customer cluster (one per cluster)"]
        K1[Kubernetes API] -->|watch Nodes, Pods, Namespaces| A1[cost-agent]
    end

    subgraph CC["Central cluster"]
        subgraph P["cost-collector pod (1..n)"]
            ING[Ingest: gRPC or NATS]
            JOBS[Job runner]
            API[HTTP APIs]
            N[(Embedded NATS<br/>JetStream)]
        end
        CH[(ClickHouse)]
    end

    IDP[Identity provider<br/>JWK set or authorizer]
    AWS[AWS EC2 API and<br/>AWS Price List]
    G[Grafana / services / UI]

    A1 -->|report every window<br/>bearer token| ING
    ING --> N
    N --> CH
    JOBS --> N
    JOBS -->|spot and on-demand prices| AWS
    JOBS -->|prices, node cost| CH
    API -->|allocation queries| CH
    G -->|bearer token| API
    ING -. verify token .-> IDP
    API -. verify token .-> IDP
```

## Data flow

1. **Watch.** cost-agent watches Nodes, Pods and Namespaces. Cache transforms drop the fields that it does not need, so the memory stays small. It logs one record for each change that is relevant for cost, for example a Pod that starts on a Node.
2. **Ledger.** The agent keeps each object in a ledger with its labels, requests, limits and run time in the window.
3. **Report.** At the end of each window (`--report-window`, default `15m`) the agent builds one report. It splits the report into chunks of at most 1,000 Pods. Each chunk has the tenant ID, the cluster ID (the UID of the `kube-system` namespace) and the cluster name.
4. **Send.** The agent sends each chunk with one transport:
   - **gRPC:** one unary `IngestService/Report` call for each chunk. The response is the acknowledgement.
   - **NATS:** one JetStream publish to the subject `cost.agent.v1.data.<tenant>`. The JetStream acknowledgement is the acknowledgement. The report ID is the message ID, so a resend is not stored twice.
   The agent keeps up to 96 reports in memory. It sends them again with a backoff from 1 second up to 5 minutes, so a collector outage loses no data.
5. **Store.** The collector validates each chunk and writes it to ClickHouse (`pod_usage`, `node_usage`, `namespace_info`, `report_log`). The insert is deduplicated by `<tenant>/<report ID>`.
6. **Price.** Scheduled jobs load EC2 spot prices (EC2 API) and on-demand list prices (public AWS Price List). The node cost job writes one row for each node and window to `node_cost`.
7. **Read.** The analytics API splits the node cost between the Pods by run time when a client asks. Grafana reads it through the Infinity data source.

The report format is in [protocol/v1-message-format.md](protocol/v1-message-format.md). The cost model is in [protocol/cost-model.md](protocol/cost-model.md).

## Deployment modes

The Helm value `mode` selects how the agent reaches the collector.

```mermaid
flowchart TB
    subgraph L["local-grpc (default): one cluster, one pod"]
        LA[cost-agent container] -->|Unix socket, no auth| LC[cost-collector container]
    end

    subgraph R["remote-grpc: many clusters, gRPC"]
        RA1[cost-agent<br/>cluster A] -->|gRPC + token| RC[cost-collector<br/>StatefulSet]
        RA2[cost-agent<br/>cluster B] -->|gRPC + token| RC
    end

    subgraph RN["remote-nats: many clusters, NATS"]
        NA1[cost-agent<br/>cluster A] -->|NATS or WebSocket + token| NC[cost-collector StatefulSet<br/>3 NATS nodes]
        NA2[cost-agent<br/>cluster B] -->|NATS or WebSocket + token| NC
    end
```

| Mode | Use it when | Transport | Auth |
|---|---|---|---|
| `local-grpc` | You measure one cluster and run everything in it | gRPC over a Unix socket in one pod | None: the socket is local to the pod |
| `remote-grpc` | Many clusters send to one central collector | gRPC (h2c behind your Ingress or Gateway) | Bearer token in each call |
| `remote-nats` | Many clusters, and you want a durable queue in the middle | NATS or NATS over WebSocket | Bearer token in the NATS connect, checked by the auth callout |

All modes run the embedded NATS server for the job schedules. The StatefulSet modes give each pod a volume and join the pods into one NATS cluster when `collector.replicaCount` is greater than 1. All rules and values are in [configuration.md](configuration.md#deployment-modes).

## Authentication and authorization

The collector has three entry points, and each one has its own token verifier:

| Verifier | Entry point | Used by | Default role (mode `jwt`) | Flags |
|---|---|---|---|---|
| ingest | gRPC `IngestService` and the NATS login | cost-agent | `cost-agent` | `--auth-ingest-*` |
| analytics | `/api/v1/analytics/` | Grafana, services | `cost-reader` | `--auth-analytics-api-*` |
| data | `/api/v1/data/` | a web UI | `cost-user` | `--auth-data-api-*` |

Each verifier has a mode: `jwt` (default) or `custom`. You can mix the modes, for example `jwt` for the analytics API and `custom` for ingest. Two enabled verifiers must not accept the same tokens. The collector refuses to start when two verifiers have the same key source, issuer, audience and required role.

Every verifier gives the same result: a principal with the tenant IDs of the token. The collector uses only these tenants. An agent can write only to its own tenant, and a client can read only its own tenants.

### Mode `jwt`: the collector checks the token

The identity provider signs a JWT with its private key and publishes the public keys as a JWK set. The collector reads the JWK set from a file or an HTTPS URL and reloads it. For each request it checks:

- the signature, `alg` and `kid`;
- `exp`, `nbf` and `iat`;
- `iss` and `aud`, when you set them;
- the tenant claim (default `tenant_id`) and the role claim (default `role`).

This mode needs no network call per request. Revocation works only through short token lifetimes or key rotation. Details: [protocol/auth.md](protocol/auth.md).

For development, `cost-collector jwks generate` makes a key pair and `cost-collector token sign` signs a token.

### Mode `custom`: an external authorizer decides

In mode `custom`, the collector does not read the token. It sends the token to your authorizer, a small gRPC service that implements `cost.authz.v1.AuthorizerService/Authorize`. The authorizer can accept any token format, for example opaque API keys from a database, and can revoke a key at once.

```mermaid
sequenceDiagram
    autonumber
    participant A as cost-agent or client
    participant C as cost-collector
    participant Z as Your authorizer
    A->>C: request with bearer token
    alt answer in cache
        C->>C: reuse the cached answer
    else no answer in cache
        C->>Z: Authorize(token, api, transport)<br/>metadata: authorization: Bearer shared-secret
        Z-->>C: ALLOW or DENY, tenant_ids, token_id, expires_at, cache_ttl
    end
    alt ALLOW
        C-->>A: request accepted for tenant_ids
    else DENY
        C-->>A: 401 / Unauthenticated / login rejected
    else authorizer error or timeout
        C-->>A: 503 / Unavailable / login rejected (fail closed)
    end
```

The contract in short:

- **One call, one decision.** The request has the token, the API (`API_INGEST`, `API_ANALYTICS`, `API_DATA`) and the transport (`TRANSPORT_GRPC`, `TRANSPORT_NATS`, `TRANSPORT_HTTP`).
- **Shared secret.** The collector proves itself to the authorizer with `authorization: Bearer <secret>` in the gRPC metadata (`--authorizer-token-file`). The collector reads the file again when it changes, so a rotation needs no restart.
- **Deny is an answer; an error is not.** A gRPC error, a timeout or a bad shared secret means "cannot decide". The collector then rejects the request. It never allows a request without an `ALLOW`.
- **Cache.** The collector reuses an answer for `cache_ttl`, capped by `--authorizer-max-cache-ttl`, and never after `expires_at`.
- **Checks in the collector.** An `ALLOW` without tenants, or an ingest `ALLOW` with more than one tenant, becomes a deny.
- **No personal data.** The response has no user identity. `token_id` identifies the token in the logs, not a person. The collector never logs the token or the shared secret.

The full contract, the failure table and the test vectors are in [protocol/authorizer.md](protocol/authorizer.md). The schema is [`proto/cost/authz/v1/authorizer.proto`](../proto/cost/authz/v1/authorizer.proto). `test/e2e/authorizer` is a small fake authorizer that you can use as a starting point.

### NATS: the auth callout

In mode `remote-nats`, the agent connects to the embedded NATS server with its token. NATS does not check the token itself. It asks the collector through the [auth callout](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/auth_callout):

```mermaid
sequenceDiagram
    participant A as cost-agent
    participant N as Embedded NATS
    participant C as Collector callout
    participant V as Ingest verifier<br/>(jwt or custom)
    A->>N: CONNECT with token
    N->>C: auth callout request
    C->>V: verify token
    V-->>C: principal with one tenant
    C-->>N: user JWT signed with the issuer seed:<br/>publish to cost.agent.v1.data.{tenant},<br/>subscribe to its _INBOX.{tenant} subjects
    N-->>A: connected
```

The user JWT limits the agent to the subject of its own tenant. It can subscribe only to its own inbox, where the JetStream acknowledgements arrive. An agent cannot publish data for another tenant, and it cannot read other subjects. The user JWT expires at the latest when the token expires. All collector pods sign with the same issuer seed (`collector.nats.issuerSeed`).

## Code map

| Path | Content |
|---|---|
| `cmd/cost-agent`, `internal/agent` | Agent: reconcilers, ledger, reporter, senders |
| `cmd/cost-collector`, `internal/collector` | Collector: ingest, NATS server and callout, job runner, pricing, costs, HTTP APIs, storage |
| `internal/auth` | JWT verifier (JWK set from a file or URL) |
| `internal/authz` | Client of the external authorizer (mode `custom`), with cache |
| `proto/cost/v1`, `proto/cost/authz/v1` | Protocol buffers of the ingest API and the authorizer contract |
| `charts/cost-collector` | Helm chart for both apps |
| `deploy/grafana` | Grafana dashboards and their provisioning script |
| `test/e2e` | End-to-end tests in kind |
