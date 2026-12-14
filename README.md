# cost-collector

**Kubernetes cost inventory and allocation.** cost-collector shows what each workload in your Kubernetes clusters costs. It records what ran where, prices the nodes, and splits the node cost between the pods.

[![Unit Tests](https://github.com/lablabs/cost-collector/actions/workflows/test.yml/badge.svg)](https://github.com/lablabs/cost-collector/actions/workflows/test.yml)
[![Lint](https://github.com/lablabs/cost-collector/actions/workflows/lint.yml/badge.svg)](https://github.com/lablabs/cost-collector/actions/workflows/lint.yml)
[![E2E Tests](https://github.com/lablabs/cost-collector/actions/workflows/test-e2e.yml/badge.svg)](https://github.com/lablabs/cost-collector/actions/workflows/test-e2e.yml)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

> [!WARNING]
> **This project is under active development.** It works and runs in production clusters, but it is not 1.0 yet. The protocol, the HTTP APIs, the Helm values and the command-line flags can change between minor versions. Read the release notes before you upgrade. More features will come, for example more cloud providers, storage and network cost, and more API endpoints.

## Contents

- [Why cost-collector](#why-cost-collector)
- [How it works](#how-it-works)
- [Features](#features)
- [Deploy](#deploy)
  - [Option 1: local-grpc, one cluster](#option-1-local-grpc-one-cluster)
  - [Option 2: remote-grpc, many clusters over gRPC](#option-2-remote-grpc-many-clusters-over-grpc)
  - [Option 3: remote-nats, many clusters over NATS](#option-3-remote-nats-many-clusters-over-nats)
  - [Storage and prices](#storage-and-prices)
- [Security](#security)
  - [Option A: mode jwt](#option-a-mode-jwt)
  - [Option B: mode custom, your own authorizer](#option-b-mode-custom-your-own-authorizer)
  - [NATS login](#nats-login)
- [Development](#development)
- [Release](#release)
- [Reference](#reference)
- [Contributing](#contributing)
- [License](#license)

## Why cost-collector

A cloud bill tells you what your nodes cost. It does not tell you which team, namespace or application used them. Kubernetes makes this harder: pods move between nodes, nodes come and go, and spot prices change every hour.

cost-collector closes this gap. A small agent in each cluster records every change that matters for cost. A central collector keeps the history, adds the real EC2 prices, and answers questions like *"what did namespace `shop` cost last week, by node pool?"*. You keep the data in your own ClickHouse, and you can show it in Grafana or use it in your own tools.

## How it works

The project has two applications and one Helm chart:

| Part | Runs | Job |
|---|---|---|
| **cost-agent** | In each Kubernetes cluster that you want to measure | Watches Nodes, Pods and Namespaces with read-only access. Keeps a ledger of what ran where. Sends one report at the end of each window (default 15 minutes). |
| **cost-collector** | Centrally, once for all clusters | Receives the reports, stores them in ClickHouse, loads EC2 prices, computes the node cost and serves the HTTP APIs. |
| **Embedded NATS** | Inside each cost-collector pod | Runs the job schedules (stream `COST_JOBS`). In mode `remote-nats` it also receives the agent reports (stream `COST_INGEST`). |
| **ClickHouse** | Your own ClickHouse server | Stores the reports, the prices and the node cost. Optional: without it, the collector only validates and logs the reports. |
| **Identity provider** | Your own service | Issues the tokens. In auth mode `jwt` it publishes a JWK set. In auth mode `custom` it is your authorizer. |
| **Grafana and other clients** | Anywhere | Read the cost data from the analytics API. |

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

The data moves in this order:

1. **Watch.** cost-agent watches Nodes, Pods and Namespaces. Cache transforms drop the fields that it does not need, so the memory stays small.
2. **Ledger.** The agent keeps each object in a ledger with its labels, requests, limits and run time in the window.
3. **Report.** At the end of each window (`--report-window`, default `15m`) the agent builds one report. It splits the report into chunks of at most 1,000 Pods. Each chunk has the tenant ID, the cluster ID (the UID of the `kube-system` namespace) and the cluster name.
4. **Send.** The agent sends each chunk over gRPC (one `IngestService/Report` call) or NATS (one JetStream publish to `cost.agent.v1.data.<tenant>`). It keeps up to 96 reports in memory and retries with a backoff from 1 second up to 5 minutes, so a collector outage loses no data.
5. **Store.** The collector validates each chunk and writes it to ClickHouse. The insert is deduplicated by `<tenant>/<report ID>`, so a resend is not stored twice.
6. **Price.** Scheduled jobs load EC2 spot prices and on-demand list prices. The node cost job writes one row for each node and window.
7. **Read.** The analytics API splits the node cost between the Pods by run time when a client asks. Grafana reads it through the Infinity data source.

The report format is in [docs/protocol/v1-message-format.md](docs/protocol/v1-message-format.md). The cost model is in [docs/protocol/cost-model.md](docs/protocol/cost-model.md).

## Features

- **Lightweight agent.** Read-only access, small memory through cache transforms, no data store in the customer cluster.
- **Three deployment modes.** Everything in one pod, many clusters over gRPC, or many clusters over NATS with a durable queue. See [Deploy](#deploy).
- **Multi-tenant.** Each agent writes only to its own tenant. Each client reads only its own tenants.
- **Pluggable security.** Verify JWTs against a JWK set, or plug in your own authorizer service over gRPC. See [Security](#security).
- **Real prices.** Scheduled jobs load EC2 spot prices and on-demand list prices. A node cost job computes the cost of each node in each window.
- **Cost allocation API.** Split the node cost between the pods by run time. Group by namespace, label, node pool and more. Output in long or wide format.
- **Grafana dashboards.** Ready-made dashboards that read the analytics API through the Infinity data source.
- **Highly available.** The collector runs as a StatefulSet with an embedded NATS cluster. Scheduled jobs run once per cluster, even with many collector pods.

## Deploy

One Helm chart installs both apps. The value `mode` selects how the agent reaches the collector. Pick one of three options:

| | Option 1: `local-grpc` (default) | Option 2: `remote-grpc` | Option 3: `remote-nats` |
|---|---|---|---|
| **Use it when** | You measure one cluster and run everything in it | Many clusters send to one central collector | Many clusters, and you want a durable queue in the middle |
| **Installs** | One Deployment, one pod with two containers | One agent per cluster, one collector StatefulSet | One agent per cluster, one collector StatefulSet with a NATS cluster |
| **Transport** | gRPC over a Unix socket in the pod | gRPC (h2c behind your Ingress or Gateway) | NATS or NATS over WebSocket |
| **Security** | None: the socket is local to the pod | Bearer token in each call | Bearer token in the NATS connect, checked by the auth callout |
| **Collector exposes** | Nothing outside the pod | Port `grpc` | Ports `client` and `websocket` |

```mermaid
flowchart TB
    subgraph L["Option 1: local-grpc"]
        LA[cost-agent container] -->|Unix socket, no auth| LC[cost-collector container]
    end

    subgraph R["Option 2: remote-grpc"]
        RA1[cost-agent<br/>cluster A] -->|gRPC + token| RC[cost-collector<br/>StatefulSet]
        RA2[cost-agent<br/>cluster B] -->|gRPC + token| RC
    end

    subgraph RN["Option 3: remote-nats"]
        NA1[cost-agent<br/>cluster A] -->|NATS or WebSocket + token| NC[cost-collector StatefulSet<br/>3 NATS nodes]
        NA2[cost-agent<br/>cluster B] -->|NATS or WebSocket + token| NC
    end
```

In options 2 and 3 you install the chart twice: once with `agent.enabled=false` for the collector, and once with `collector.enabled=false` in each cluster for the agent. Every mode runs the embedded NATS server for the job schedules.

The chart is at `oci://ghcr.io/lablabs/charts/cost-collector`. The images are `ghcr.io/lablabs/cost-agent` and `ghcr.io/lablabs/cost-collector`.

### Option 1: local-grpc, one cluster

Install both components in one pod in your current cluster. There is no auth and no storage. This is the fastest way to see the data:

```bash
helm install cost-collector oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-collector --create-namespace
```

Watch the agent records:

```bash
kubectl -n cost-collector logs -f -l app.kubernetes.io/component=local -c cost-agent
```

Each record is one JSON log line:

```json
{"level":"info","logger":"records","msg":"pod record","change":"updated","changed":["phase","started_at"],"namespace":"shop","name":"api-5d8f-x2k9q","node_name":"worker-1","phase":"Running"}
```

Watch the reports arrive in the collector:

```bash
kubectl -n cost-collector logs -f -l app.kubernetes.io/component=local -c cost-collector | grep '"received"'
```

To keep the data, add [storage and prices](#storage-and-prices). To try it without a cluster of your own, run `mise run deploy`. It creates a local kind cluster, builds both images and installs the chart.

### Option 2: remote-grpc, many clusters over gRPC

**1. Install the collector** in the central cluster. Set up [security](#security) first: the example uses mode `jwt` with the JWK set of your identity provider.

```bash
helm install cost-collector oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-collector --create-namespace \
  --set mode=remote-grpc \
  --set agent.enabled=false \
  --set collector.ingest.auth.jwks.url=https://issuer.example.com/.well-known/jwks.json \
  --set collector.grpc.ingress.enabled=true \
  --set 'collector.grpc.ingress.hosts[0]=cost.example.com'
```

The gRPC port speaks h2c. Most Ingress controllers need an annotation for gRPC backends. You can use a Gateway API `GRPCRoute` instead (`collector.grpc.grpcRoute.*`). For more than one collector pod, also set the issuer seed (see option 3, step 1): the NATS route password comes from it.

**2. Install an agent** in each cluster:

```bash
kubectl create namespace cost-agent
kubectl -n cost-agent create secret generic cost-agent-token --from-literal=token="<agent token>"

helm install cost-agent oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-agent \
  --set mode=remote-grpc \
  --set collector.enabled=false \
  --set agent.transport.collectorEndpoint=dns:///cost.example.com:443 \
  --set agent.transport.tls=true \
  --set agent.tenantId=acme \
  --set agent.clusterName=prod-eu \
  --set agent.token.existingSecret=cost-agent-token
```

`agent.tenantId` must be the tenant of the token. The agent does not read the token; only the collector checks it.

### Option 3: remote-nats, many clusters over NATS

Use this option for production with many clusters. JetStream keeps the reports in a replicated stream, so a collector restart does not block the agents.

**1. Prepare the secrets** in the central cluster:

```bash
# NATS issuer seed: all collector pods sign the agent logins with it.
kubectl -n cost-collector create secret generic cost-collector-issuer \
  --from-literal=seed="$(cost-collector dev-issuer-seed)"
```

**2. Install the collector:**

```bash
helm install cost-collector oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-collector --create-namespace \
  --set mode=remote-nats \
  --set agent.enabled=false \
  --set collector.replicaCount=3 \
  --set collector.nats.issuerSeed.existingSecret=cost-collector-issuer \
  --set collector.ingest.auth.jwks.url=https://issuer.example.com/.well-known/jwks.json
```

Expose the NATS WebSocket port to the agents with `collector.nats.websocket.ingress.*` or your own load balancer. End TLS at the Ingress, so the agents use `wss://`.

**3. Install an agent** in each cluster:

```bash
kubectl create namespace cost-agent
kubectl -n cost-agent create secret generic cost-agent-token --from-literal=token="<agent token>"

helm install cost-agent oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-agent \
  --set mode=remote-nats \
  --set collector.enabled=false \
  --set agent.transport.natsUrl=wss://nats.example.com:443 \
  --set agent.tenantId=acme \
  --set agent.clusterName=prod-eu \
  --set agent.token.existingSecret=cost-agent-token
```

<details>
<summary><b>Chart rules for each mode</b></summary>

- In `local-grpc`, both components must be enabled. The chart fails otherwise.
- In `local-grpc`, the pod uses the agent ServiceAccount. Pod-level settings (security context, `nodeSelector`, `tolerations`, `affinity`) come from the `collector` values. `collector.service.port`, `agent.health.port` and `agent.metrics.port` must differ.
- Every mode runs the embedded NATS server for the jobs (stream `COST_JOBS`). The collector needs a writable `/data/nats`. The chart gives it an `emptyDir` in `local-grpc` and a PVC (`collector.nats.persistence`) in the StatefulSet modes.
- In `remote-grpc`, an enabled agent needs `agent.transport.collectorEndpoint` and a token (`agent.token.value` or `agent.token.existingSecret`). The chart mounts the token at `/var/run/cost-agent/token`.
- In `remote-grpc` and `remote-nats`, an enabled agent needs `agent.tenantId` (the tenant of the token) and `agent.clusterName`. The chart fails without them.
- In `remote-nats`, an enabled agent needs `agent.transport.natsUrl` and a token. The URL must use `nats://`, `ws://` or `wss://` and must not contain user info. A `wss://` URL enables TLS. The embedded NATS server has no `tls://` listener, so the chart rejects a `tls://` URL. `agent.transport.tls` is not used.
- In `remote-grpc` and `remote-nats`, an enabled collector in mode `jwt` needs exactly one public JWK set source: `collector.ingest.auth.jwks.value`, `collector.ingest.auth.jwks.existingSecret`, `collector.ingest.auth.jwks.existingConfigMap` or `collector.ingest.auth.jwks.url`. The chart fails without one. The JWK set file mounts at `/var/run/cost-collector/jwks/<key>`. `local-grpc` has no auth and ignores `collector.ingest.auth`.
- In `remote-nats`, an enabled collector needs the callout issuer seed (`collector.nats.issuerSeed.value` or `collector.nats.issuerSeed.existingSecret`). All pods use the same seed.
- In `remote-grpc`, a collector with `collector.replicaCount` greater than 1 needs the issuer seed too: the route password comes from the seed. The pods then form one NATS cluster for the jobs.
- In `remote-grpc` and `remote-nats`, the chart computes one `--nats-routes` for each pod from `collector.replicaCount` and the headless Service. With one pod, the chart sets no routes. `collector.nats.streamReplicas` must be 1, 3 or 5 and not larger than `collector.replicaCount`. Use an odd `collector.replicaCount`.
- In `remote-nats`, rotating the issuer seed needs a short outage. The route password comes from the seed, so a rolling update stalls. Restart all collector pods at the same time: scale the StatefulSet to 0 and back, or delete all collector pods. The `checksum/issuer-seed` annotation tracks only `issuerSeed.value`, not the content of `existingSecret`. See [docs/protocol/nats.md](docs/protocol/nats.md#rotate-the-issuer-seed).
- In `remote-grpc` and `remote-nats`, a change of `collector.replicaCount` from 1 to 3 or 5 is not an in-place migration: the standalone JetStream store becomes a clustered store. Plan for the loss of unconsumed messages. The collector applies a new stream replica count at start.
- In `remote-grpc` and `remote-nats`, an even `collector.replicaCount` works, but it gives no extra fault tolerance. The install notes print a warning.
- The collector HTTP server has a Service in every mode and an optional Ingress (`collector.http.ingress`).
- `charts/cost-collector/ci/` has one values file for each install. `mise run helm:template` renders each file into `build/helm/<name>.yaml`. `mise run helm:check` renders good and bad values and checks the output and the render errors.

</details>

### Storage and prices

Without ClickHouse, the collector only validates and logs the reports. Add storage, prices and the APIs when you need them.

**ClickHouse.** Set `collector.clickhouse.url` (for example `clickhouses://clickhouse.example.com:9440`). The collector then stores each report in `pod_usage`, `node_usage`, `namespace_info` and `report_log`. Use two ClickHouse users, each in its own Secret with `username` and `password`:

| User | Grants | Helm value | Used by |
|---|---|---|---|
| DDL user | `CREATE DATABASE`, `CREATE TABLE`, `ALTER`, `DROP TABLE`, `INSERT`, `SELECT` on `<db>.*`, and `SELECT` on `system.tables` | `collector.clickhouse.migrate.existingSecret` | init container `migrate` |
| Serve user | `INSERT`, `SELECT` on `<db>.*` | `collector.clickhouse.existingSecret` | container `cost-collector` |

The chart can also load both users from AWS Secrets Manager with External Secrets (`collector.clickhouse.externalSecret.*`).

The chart runs `cost-collector migrate up` as the init container `migrate` before each collector pod starts. A table lock makes sure that only one pod applies the migrations. A pod that starts while ClickHouse is down waits in its init container until ClickHouse is back. To remove this coupling, set `collector.clickhouse.migrate.enabled=false` and run `cost-collector migrate up` yourself before each release. A release makes only additive schema changes, so old pods can still write during a rolling update.

**EC2 prices.** Set `collector.pricing.enabled=true` and `collector.pricing.regions`. Two jobs then load prices into ClickHouse:

- `spot-prices` loads the spot price history of each region from the EC2 API.
- `ondemand-prices` loads the on-demand list prices from the public AWS Price List. It needs no AWS credentials.

The spot job uses the default AWS SDK credential chain, for example IRSA or EKS Pod Identity. Give the role this policy, and put the IRSA annotation on `collector.serviceAccount.annotations` (in `local-grpc`: `agent.serviceAccount.annotations`):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["ec2:DescribeSpotPriceHistory", "ec2:DescribeAvailabilityZones"],
      "Resource": "*"
    }
  ]
}
```

An account sees spot prices only for the AZ IDs that it can use. A node in an AZ ID that the account cannot see gets no spot price. After each run, the spot job logs the AZ IDs that it sees (`spot AZ coverage`). A failed job does not stop the collector; the runner tries again later.

**Node cost.** With ClickHouse, the node cost job runs on its own (`collector.cost.schedule`). It writes one row for each node and 15-minute window to `node_cost`.

**APIs and Grafana.** Turn on the analytics API (`collector.analyticsApi.*`) for Grafana and services, and the data API (`collector.dataApi.*`) for a UI. Both need [security](#security). The Grafana dashboards and their setup are in [deploy/grafana](deploy/grafana/README.md). The endpoints are in [docs/protocol/http-apis.md](docs/protocol/http-apis.md).

## Security

Every remote entry point needs a bearer token. The collector has one verifier for each entry point:

| Verifier | Entry point | Used by | Default role (mode `jwt`) | Helm values |
|---|---|---|---|---|
| ingest | gRPC `IngestService` and the NATS login | cost-agent | `cost-agent` | `collector.ingest.auth.*` |
| analytics | `/api/v1/analytics/` | Grafana, services | `cost-reader` | `collector.analyticsApi.auth.*` |
| data | `/api/v1/data/` | a web UI | `cost-user` | `collector.dataApi.auth.*` |

Each verifier has one of two modes:

| Mode | Who checks the token | Use it when |
|---|---|---|
| `jwt` (default) | The collector, with the public JWK set of your identity provider | Your identity provider issues signed JWTs |
| `custom` | Your own authorizer service, called over gRPC | You use opaque API keys, need instant revocation, or have your own policy |

Rules for all modes:

- You can mix the modes, for example `jwt` for the analytics API and `custom` for ingest.
- Every verifier gives the same result: the tenant IDs of the token. The collector uses only these tenants. An agent can write only to its own tenant, and a client can read only its own tenants.
- Two enabled verifiers must not accept the same tokens. The collector refuses to start when two verifiers have the same key source, issuer, audience and required role. Give each API its own role or audience.
- The collector never logs a token or a shared secret.

### Option A: mode jwt

Your identity provider signs a JWT with its private key and publishes the public keys as a JWK set. The collector reads the JWK set from a file or an HTTPS URL and reloads it. For each request it checks:

- the signature, `alg` and `kid`;
- `exp`, `nbf` and `iat`;
- `iss` and `aud`, when you set them;
- the tenant claim (default `tenant_id`) and the role claim (default `role`).

A token for an agent has these claims:

```json
{
  "iss": "https://issuer.example.com",
  "aud": "cost-collector",
  "exp": 1798761600,
  "tenant_id": "acme",
  "role": "cost-agent"
}
```

Set the verifiers in your values file:

```yaml
collector:
  ingest:
    auth:
      mode: jwt
      jwks:
        url: https://issuer.example.com/.well-known/jwks.json
      issuer: https://issuer.example.com
      audience: cost-collector
      requiredRole: cost-agent
  analyticsApi:
    enabled: true
    auth:
      mode: jwt
      jwks:
        url: https://issuer.example.com/.well-known/jwks.json
      issuer: https://issuer.example.com
      audience: cost-collector
      requiredRole: cost-reader
```

Instead of a URL, the JWK set can come from `jwks.value`, `jwks.existingSecret` or `jwks.existingConfigMap`. This mode needs no network call per request. Revocation works only through short token lifetimes or key rotation. Details: [docs/protocol/auth.md](docs/protocol/auth.md).

For development, the collector can make its own keys and tokens:

```bash
cost-collector jwks generate --private-out private.jwks.json --public-out public.jwks.json
cost-collector token sign --jwks private.jwks.json --tenant-id acme
```

Then install the public set with `--set-file collector.ingest.auth.jwks.value=public.jwks.json`. Never use these commands for production keys.

### Option B: mode custom, your own authorizer

In mode `custom`, the collector does not read the token. It sends the token to your authorizer: a small gRPC service that implements `cost.authz.v1.AuthorizerService/Authorize`. The authorizer can accept any token format, for example opaque API keys from a database, and it can revoke a key at once.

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

Set the verifiers and the authorizer in your values file:

```yaml
collector:
  ingest:
    auth:
      mode: custom
  analyticsApi:
    enabled: true
    auth:
      mode: custom
  authorizer:
    address: dns:///authz.auth.svc:50051
    tokenSecret:
      name: cost-collector-authorizer   # key "token" holds the shared secret
    caSecret: authz-ca                  # or insecure: true inside the cluster
    maxCacheTtl: 5m
```

The contract in short:

- **One call, one decision.** The request has the token, the API (`API_INGEST`, `API_ANALYTICS`, `API_DATA`) and the transport (`TRANSPORT_GRPC`, `TRANSPORT_NATS`, `TRANSPORT_HTTP`).
- **Shared secret.** The collector proves itself to the authorizer with `authorization: Bearer <secret>` in the gRPC metadata. It reads the secret file again when it changes, so a rotation needs no restart.
- **Deny is an answer; an error is not.** A gRPC error, a timeout or a bad shared secret means "cannot decide". The collector then rejects the request. It never allows a request without an `ALLOW`.
- **Cache.** The collector reuses an answer for `cache_ttl`, capped by `maxCacheTtl`, and never after `expires_at`.
- **Checks in the collector.** An `ALLOW` without tenants, or an ingest `ALLOW` with more than one tenant, becomes a deny.
- **No personal data.** The response has no user identity. `token_id` identifies the token in the logs, not a person.

To write your own authorizer, start from the schema [`proto/cost/authz/v1/authorizer.proto`](proto/cost/authz/v1/authorizer.proto) and the small fake in [`test/e2e/authorizer`](test/e2e/authorizer/main.go). The full contract, the failure table and the test vectors are in [docs/protocol/authorizer.md](docs/protocol/authorizer.md).

### NATS login

In option 3 (`remote-nats`), the agent connects to the embedded NATS server with its token. NATS does not check the token itself. It asks the collector through the [auth callout](https://docs.nats.io/running-a-nats-service/configuration/securing_nats/auth_callout). The callout uses the ingest verifier, so both modes work.

```mermaid
sequenceDiagram
    participant A as cost-agent
    participant N as Embedded NATS
    participant C as Collector callout
    participant V as Ingest verifier<br/>(jwt or custom)
    A->>N: CONNECT with token
    N->>C: auth callout request
    C->>V: verify token
    V-->>C: one tenant
    C-->>N: user JWT signed with the issuer seed:<br/>publish to cost.agent.v1.data.{tenant},<br/>subscribe to its _INBOX.{tenant} subjects
    N-->>A: connected
```

The user JWT limits the agent to the subject of its own tenant. It can subscribe only to its own inbox, where the JetStream acknowledgements arrive. An agent cannot publish data for another tenant, and it cannot read other subjects. The user JWT expires at the latest when the token expires. All collector pods sign with the same issuer seed (`collector.nats.issuerSeed`). The details are in [docs/protocol/nats.md](docs/protocol/nats.md).

## Development

### Prerequisites

- [mise](https://mise.jdx.dev). It installs Go, golangci-lint, Helm, kubectl, kind, buf and the other tools at the pinned versions.
- Docker, for the images, the e2e tests and the ClickHouse tests. On macOS, [colima](https://github.com/abiosoft/colima) works well.

```bash
git clone https://github.com/lablabs/cost-collector.git
cd cost-collector
mise install
```

### Tasks

All tasks run through mise from the repository root. `mise tasks` lists them all. You can omit `run` for most tasks, for example `mise test`. Use `mise run generate`, because `mise generate` is a built-in mise command.

| Task | What it does |
|---|---|
| `mise run build` | Build `cost-agent` and `cost-collector` into `./build` |
| `mise run test` | Run the unit tests. No cluster and no Docker needed. |
| `mise run lint` | Run golangci-lint, helm lint, the chart render checks and buf lint |
| `mise run generate` | Generate the Go code and the API docs from the proto files, and the Swagger document |
| `mise run deploy` | Create a local kind cluster, build and load both images and install the chart |
| `mise run undeploy` | Remove the chart from the kind cluster |
| `mise run e2e:test` | Run the end-to-end tests in a new kind cluster. `SKIP_CLEANUP=true` keeps the cluster. |
| `mise run test:clickhouse` | Run the ClickHouse integration tests in a Docker container |
| `mise run image:build` | Build both images locally |
| `mise run helm:template` | Render the chart with each `charts/cost-collector/ci` values file into `build/helm/` |
| `mise run kind:down` | Delete the local kind cluster |

Run the agent on your machine against your current kubeconfig context:

```bash
mise run build
./build/cost-agent --leader-elect=false --zap-devel
```

### Workflow

1. Write a failing test first. The unit tests use the controller-runtime fake client and `httptest`, so they are fast.
2. Make the change.
3. Run `mise run lint` and `mise run test`.
4. When you change the chart, RBAC, the Dockerfile or the watched kinds, also run `mise run e2e:test`.
5. When you change a proto file, run `mise run generate` and commit the generated files. CI checks that they are current and that the change is not breaking.

New flags go into `charts/cost-collector/values.yaml`, the matching template and the tables in [Reference](#reference). [CLAUDE.md](CLAUDE.md) has the code conventions and the package map.

### Your own deploy scripts

Keep cluster-specific scripts, values and secrets out of git. The `.gitignore` excludes `deploy/local/`, `mise.local.toml` and `.envrc`. mise merges `mise.local.toml` with `mise.toml`, so you can add your own tasks there, for example:

```toml
# mise.local.toml (git-ignored)
[tasks."prod:deploy"]
description = "Install the collector in my cluster"
run = "deploy/local/deploy.sh"
```

## Release

A tag `vX.Y.Z` starts the [release workflow](.github/workflows/release.yml). It runs lint and the unit tests, then publishes:

| Artifact | Location |
|---|---|
| cost-agent image | `ghcr.io/lablabs/cost-agent:vX.Y.Z` (linux/amd64, linux/arm64) |
| cost-collector image | `ghcr.io/lablabs/cost-collector:vX.Y.Z` (linux/amd64, linux/arm64) |
| Helm chart | `oci://ghcr.io/lablabs/charts/cost-collector`, version `X.Y.Z` |
| Release notes | GitHub release with generated notes |

The chart version follows the tag, and its `appVersion` points to the images of the same release. The images have SBOM and build provenance attestations. A tag with a suffix, for example `v0.6.0-rc.1`, makes a pre-release.

[Renovate](.github/workflows/renovate.yml) keeps the Go modules, the tools in `mise.toml` and the GitHub Actions up to date. All actions are pinned by commit SHA.

## Reference

### Helm values

<details>
<summary><b>All Helm values</b></summary>

| Value | Default | Description |
|---|---|---|
| `mode` | `local-grpc` | Topology: `local-grpc`, `remote-grpc` or `remote-nats`. See [Deployment modes](#deploy). |
| `extraObjects` | `[]` | More Kubernetes objects to install with the release, for example an ExternalSecret. Each item is a map or a string. The chart renders each item with `tpl`. |
| `agent.enabled` | `true` | Deploy cost-agent. |
| `agent.leaderElection` | `true` | Enable leader election. |
| `agent.log.level` | `info` | `debug`, `info`, `error`, or an integer. |
| `agent.log.encoder` | `json` | `json` or `console`. |
| `agent.metrics.port` | `8082` | Prometheus metrics port of the agent. |
| `agent.tenantId` | `""` | Tenant ID of the agent (`--tenant-id`). Required in `remote-grpc` and `remote-nats`. Use the tenant of the agent token. |
| `agent.clusterName` | `""` | Display name of the cluster (`--cluster-name`), at most 128 characters. Required in `remote-grpc` and `remote-nats`. |
| `agent.readyFailureThreshold` | `5` | Number of failed sends in a row that make the agent readiness check `collector` fail (`--ready-failure-threshold`). At least 1. Only `remote-grpc` and `remote-nats` have this check. |
| `agent.podLabelExclude` | `null` | Glob patterns of the pod label keys that the agent does not send (`--pod-label-exclude`). `null` keeps the default list of the binary. A list replaces it. `[]` sends all labels. |
| `agent.transport.collectorEndpoint` | `""` | gRPC target of the collector (`remote-grpc`), for example `dns:///cost.example.com:443`. |
| `agent.transport.tls` | `false` | Use TLS for the collector connection (`remote-grpc`). In `remote-nats`, use a `wss://` `natsUrl`. |
| `agent.transport.natsUrl` | `""` | NATS URL of the collector (`remote-nats`): `nats://`, `ws://` or `wss://<host>:<port>`, without user info. For example `nats://cost-collector-collector-nats.cost:4222` or `wss://nats.example.com:443`. |
| `agent.transport.caSecret.name` | `""` | Secret with a CA bundle for the collector certificate. Needs `agent.transport.tls=true` (`remote-grpc`) or a `wss://` `natsUrl` (`remote-nats`). |
| `agent.transport.caSecret.key` | `ca.crt` | Key of the CA bundle in the Secret. |
| `agent.report.window` | `15m` | Length of one report window (`--report-window`). At least `1s`, whole seconds, and it must divide one hour exactly. Production: `5m`, `10m`, `15m`, `30m` or `60m`. |
| `agent.report.backfillWindows` | `1` | Number of complete windows that the agent reports at start (`--report-backfill-windows`), 0 to 8. |
| `agent.token.value` | `""` | Token for the collector (a JWT in mode `jwt`, an opaque token in mode `custom`) (`remote-grpc`, `remote-nats`). The chart creates a Secret from it. |
| `agent.token.existingSecret` | `""` | Existing Secret with the token. It replaces `agent.token.value`. |
| `agent.token.key` | `token` | Key of the token in the Secret. |
| `agent.hostAliases` | `[]` | Extra `/etc/hosts` entries of the agent pod (the local pod in `local-grpc`). Use it when DNS cannot resolve the collector host. |
| `collector.enabled` | `true` | Deploy cost-collector. |
| `collector.replicaCount` | `1` | Number of collector pods (`remote-grpc`, `remote-nats`). Each pod is one NATS node: use 1, 3 or 5. In `remote-grpc`, more than 1 needs the issuer seed. `local-grpc` always runs one pod and ignores `collector.replicaCount` and `agent.replicaCount`. |
| `collector.service.port` | `8080` | Port of the HTTP server. |
| `collector.log.level` | `info` | `debug`, `info`, `warn`, `error`. |
| `collector.clickhouse.url` | `""` | ClickHouse URL (`clickhouse://host:9000`, `clickhouses://host:9440`, `http://host:8123`, `https://host:8443`), without user info. Empty turns storage off and removes the init container. |
| `collector.clickhouse.database` | `k8s_cost` | Database of the tables. |
| `collector.clickhouse.username` | `""` | Plain user name of the serve user. When set, the chart passes `--clickhouse-username`, not the username file. |
| `collector.clickhouse.existingSecret` | `""` | Secret of the serve user (`INSERT`, `SELECT`). Mounted read-only at `/etc/cost-collector/clickhouse`. |
| `collector.clickhouse.usernameKey`, `passwordKey` | `username`, `password` | Keys of the user name and the password in the Secrets. |
| `collector.clickhouse.migrate.enabled` | `true` | Add the init container `migrate`. |
| `collector.clickhouse.migrate.existingSecret` | `""` | Secret of the DDL user. Empty means `collector.clickhouse.existingSecret`. Mounted only in the init container, at `/etc/cost-collector/clickhouse-migrate`. |
| `collector.clickhouse.migrate.username` | `""` | Plain user name of the DDL user. |
| `collector.clickhouse.externalSecret.enabled` | `false` | Load the users from AWS Secrets Manager with External Secrets. The chart creates one ExternalSecret for each user with the shared SecretStore (`collector.externalSecrets.*`). The target Secrets are `existingSecret` and `migrate.existingSecret`, else `<collector>-clickhouse` and `<collector>-clickhouse-migrate`. |
| `collector.clickhouse.externalSecret.secret` | `""` | Secrets Manager secret (name or ARN, JSON with `username` and `password`) of the serve user. Required. |
| `collector.clickhouse.externalSecret.migrateSecret` | `""` | Secrets Manager secret of the DDL user. Empty: the init container uses the serve user. |
| `collector.externalSecrets.region` | `""` | AWS region of the Secrets Manager secrets. Required when an ExternalSecret is in use. The chart renders one SecretStore `<collector>-aws-secrets` and its ServiceAccount for all ExternalSecrets (`collector.clickhouse.externalSecret`, `collector.authorizer.tokenSecret.externalSecret`), only when one of them is in use. |
| `collector.externalSecrets.refreshInterval` | `1h` | Refresh interval of the ExternalSecrets. |
| `collector.externalSecrets.serviceAccount.name` | `""` | ServiceAccount of the SecretStore. Empty: `<collector ServiceAccount>-esm`. |
| `collector.externalSecrets.serviceAccount.annotations` | `{}` | Put the IRSA role (`eks.amazonaws.com/role-arn`) here. The role must read all secrets. |
| `collector.http.ingress.*` | disabled | Optional Ingress for the HTTP server: `enabled`, `className`, `annotations`, `hosts`, `tls`. |
| `collector.grpc.port` | `9090` | Port of the gRPC listener with token auth (`remote-grpc`). |
| `collector.grpc.ingress.*` | disabled | Optional Ingress for the gRPC port (`remote-grpc`). Same keys as `collector.http.ingress`. Most controllers need an annotation for gRPC backends. For Traefik, set the Service annotation `traefik.ingress.kubernetes.io/service.serversscheme: h2c` in `collector.service.annotations`. This annotation applies to all ports of the collector Service, so an HTTP Ingress through Traefik on the same Service does not work. |
| `collector.grpc.grpcRoute.*` | disabled | Optional Gateway API `GRPCRoute` (`gateway.networking.k8s.io/v1`) for the gRPC port (`remote-grpc`): `enabled`, `parentRefs`, `hostnames`. |
| `collector.nats.clientPort` | `4222` | Port of the NATS client listener (`remote-nats`). |
| `collector.nats.clusterPort` | `6222` | Port of the NATS route listener (`remote-grpc`, `remote-nats`; only with more than one pod). |
| `collector.nats.monitorPort` | `8222` | Port of the NATS HTTP monitoring (`/varz`, `/jsz`) (`remote-nats`). |
| `collector.nats.clusterName` | `cost` | NATS cluster name (`remote-grpc`, `remote-nats`). |
| `collector.nats.streamReplicas` | `null` | Replicas of the ingest stream and the job stream (`remote-grpc`, `remote-nats`; `local-grpc` always uses 1): 1, 3 or 5, not larger than `collector.replicaCount`. `null` means 3 when `collector.replicaCount` is 3 or more, else 1. |
| `collector.nats.terminationGracePeriodSeconds` | `30` | Pod termination grace period of the StatefulSet (`remote-grpc`, `remote-nats`). Keep it greater than `--shutdown-timeout`. |
| `collector.nats.service.type` | `ClusterIP` | Type of the NATS client Service (ports `client`, `websocket`). The monitor Service is always `ClusterIP`. |
| `collector.nats.service.annotations` | `{}` | Annotations of the NATS Service. |
| `collector.nats.websocket.enabled` | `true` | Open the plaintext NATS WebSocket listener. End TLS at an Ingress. |
| `collector.nats.websocket.port` | `8443` | Port of the WebSocket listener. |
| `collector.nats.websocket.ingress.*` | disabled | Optional Ingress for the WebSocket port. Same keys as `collector.http.ingress`. Needs `collector.nats.websocket.enabled=true`. |
| `collector.nats.issuerSeed.value` | `""` | Account NKey seed that signs the callout answers and makes the route password. Required in `remote-nats`, and in `remote-grpc` with more than one pod. The chart creates a Secret from it. Create a development seed with `cost-collector dev-issuer-seed`. |
| `collector.nats.issuerSeed.existingSecret` | `""` | Existing Secret with the seed. It replaces `collector.nats.issuerSeed.value`. |
| `collector.nats.issuerSeed.key` | `seed` | Key of the seed in the Secret. |
| `collector.nats.persistence.size` | `1Gi` | Size of the JetStream volume of each pod (mounted at `/data`) in `remote-grpc` and `remote-nats`. `local-grpc` uses an `emptyDir`. |
| `collector.nats.persistence.storageClassName` | `""` | StorageClass of the volume. Empty means the cluster default. |
| `collector.nats.networkPolicy.enabled` | `false` | Create a NetworkPolicy that allows the route and monitor ports only from collector pods (`remote-grpc`, `remote-nats`). The other collector ports stay open. The API server service proxy to the monitor port can then be blocked. |
| `collector.ingest.auth.mode` | `jwt` | How the collector checks the agent tokens (`--auth-ingest-mode`): `jwt` (public JWK set) or `custom` (external authorizer, see `collector.authorizer.*`). In `custom`, the `jwks.*` and claim values are ignored and the chart renders only `--auth-ingest-mode=custom`. |
| `collector.ingest.auth.jwks.value` | `""` | Public JWK set (JSON) inline (`remote-grpc`, `remote-nats`). The chart creates the ConfigMap `<fullname>-collector-jwks` from it and sets `--auth-ingest-jwks-file`. The `checksum/jwks` pod annotation restarts the pods when it changes. Never put a private key here. |
| `collector.ingest.auth.jwks.existingSecret` | `""` | Existing Secret with the public JWK set. |
| `collector.ingest.auth.jwks.existingConfigMap` | `""` | Existing ConfigMap with the public JWK set. |
| `collector.ingest.auth.jwks.key` | `jwks.json` | Key of the JWK set in the ConfigMap or Secret. The file mounts at `/var/run/cost-collector/jwks/<key>`. |
| `collector.ingest.auth.jwks.url` | `""` | HTTPS URL of the public JWK set (`--auth-ingest-jwks-url`). |
| `collector.ingest.auth.jwks.caSecret` | `""` | Secret with a PEM CA bundle for `collector.ingest.auth.jwks.url` (`--auth-ingest-jwks-ca-file`). Needs `collector.ingest.auth.jwks.url`. Empty means the system CAs. |
| `collector.ingest.auth.jwks.caKey` | `ca.crt` | Key of the CA bundle in `collector.ingest.auth.jwks.caSecret`. It mounts at `/var/run/cost-collector/jwks-ca/<caKey>`. |
| `collector.ingest.auth.jwks.refreshInterval` | `15m` | Time between two loads of the JWK set (`--auth-ingest-jwks-refresh-interval`). The minimum is `1m`. |
| `collector.ingest.auth.jwks.minRefreshInterval` | `1m` | Shortest time between two loads that an unknown `kid` causes (`--auth-ingest-jwks-min-refresh-interval`). |
| `collector.ingest.auth.issuer` | `""` | Required `iss` claim (`--auth-ingest-issuer`). Empty means no check. |
| `collector.ingest.auth.audience` | `""` | Required `aud` value (`--auth-ingest-audience`). Empty means no check. |
| `collector.ingest.auth.tenantClaim` | `tenant_id` | Name of the claim with the tenant ID (`--auth-ingest-tenant-claim`). |
| `collector.ingest.auth.roleClaim` | `role` | Name of the claim with the role (`--auth-ingest-role-claim`). |
| `collector.ingest.auth.requiredRole` | `cost-agent` | Role that the token must have (`--auth-ingest-required-role`). |
| `collector.ingest.auth.algorithms` | `[ES256, EdDSA, RS256]` | Allowed `alg` values (`--auth-ingest-algorithms`). |
| `collector.ingest.auth.clockSkew` | `1m` | Tolerance for `exp`, `nbf` and `iat` (`--auth-ingest-clock-skew`). |
| `collector.authorizer.address` | `""` | gRPC target of the external authorizer (`--authorizer-address`), for example `dns:///authz.example.svc:50051`. Needed when a verifier in use has `auth.mode=custom`. The chart renders the `--authorizer-*` flags only then. |
| `collector.authorizer.tokenSecret.name` | `""` | Secret with the shared secret for the authorizer. With `custom`, set it or `tokenSecret.externalSecret`. Empty with `externalSecret`: `<collector>-authorizer`. It mounts at `/var/run/cost-collector/authorizer/<key>` (`--authorizer-token-file`). |
| `collector.authorizer.tokenSecret.key` | `token` | Key of the shared secret in `collector.authorizer.tokenSecret.name`. |
| `collector.authorizer.tokenSecret.externalSecret.enabled` | `false` | Load the shared secret from AWS Secrets Manager with External Secrets. The chart creates one ExternalSecret with the shared SecretStore (`collector.externalSecrets.*`), only when a verifier in use has `auth.mode=custom`. The collector reads the file again when it changes, so a rotation needs no restart. |
| `collector.authorizer.tokenSecret.externalSecret.secret` | `""` | Secrets Manager secret (name or ARN) with the shared secret, a plain string (not JSON). Required with `externalSecret.enabled`. |
| `collector.authorizer.caSecret` | `""` | Secret with a PEM CA bundle for TLS to the authorizer (`--authorizer-ca-file`). Empty means the system CAs. Excludes `collector.authorizer.insecure`. |
| `collector.authorizer.caKey` | `ca.crt` | Key of the CA bundle in `collector.authorizer.caSecret`. It mounts at `/var/run/cost-collector/authorizer-ca/<caKey>`. |
| `collector.authorizer.insecure` | `false` | Plaintext gRPC to the authorizer (`--authorizer-insecure`). Use it only for an authorizer in the same cluster, tests and development. |
| `collector.authorizer.timeout` | `2s` | Deadline of one authorizer call (`--authorizer-timeout`). The chart renders the flag only for a non-default value. |
| `collector.authorizer.maxCacheTtl` | `5m` | Upper limit for the cache time of an authorizer answer (`--authorizer-max-cache-ttl`). `0` turns the cache off. |
| `collector.analyticsApi.enabled` | `false` | Mount the analytics API under `/api/v1/analytics/` on the HTTP port (`--analytics-api-enabled`), in all modes. In mode `jwt` it needs exactly one `collector.analyticsApi.auth.jwks.*` source. |
| `collector.analyticsApi.auth.mode` | `jwt` | How the collector checks the analytics API tokens (`--auth-analytics-api-mode`): `jwt` (public JWK set) or `custom` (external authorizer, see `collector.authorizer.*`). In `custom`, the `jwks.*` and claim values are ignored and the chart renders only `--auth-analytics-api-mode=custom`. |
| `collector.analyticsApi.auth.jwks.value` | `""` | Public JWK set (JSON) inline for the analytics API tokens. The chart creates the ConfigMap `<fullname>-collector-analytics-api-jwks` from it and sets `--auth-analytics-api-jwks-file`. The `checksum/analytics-api-jwks` pod annotation restarts the pods when it changes. Never put a private key here. |
| `collector.analyticsApi.auth.jwks.existingSecret` | `""` | Existing Secret with the public JWK set for the analytics API tokens. |
| `collector.analyticsApi.auth.jwks.existingConfigMap` | `""` | Existing ConfigMap with the public JWK set for the analytics API tokens. |
| `collector.analyticsApi.auth.jwks.key` | `jwks.json` | Key of the JWK set in the ConfigMap or Secret. The file mounts at `/var/run/cost-collector/analytics-api-jwks/<key>`. |
| `collector.analyticsApi.auth.jwks.url` | `""` | HTTPS URL of the public JWK set for the analytics API tokens (`--auth-analytics-api-jwks-url`). |
| `collector.analyticsApi.auth.jwks.caSecret` | `""` | Secret with a PEM CA bundle for `collector.analyticsApi.auth.jwks.url` (`--auth-analytics-api-jwks-ca-file`). Needs `collector.analyticsApi.auth.jwks.url`. Empty means the system CAs. |
| `collector.analyticsApi.auth.jwks.caKey` | `ca.crt` | Key of the CA bundle in `collector.analyticsApi.auth.jwks.caSecret`. It mounts at `/var/run/cost-collector/analytics-api-jwks-ca/<caKey>`. |
| `collector.analyticsApi.auth.jwks.refreshInterval` | `15m` | Time between two loads of the JWK set (`--auth-analytics-api-jwks-refresh-interval`). The minimum is `1m`. |
| `collector.analyticsApi.auth.jwks.minRefreshInterval` | `1m` | Shortest time between two loads that an unknown `kid` causes (`--auth-analytics-api-jwks-min-refresh-interval`). |
| `collector.analyticsApi.auth.issuer` | `""` | Required `iss` claim (`--auth-analytics-api-issuer`). Empty means no check. |
| `collector.analyticsApi.auth.audience` | `""` | Required `aud` value (`--auth-analytics-api-audience`). Empty means no check. |
| `collector.analyticsApi.auth.tenantClaim` | `tenant_id` | Name of the claim with the tenant IDs (`--auth-analytics-api-tenant-claim`). String or array of strings. |
| `collector.analyticsApi.auth.roleClaim` | `role` | Name of the claim with the role (`--auth-analytics-api-role-claim`). |
| `collector.analyticsApi.auth.requiredRole` | `cost-reader` | Role that the analytics API token must have (`--auth-analytics-api-required-role`). See [token separation](docs/protocol/http-apis.md#token-separation). |
| `collector.analyticsApi.auth.algorithms` | `[ES256, EdDSA, RS256]` | Allowed `alg` values (`--auth-analytics-api-algorithms`). |
| `collector.analyticsApi.auth.clockSkew` | `1m` | Tolerance for `exp`, `nbf` and `iat` (`--auth-analytics-api-clock-skew`). |
| `collector.dataApi.enabled` | `false` | Mount the data API under `/api/v1/data/` on the HTTP port (`--data-api-enabled`), in all modes. In mode `jwt` it needs exactly one `collector.dataApi.auth.jwks.*` source. |
| `collector.dataApi.auth.mode` | `jwt` | How the collector checks the data API tokens (`--auth-data-api-mode`): `jwt` (public JWK set) or `custom` (external authorizer, see `collector.authorizer.*`). In `custom`, the `jwks.*` and claim values are ignored and the chart renders only `--auth-data-api-mode=custom`. |
| `collector.dataApi.auth.jwks.value` | `""` | Public JWK set (JSON) inline for the data API tokens. The chart creates the ConfigMap `<fullname>-collector-data-api-jwks` from it and sets `--auth-data-api-jwks-file`. The `checksum/data-api-jwks` pod annotation restarts the pods when it changes. Never put a private key here. |
| `collector.dataApi.auth.jwks.existingSecret` | `""` | Existing Secret with the public JWK set for the data API tokens. |
| `collector.dataApi.auth.jwks.existingConfigMap` | `""` | Existing ConfigMap with the public JWK set for the data API tokens. |
| `collector.dataApi.auth.jwks.key` | `jwks.json` | Key of the JWK set in the ConfigMap or Secret. The file mounts at `/var/run/cost-collector/data-api-jwks/<key>`. |
| `collector.dataApi.auth.jwks.url` | `""` | HTTPS URL of the public JWK set for the data API tokens (`--auth-data-api-jwks-url`). |
| `collector.dataApi.auth.jwks.caSecret` | `""` | Secret with a PEM CA bundle for `collector.dataApi.auth.jwks.url` (`--auth-data-api-jwks-ca-file`). Needs `collector.dataApi.auth.jwks.url`. Empty means the system CAs. |
| `collector.dataApi.auth.jwks.caKey` | `ca.crt` | Key of the CA bundle in `collector.dataApi.auth.jwks.caSecret`. It mounts at `/var/run/cost-collector/data-api-jwks-ca/<caKey>`. |
| `collector.dataApi.auth.jwks.refreshInterval` | `15m` | Time between two loads of the JWK set (`--auth-data-api-jwks-refresh-interval`). The minimum is `1m`. |
| `collector.dataApi.auth.jwks.minRefreshInterval` | `1m` | Shortest time between two loads that an unknown `kid` causes (`--auth-data-api-jwks-min-refresh-interval`). |
| `collector.dataApi.auth.issuer` | `""` | Required `iss` claim (`--auth-data-api-issuer`). Empty means no check. |
| `collector.dataApi.auth.audience` | `""` | Required `aud` value (`--auth-data-api-audience`). Empty means no check. |
| `collector.dataApi.auth.tenantClaim` | `tenant_id` | Name of the claim with the tenant IDs (`--auth-data-api-tenant-claim`). String or array of strings. |
| `collector.dataApi.auth.roleClaim` | `role` | Name of the claim with the role (`--auth-data-api-role-claim`). |
| `collector.dataApi.auth.requiredRole` | `cost-user` | Role that the data API token must have (`--auth-data-api-required-role`). See [token separation](docs/protocol/http-apis.md#token-separation). |
| `collector.dataApi.auth.algorithms` | `[ES256, EdDSA, RS256]` | Allowed `alg` values (`--auth-data-api-algorithms`). |
| `collector.dataApi.auth.clockSkew` | `1m` | Tolerance for `exp`, `nbf` and `iat` (`--auth-data-api-clock-skew`). |
| `collector.pricing.enabled` | `false` | Turn on the EC2 price jobs (all modes). Needs `collector.pricing.regions` and `collector.clickhouse.url`. See [EC2 price jobs](#storage-and-prices). |
| `collector.pricing.regions` | `[]` | AWS regions to load prices for, for example `[eu-west-1]`. |
| `collector.pricing.spot.schedule` | `0 5 * * * *` | Cron schedule of the spot price job: 6 fields with seconds first. |
| `collector.pricing.spot.initialLookback` | `24h` | Start point of the spot price job when the store has no spot price for a region. Max `2160h` (90 days). |
| `collector.pricing.spot.productDescriptions` | `[Linux/UNIX]` | Spot product descriptions to load. |
| `collector.pricing.onDemand.schedule` | `0 0 */6 * * *` | Cron schedule of the on-demand price job: 6 fields with seconds first. |
| `collector.pricing.onDemand.operatingSystems` | `[Linux]` | Operating systems of the on-demand prices. |
| `collector.pricing.onDemand.baseUrl` | `https://pricing.us-east-1.amazonaws.com` | Base URL of the AWS Price List bulk files. |
| `collector.pricing.ec2Endpoint` | `""` | EC2 API endpoint URL. Empty means the AWS endpoint of each region. |
| `collector.pricing.jobTimeout` | `30m` | Maximum run time of one price job. |
| `collector.cost.schedule` | `0 5,20,35,50 * * * *` | Cron schedule of the node cost job: 6 fields with seconds first. The job runs when `collector.clickhouse.url` is set. |
| `collector.cost.recomputePeriod` | `2h` | How far back each node cost run computes the 15-minute windows. Min `15m`. |
| `collector.pdb.enabled` | `true` | Create a PodDisruptionBudget (`maxUnavailable: 1`) for the collector StatefulSet (`remote-grpc`, `remote-nats`). It is useful only with more than one pod. |
| `collector.podSecurityContext` | non-root, `RuntimeDefault` seccomp | Pod security context of the collector. In `remote-grpc` and `remote-nats` the chart adds `fsGroup: 65532` when it is not set, so the pod can write to `/data`. |
| `image.registry` | `ghcr.io` | Registry of both images. |
| `image.tag` | chart `appVersion` | Tag of both images. |
| `image.pullPolicy` | `IfNotPresent` | Pull policy of both images. |
| `agent.image.repository` | `lablabs/cost-agent` | Repository of the cost-agent image in `image.registry`. |
| `agent.image.fullNameOverride` | `""` | Full cost-agent image reference. It replaces `image.registry`, the repository and `image.tag`. |
| `collector.image.repository` | `lablabs/cost-collector` | Repository of the cost-collector image in `image.registry`. |
| `collector.image.fullNameOverride` | `""` | Full cost-collector image reference. It replaces `image.registry`, the repository and `image.tag`. |

</details>

[`charts/cost-collector/values.yaml`](charts/cost-collector/values.yaml) has a comment for each value.

### Command line

Both apps use the same rules:

- Flags are long and use `--`, for example `--leader-elect=false`.
- Each flag can also come from an environment variable: the app prefix plus the flag name in upper case, with `-` replaced by `_`. For example `--zap-log-level` comes from `COST_AGENT_ZAP_LOG_LEVEL`.
- A flag on the command line wins over the environment variable. The environment variable wins over the default.
- `<app> version` prints the version. `<app> --help` and `<app> <command> --help` list all flags.

<details>
<summary><b>cost-agent flags</b></summary>

```text
cost-agent [flags]       run the agent
cost-agent version       print the version
```

Env prefix: `COST_AGENT_`.

| Flag | Default | Description |
|---|---|---|
| `--leader-elect` | `true` | Enable leader election. |
| `--leader-election-id` | `cost-agent.lablabs.io` | Name of the leader election lease. |
| `--leader-election-namespace` | pod namespace | Namespace of the leader election lease. |
| `--health-probe-bind-address` | `:8081` | Health probe address (`/healthz`, `/readyz`). |
| `--metrics-bind-address` | `0` | Prometheus metrics address. `0` disables it. |
| `--kubeconfig` | in-cluster | Path to a kubeconfig. Only for out-of-cluster runs. |
| `--transport` | `none` | How the agent sends data: `none`, `grpc` or `nats`. With `none`, the agent only logs the records and keeps no ledger. |
| `--nats-url` | empty | NATS URL of the collector, for example `nats://collector-nats:4222` or `wss://nats.example.com:443`. Required for `--transport=nats`. Not allowed with `--transport=grpc`. Allowed schemes: `nats://`, `ws://` and `wss://`. A `wss://` URL enables TLS. A URL with user info is not allowed; the agent sends the token from `--collector-token-file`. |
| `--collector-endpoint` | empty | gRPC target of the collector. Required for `--transport=grpc`. Not allowed with `--transport=nats`. |
| `--collector-tls` | `false` | Use TLS for the gRPC collector connection (`--transport=grpc` only). Not allowed with a `unix://` endpoint. For NATS, use a `wss://` `--nats-url`. |
| `--collector-ca-file` | empty | CA bundle that verifies the collector certificate. Requires `--collector-tls` (gRPC) or a `wss://` `--nats-url` (NATS). Every URL in the list must use `wss://`. |
| `--collector-token-file` | empty | File that holds the token for the collector (a JWT in mode `jwt`, an opaque token in mode `custom`). Required for `--transport=nats`. |
| `--tenant-id` | empty | Tenant ID of the agent. It sets the NATS subject `cost.agent.v1.data.<tenant>`. Required with `--collector-token-file`. It must not contain `.`, `*`, `>`, whitespace or control characters. Without a token file, the tenant is `local`. The agent does not read the token. |
| `--cluster-name` | empty | Display name of the cluster, at most 128 characters. Required with `--collector-token-file`. The agent sends it in every report chunk. |
| `--pod-label-exclude` | `*-hash`, `pod-template-generation`, `controller-uid`, `batch.kubernetes.io/controller-uid`, `job-name`, `batch.kubernetes.io/job-name`, `statefulset.kubernetes.io/pod-name`, `apps.kubernetes.io/pod-index` | Glob patterns of the pod label keys that the agent does not send. `*` matches any characters, also `/`. `?` matches one character. Repeat the flag or use a comma list. A value replaces the default list. An empty value (`--pod-label-exclude=`) sends all labels. These keys have a value per rollout, job run or pod, so they cannot group cost. |
| `--ready-failure-threshold` | `5` | Number of failed sends in a row that make the readiness check `collector` fail. At least 1. The agent has this check only with `--collector-token-file` or `--nats-url`. One accepted report resets the counter. The check error names the class of the last failure: `collector rejected the token` or `collector not reachable`. Over NATS the agent cannot tell a rejected token from an authorizer outage; both count as `token_rejected`. Check the collector log line `login rejected` and its reason. `/healthz` does not use this check. |
| `--report-window` | `15m` | Length of one report window. The leader sends a report at each window end. At least `1s`, whole seconds, and it must divide one hour exactly (3600 s % window = 0), so windows align to the hour. Production: `5m`, `10m`, `15m`, `30m` or `60m`. Tests use `10s`. |
| `--report-backfill-windows` | `1` | Number of complete windows before the start that the agent reports from the live objects. 0 to 8. |
| `--zap-devel`, `--zap-encoder`, `--zap-log-level`, `--zap-stacktrace-level`, `--zap-time-encoding` | | Log settings of controller-runtime. |

</details>

<details>
<summary><b>cost-collector flags</b></summary>

```text
cost-collector serve     start the HTTP health server, the embedded NATS server with the price jobs and the optional gRPC listeners
cost-collector jwks generate print nothing; write a private and a public JWK set (development and tests only)
cost-collector token sign print a signed JWT for a tenant (development and tests only)
cost-collector dev-issuer-seed print a new NATS account seed for development and tests
cost-collector migrate   apply or undo the ClickHouse migrations: up, down, status
cost-collector version   print the version
```

Env prefix: `COST_COLLECTOR_`.

| Flag | Scope | Default | Description |
|---|---|---|---|
| `--log-level` | all commands | `info` | `debug`, `info`, `warn`, `error`. |
| `--log-format` | all commands | `json` | `json` or `text`. |
| `--listen-address` | `serve` | `:8080` | HTTP server address. |
| `--shutdown-timeout` | `serve` | `15s` | Graceful shutdown timeout. See [Shutdown](#shutdown). |
| `--ingest-grpc-listen` | `serve` | none | gRPC listener: `tcp://<host>:<port>` (auth `token` by default) or `unix://<absolute path>` (auth `none` by default). Add `?auth=token\|none` to change the auth mode. Repeat the flag for more listeners. No flag means no gRPC server. The env variable `COST_COLLECTOR_GRPC_LISTEN` takes one spec. |
| `--ingest-nats-enabled` | `serve` | `false` | Open the embedded NATS server to the agents: client and WebSocket listeners, auth callout, ingest stream and consumer. The server always runs for the price jobs; without this flag it has no client port. |
| `--nats-server-name` | `serve` | empty | Unique, stable name of this NATS server. Required with `--ingest-nats-enabled` or `--nats-cluster-listen`. Empty means `cost-collector`. |
| `--nats-client-listen` | `serve` | `:4222` | NATS client port. Used only with `--ingest-nats-enabled`. |
| `--nats-websocket-listen` | `serve` | empty | NATS WebSocket port (plaintext). Empty disables it. Used only with `--ingest-nats-enabled`. |
| `--nats-cluster-name` | `serve` | `cost` | NATS cluster name. |
| `--nats-cluster-listen` | `serve` | empty | NATS route port, for example `:6222`. Empty means a single node. Required with `--nats-routes`. |
| `--nats-routes` | `serve` | none | Route URL `nats://<host>:<port>` without credentials. The collector adds the route credentials. Repeat the flag. List all nodes, including this one. |
| `--nats-store-dir` | `serve` | `/data/nats` | JetStream store directory. The server always uses it, also without `--ingest-nats-enabled`. |
| `--nats-stream-replicas` | `serve` | `1` | Replicas of the ingest stream and the job stream: 1, 3 or 5. Not larger than the node count. |
| `--nats-callout-issuer-seed-file` | `serve` | empty | File with the account NKey seed that signs callout answers and makes the route password. Required with `--ingest-nats-enabled` or `--nats-cluster-listen`. |
| `--nats-monitor-listen` | `serve` | empty | NATS HTTP monitoring port, for example `:8222`. Empty disables it. |
| `--clickhouse-url` | `serve`, `migrate` | empty | `clickhouse://host:9000`, `clickhouses://host:9440` (TLS), `http://host:8123` or `https://host:8443`. No user info, no path, no query. Empty turns storage off in `serve`. `migrate` and `--pricing-enabled` require it. |
| `--clickhouse-database` | `serve`, `migrate` | `k8s_cost` | Database of the tables. |
| `--clickhouse-username` | `serve`, `migrate` | empty | ClickHouse user name. |
| `--clickhouse-username-file` | `serve`, `migrate` | empty | File with the user name. |
| `--clickhouse-password` | `serve`, `migrate` | empty | ClickHouse password. For local use. Prefer the env variable or the file. |
| `--clickhouse-password-file` | `serve`, `migrate` | empty | File with the password. |
| `--pricing-enabled` | `serve` | `false` | Turn on the EC2 price jobs. Needs `--pricing-regions` and `--clickhouse-url`. See [EC2 price jobs](#storage-and-prices). |
| `--pricing-regions` | `serve` | none | AWS region to load prices for, for example `eu-west-1`. Repeat the flag or separate the regions with commas. |
| `--pricing-spot-schedule` | `serve` | `0 5 * * * *` | Cron schedule of the spot price job: 6 fields with seconds first, or `@every <duration>`. |
| `--pricing-spot-initial-lookback` | `serve` | `24h` | Start point of the spot price job when the store has no spot price for the region. Max `2160h` (90 days). |
| `--pricing-spot-product-descriptions` | `serve` | `Linux/UNIX` | Spot product descriptions to load. Repeat the flag or separate the values with commas. |
| `--pricing-ondemand-schedule` | `serve` | `0 0 */6 * * *` | Cron schedule of the on-demand price job: 6 fields with seconds first, or `@every <duration>`. |
| `--pricing-ondemand-operating-systems` | `serve` | `Linux` | Operating systems of the on-demand prices. Repeat the flag or separate the values with commas. |
| `--pricing-ondemand-base-url` | `serve` | `https://pricing.us-east-1.amazonaws.com` | Base URL of the AWS Price List bulk files (`http` or `https`). Tests set a fake server. |
| `--pricing-ec2-endpoint` | `serve` | empty | EC2 API endpoint URL (`http` or `https`). Empty means the AWS endpoint of each region. Tests set a fake server. |
| `--pricing-job-timeout` | `serve` | `30m` | Maximum run time of one job. The price jobs and the node cost job use it. |
| `--cost-schedule` | `serve` | `0 5,20,35,50 * * * *` | Cron schedule of the node cost job: 6 fields with seconds first, or `@every <duration>`. The job runs when `--clickhouse-url` is set. |
| `--cost-recompute-period` | `serve` | `2h` | How far back each node cost run computes the 15-minute windows. Min `15m`. |
| `--auth-ingest-mode` | `serve` | `jwt` | Token check of the agent verifier: `jwt` (JWK set, the `--auth-ingest-*` JWT flags) or `custom` (external authorizer, the `--authorizer-*` flags). In `custom`, the JWT flags (`jwks-*` with the refresh intervals, `issuer`, `audience`, `required-role`, `tenant-claim`, `role-claim`, `algorithms`) must stay at their defaults. See [docs/protocol/authorizer.md](docs/protocol/authorizer.md). |
| `--auth-ingest-jwks-file` | `serve` | empty | Path of the public JWK set file. In mode `jwt`, set this or `--auth-ingest-jwks-url` when a gRPC listener has `auth=token` or `--ingest-nats-enabled` is set. The collector reads the file again on each refresh interval. If the first read fails, the collector does not start. |
| `--auth-ingest-jwks-url` | `serve` | empty | HTTPS URL of the public JWK set. If the first fetch fails, the collector starts, but `/readyz` returns 503 until a fetch works. |
| `--auth-ingest-jwks-ca-file` | `serve` | empty | PEM file with the CA certificates for `--auth-ingest-jwks-url`. Needs `--auth-ingest-jwks-url`. |
| `--auth-ingest-jwks-refresh-interval` | `serve` | `15m` | Time between two loads of the JWK set. The minimum is `1m`. |
| `--auth-ingest-jwks-min-refresh-interval` | `serve` | `1m` | Shortest time between two loads that an unknown `kid` causes. |
| `--auth-ingest-issuer` | `serve` | empty | Required `iss` claim. Empty means no check. |
| `--auth-ingest-audience` | `serve` | empty | Required `aud` value. Empty means no check. |
| `--auth-ingest-tenant-claim` | `serve` | `tenant_id` | Name of the claim with the tenant ID. |
| `--auth-ingest-role-claim` | `serve` | `role` | Name of the claim with the role. |
| `--auth-ingest-required-role` | `serve` | `cost-agent` | Role that the token must have. |
| `--auth-ingest-algorithms` | `serve` | `ES256,EdDSA,RS256` | Allowed `alg` values. `none` and `HS*` are rejected. |
| `--auth-ingest-clock-skew` | `serve` | `1m` | Tolerance for `exp`, `nbf` and `iat`. |
| `--analytics-api-enabled` | `serve` | `false` | Mount the analytics API under `/api/v1/analytics/` on the `--listen-address` port. In mode `jwt` it needs exactly one of `--auth-analytics-api-jwks-file` and `--auth-analytics-api-jwks-url`. The analytics API has no mode without auth. |
| `--auth-analytics-api-mode` | `serve` | `jwt` | Token check of the analytics API: `jwt` or `custom`. The rules are the same as for `--auth-ingest-mode`. The value is always checked. The mode takes effect only with `--analytics-api-enabled`. |
| `--auth-analytics-api-jwks-file` | `serve` | empty | Path of the public JWK set file for the analytics API tokens. Allowed only with `--analytics-api-enabled`. |
| `--auth-analytics-api-jwks-url` | `serve` | empty | HTTPS URL of the public JWK set for the analytics API tokens. Allowed only with `--analytics-api-enabled`. |
| `--auth-analytics-api-jwks-ca-file` | `serve` | empty | PEM file with the CA certificates for `--auth-analytics-api-jwks-url`. Needs `--auth-analytics-api-jwks-url`. |
| `--auth-analytics-api-jwks-refresh-interval` | `serve` | `15m` | Time between two loads of the analytics API JWK set. The minimum is `1m`. |
| `--auth-analytics-api-jwks-min-refresh-interval` | `serve` | `1m` | Shortest time between two loads that an unknown `kid` causes. |
| `--auth-analytics-api-issuer` | `serve` | empty | Required `iss` claim of the analytics API tokens. Empty means no check. |
| `--auth-analytics-api-audience` | `serve` | empty | Required `aud` value of the analytics API tokens. Empty means no check. |
| `--auth-analytics-api-tenant-claim` | `serve` | `tenant_id` | Name of the claim with the tenant IDs. Its value is a string or an array of strings. |
| `--auth-analytics-api-role-claim` | `serve` | `role` | Name of the claim with the role. |
| `--auth-analytics-api-required-role` | `serve` | `cost-reader` | Role that the analytics API token must have. See [token separation](docs/protocol/http-apis.md#token-separation). |
| `--auth-analytics-api-algorithms` | `serve` | `ES256,EdDSA,RS256` | Allowed `alg` values. `none` and `HS*` are rejected. |
| `--auth-analytics-api-clock-skew` | `serve` | `1m` | Tolerance for `exp`, `nbf` and `iat`. |
| `--data-api-enabled` | `serve` | `false` | Mount the data API under `/api/v1/data/` on the `--listen-address` port. In mode `jwt` it needs exactly one of `--auth-data-api-jwks-file` and `--auth-data-api-jwks-url`. The data API has no mode without auth. |
| `--auth-data-api-mode` | `serve` | `jwt` | Token check of the data API: `jwt` or `custom`. The rules are the same as for `--auth-ingest-mode`. The value is always checked. The mode takes effect only with `--data-api-enabled`. |
| `--auth-data-api-jwks-file` | `serve` | empty | Path of the public JWK set file for the data API tokens. Allowed only with `--data-api-enabled`. |
| `--auth-data-api-jwks-url` | `serve` | empty | HTTPS URL of the public JWK set for the data API tokens. Allowed only with `--data-api-enabled`. |
| `--auth-data-api-jwks-ca-file` | `serve` | empty | PEM file with the CA certificates for `--auth-data-api-jwks-url`. Needs `--auth-data-api-jwks-url`. |
| `--auth-data-api-jwks-refresh-interval` | `serve` | `15m` | Time between two loads of the data API JWK set. The minimum is `1m`. |
| `--auth-data-api-jwks-min-refresh-interval` | `serve` | `1m` | Shortest time between two loads that an unknown `kid` causes. |
| `--auth-data-api-issuer` | `serve` | empty | Required `iss` claim of the data API tokens. Empty means no check. |
| `--auth-data-api-audience` | `serve` | empty | Required `aud` value of the data API tokens. Empty means no check. |
| `--auth-data-api-tenant-claim` | `serve` | `tenant_id` | Name of the claim with the tenant IDs. Its value is a string or an array of strings. |
| `--auth-data-api-role-claim` | `serve` | `role` | Name of the claim with the role. |
| `--auth-data-api-required-role` | `serve` | `cost-user` | Role that the data API token must have. See [token separation](docs/protocol/http-apis.md#token-separation). |
| `--auth-data-api-algorithms` | `serve` | `ES256,EdDSA,RS256` | Allowed `alg` values. `none` and `HS*` are rejected. |
| `--auth-data-api-clock-skew` | `serve` | `1m` | Tolerance for `exp`, `nbf` and `iat`. |
| `--authorizer-address` | `serve` | empty | gRPC target of the external authorizer, for example `dns:///authz.example.svc:50051`. Required when a verifier in use is in mode `custom`. All `--authorizer-*` flags need such a verifier. |
| `--authorizer-token-file` | `serve` | empty | File with the shared secret for the authorizer. The collector reads it again when the file changes (Secret rotation). Required when a verifier in use is in mode `custom`. |
| `--authorizer-ca-file` | `serve` | empty | PEM file with the CA certificates for TLS to the authorizer. Empty means the system CAs. Not allowed with `--authorizer-insecure`. |
| `--authorizer-insecure` | `serve` | `false` | Use plaintext gRPC to the authorizer. Use it only for an authorizer in the same cluster, tests and development. |
| `--authorizer-timeout` | `serve` | `2s` | Deadline of one authorizer call on gRPC ingest and HTTP. It must be greater than `0`. The NATS callout keeps its limit of 1.5 s. |
| `--authorizer-max-cache-ttl` | `serve` | `5m` | Upper limit for the cache time of an authorizer answer. `0` turns the cache off. It must not be negative. |
| `--alg` | `jwks generate` | `ES256` | Key algorithm: `ES256`, `EdDSA` or `RS256`. |
| `--kid` | `jwks generate` | random 16 hex characters | Key ID of the new key. |
| `--private-out` | `jwks generate` | | Path of the private JWK set file, mode `0600`. Required. |
| `--public-out` | `jwks generate` | | Path of the public JWK set file. Required. |
| `--append` | `jwks generate` | `false` | Add the key to the existing files instead of replacing them. |
| `--jwks` | `token sign` | | Path of the private JWK set file. Required. |
| `--kid` | `token sign` | first key | Key ID to sign with. |
| `--tenant-id` | `token sign` | | Tenant ID in the token. Required. Repeat the flag for many tenants: one value writes a string claim, two or more values write an array claim. |
| `--role` | `token sign` | `cost-agent` | Value of the role claim. |
| `--ttl` | `token sign` | `8760h` | Token lifetime. It must be more than `0`. |
| `--issuer`, `--audience`, `--subject` | `token sign` | empty | `iss`, `aud` and `sub` claims. Empty means no claim. |
| `--tenant-claim`, `--role-claim` | `token sign` | `tenant_id`, `role` | Names of the tenant and role claims. |
| `--claim` | `token sign` | | Extra claim as `key=value`. The value is a string. Repeat the flag for more claims. |

</details>

### Shutdown

At shutdown the collector stops accepting new calls and waits for the running gRPC calls up to `--shutdown-timeout` (default `15s`). Then it closes them. The pod `terminationGracePeriodSeconds` must be greater than `--shutdown-timeout`, or Kubernetes kills the collector before the graceful shutdown ends. The chart uses the Kubernetes default of `30s`. In `remote-nats`, set `collector.nats.terminationGracePeriodSeconds`.

### More documentation

| Document | Content |
|---|---|
| [docs/protocol/](docs/protocol/README.md) | Report format, gRPC and NATS transports, auth, authorizer contract, HTTP APIs, cost model |
| [docs/protocol/api.md](docs/protocol/api.md) | Generated protobuf reference |
| [deploy/grafana](deploy/grafana/README.md) | Grafana dashboards and their setup |
| [docs/research/](docs/research) | Background research behind some design choices |

## Contributing

Issues and pull requests are welcome. The project is young, so please open an issue first for a larger change; then we can agree on the direction before you spend time on it. Keep pull requests small, add tests, and make sure `mise run lint` and `mise run test` pass.

## License

[Apache License 2.0](LICENSE). Copyright 2026 Labyrinth Labs.
