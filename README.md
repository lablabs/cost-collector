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
- [Quick start](#quick-start)
- [Deploy to production](#deploy-to-production)
- [Authentication](#authentication)
- [Development](#development)
- [Release](#release)
- [Documentation](#documentation)
- [Contributing](#contributing)
- [License](#license)

## Why cost-collector

A cloud bill tells you what your nodes cost. It does not tell you which team, namespace or application used them. Kubernetes makes this harder: pods move between nodes, nodes come and go, and spot prices change every hour.

cost-collector closes this gap. A small agent in each cluster records every change that matters for cost. A central collector keeps the history, adds the real EC2 prices, and answers questions like *"what did namespace `shop` cost last week, by node pool?"*. You keep the data in your own ClickHouse, and you can show it in Grafana or use it in your own tools.

## How it works

The project has two applications and one Helm chart:

- **cost-agent** runs in each cluster that you want to measure. It watches Nodes, Pods and Namespaces with read-only access. At the end of each window (default 15 minutes) it sends one report to the collector.
- **cost-collector** runs once, centrally. It receives the reports from all clusters, stores them in ClickHouse, loads EC2 prices, computes the node cost and serves the cost data over HTTP.

```mermaid
flowchart LR
    subgraph A["Cluster A"]
        AA[cost-agent]
    end
    subgraph B["Cluster B"]
        BA[cost-agent]
    end
    subgraph C["Central cluster"]
        CC[cost-collector<br/>+ embedded NATS]
        CH[(ClickHouse)]
    end
    AA -->|report, gRPC or NATS| CC
    BA -->|report, gRPC or NATS| CC
    CC --> CH
    CC -->|EC2 prices| AWS[AWS]
    G[Grafana, services, UI] -->|analytics and data API| CC
```

Read [docs/architecture.md](docs/architecture.md) for the full picture: the data flow, the deployment modes, and how each request is authenticated.

## Features

- **Lightweight agent.** Read-only access, small memory through cache transforms, no data store in the customer cluster. It keeps up to 96 reports in memory when the collector is down and sends them later.
- **Three deployment modes.** Everything in one pod (`local-grpc`), many clusters over gRPC (`remote-grpc`), or many clusters over NATS with a durable queue (`remote-nats`).
- **Multi-tenant.** Each agent writes only to its own tenant. Each client reads only its own tenants.
- **Pluggable authentication.** Verify JWTs against a JWK set, or plug in your own authorizer service over gRPC.
- **Real prices.** Scheduled jobs load EC2 spot prices and on-demand list prices. A node cost job computes the cost of each node in each window.
- **Cost allocation API.** Split the node cost between the pods by run time. Group by namespace, label, node pool and more. Output in long or wide format.
- **Grafana dashboards.** Ready-made dashboards that read the analytics API through the Infinity data source.
- **Highly available.** The collector runs as a StatefulSet with an embedded NATS cluster. Scheduled jobs run once per cluster, even with many collector pods.

## Quick start

Install both components in one pod in your current cluster (mode `local-grpc`, no auth, no storage):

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

To try it without a cluster of your own, run `mise run deploy`. It creates a local kind cluster, builds both images and installs the chart. See [Development](#development).

## Deploy to production

A typical production setup has one central collector with ClickHouse and one agent in each cluster. The steps below use the mode `remote-nats`. All values are in [docs/configuration.md](docs/configuration.md).

**1. Prepare the secrets in the central cluster.**

```bash
# NATS issuer seed: all collector pods sign the agent logins with it.
kubectl -n cost-collector create secret generic cost-collector-issuer \
  --from-literal=seed="$(cost-collector dev-issuer-seed)"
```

For the ClickHouse users, create two Secrets with `username` and `password` (see [ClickHouse](docs/configuration.md#clickhouse)), or let the chart load them with External Secrets.

**2. Install the collector.**

```bash
helm install cost-collector oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-collector --create-namespace \
  --set mode=remote-nats \
  --set agent.enabled=false \
  --set collector.replicaCount=3 \
  --set collector.nats.issuerSeed.existingSecret=cost-collector-issuer \
  --set collector.ingest.auth.jwks.url=https://issuer.example.com/.well-known/jwks.json \
  --set collector.clickhouse.url=clickhouses://clickhouse.example.com:9440 \
  --set collector.clickhouse.existingSecret=cost-collector-clickhouse \
  --set collector.clickhouse.migrate.existingSecret=cost-collector-clickhouse-ddl
```

Expose the NATS WebSocket port to the agents with `collector.nats.websocket.ingress.*` or your own load balancer. End TLS at the Ingress, so the agents use `wss://`.

**3. Install an agent in each cluster.**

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

**4. Turn on prices and the APIs** when you need them: `collector.pricing.*`, `collector.analyticsApi.*` and `collector.dataApi.*`. The Grafana setup is in [deploy/grafana](deploy/grafana/README.md).

For gRPC instead of NATS, use `mode=remote-grpc` and `agent.transport.collectorEndpoint`. The differences are in [docs/configuration.md](docs/configuration.md#deployment-modes).

## Authentication

Every remote entry point needs a bearer token. The collector has one verifier for each entry point: **ingest** (the agents), the **analytics API** (Grafana, services) and the **data API** (a UI). Each verifier has one of two modes:

| Mode | Who checks the token | Use it when |
|---|---|---|
| `jwt` (default) | The collector, with the public JWK set of your identity provider | Your identity provider issues signed JWTs |
| `custom` | Your own authorizer service, called over gRPC | You use opaque API keys, need instant revocation, or have your own policy |

In mode `custom`, the collector sends the token to your authorizer and caches the answer. When the authorizer cannot answer, the collector rejects the request: it fails closed. The contract is small (one unary gRPC call) and versioned. See [docs/architecture.md](docs/architecture.md#authentication-and-authorization) for the diagrams, and [docs/protocol/authorizer.md](docs/protocol/authorizer.md) for the contract and its test vectors.

For development, the collector can make its own keys and tokens:

```bash
cost-collector jwks generate --private-out private.jwks.json --public-out public.jwks.json
cost-collector token sign --jwks private.jwks.json --tenant-id acme
```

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

New flags go into `charts/cost-collector/values.yaml`, the matching template and the tables in [docs/configuration.md](docs/configuration.md). [CLAUDE.md](CLAUDE.md) has the code conventions and the package map.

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

## Documentation

| Document | Content |
|---|---|
| [docs/architecture.md](docs/architecture.md) | Components, data flow, deployment modes, authentication |
| [docs/configuration.md](docs/configuration.md) | All Helm values and command-line flags, ClickHouse, price jobs |
| [docs/protocol/](docs/protocol/README.md) | Report format, gRPC and NATS transports, auth, authorizer contract, HTTP APIs, cost model |
| [docs/protocol/api.md](docs/protocol/api.md) | Generated protobuf reference |
| [deploy/grafana](deploy/grafana/README.md) | Grafana dashboards and their setup |
| [docs/research/](docs/research) | Background research behind some design choices |

## Contributing

Issues and pull requests are welcome. The project is young, so please open an issue first for a larger change; then we can agree on the direction before you spend time on it. Keep pull requests small, add tests, and make sure `mise run lint` and `mise run test` pass.

## License

[Apache License 2.0](LICENSE). Copyright 2026 Labyrinth Labs.
