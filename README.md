# cost-collector

**Kubernetes cost inventory and allocation.** cost-collector shows what each workload in your clusters costs. It records what ran where, prices the nodes, and splits the node cost between the pods.

[![Unit Tests](https://github.com/lablabs/cost-collector/actions/workflows/test.yml/badge.svg)](https://github.com/lablabs/cost-collector/actions/workflows/test.yml)
[![Lint](https://github.com/lablabs/cost-collector/actions/workflows/lint.yml/badge.svg)](https://github.com/lablabs/cost-collector/actions/workflows/lint.yml)
[![E2E Tests](https://github.com/lablabs/cost-collector/actions/workflows/test-e2e.yml/badge.svg)](https://github.com/lablabs/cost-collector/actions/workflows/test-e2e.yml)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

> [!WARNING]
> **Under active development.** The protocol, the APIs, the Helm values and the flags can change before 1.0. More features will come.

- [How it works](#how-it-works)
- [Deploy](#deploy)
- [Security](#security)
- [Development](#development)
- [Contributing](#contributing)
- [Release](#release)

## How it works

- **cost-agent** runs in each cluster. It watches Nodes, Pods and Namespaces (read-only) and sends one report per window (default 15 minutes).
- **cost-collector** runs centrally. It stores the reports in ClickHouse, loads EC2 prices, computes the node cost and serves the analytics API for Grafana.

<p align="center"><img src=".github/assets/architecture.svg" alt="cost-collector architecture: cost-agent, ingest, verifier, ClickHouse, jobs, APIs and the authorizer" width="100%"></p>

**Cost model.** Each node gets its EC2 price (spot or on-demand) for each window. The collector splits the node cost between the pods on that node by run time. DaemonSet pods pay nothing by default (`exclude_daemonsets`).

**Protocol.** The report and the ingest API are in [`proto/cost/v1`](proto/cost/v1). The authorizer contract is in [`proto/cost/authz/v1`](proto/cost/authz/v1). The collector serves the HTTP API docs as Swagger UI at `/api/docs` (the OpenAPI document: `/api/docs/swagger.json`).

## Deploy

One Helm chart, `oci://ghcr.io/lablabs/charts/cost-collector`, installs both apps. The value `mode` selects one of three options:

| Option | `mode` | Use it when | Transport | Auth |
|---|---|---|---|---|
| 1 | `local-grpc` (default) | One cluster | Unix socket in one pod | None |
| 2 | `remote-grpc` | Many clusters | gRPC | Token |
| 3 | `remote-nats` | Many clusters, durable queue | NATS / WebSocket | Token |

In options 2 and 3, install the chart twice: the collector with `agent.enabled=false`, and an agent in each cluster with `collector.enabled=false`.

**Requirements:** Kubernetes and Helm 3. For costs: ClickHouse (tested with 25.8 LTS) and nodes on AWS EC2, the only price source today. Options 2 and 3 also need an identity provider with a JWK set, or [your own authorizer](#option-b-custom-authorizer).

### Option 1: local-grpc

```bash
helm install cost-collector oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-collector --create-namespace
```

### Option 2: remote-grpc

```bash
# Collector
helm install cost-collector oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-collector --create-namespace \
  --set mode=remote-grpc --set agent.enabled=false \
  --set collector.ingest.auth.jwks.url=https://issuer.example.com/.well-known/jwks.json \
  --set collector.grpc.ingress.enabled=true \
  --set 'collector.grpc.ingress.hosts[0]=cost.example.com'

# Agent, in each cluster. The token comes from your identity provider.
kubectl create namespace cost-agent
kubectl -n cost-agent create secret generic cost-agent-token --from-literal=token="<agent token>"
helm install cost-agent oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-agent \
  --set mode=remote-grpc --set collector.enabled=false \
  --set agent.transport.collectorEndpoint=dns:///cost.example.com:443 \
  --set agent.transport.tls=true \
  --set agent.tenantId=acme --set agent.clusterName=prod-eu \
  --set agent.token.existingSecret=cost-agent-token
```

### Option 3: remote-nats

```bash
# Collector: 3 pods form one NATS cluster. They share the issuer seed. collector.nats.issuerSeed.format
# says what it is: secret = a random secret of at least 32 bytes (the collector derives the NATS account
# key from it), nkey (default) = an account NKey seed from
# `docker run --rm ghcr.io/lablabs/cost-collector dev-issuer-seed`. To load it from AWS Secrets Manager,
# set collector.nats.issuerSeed.externalSecret instead of the Secret.
kubectl create namespace cost-collector
kubectl -n cost-collector create secret generic cost-collector-issuer \
  --from-literal=seed="$(openssl rand -hex 32)"
helm install cost-collector oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-collector \
  --set mode=remote-nats --set agent.enabled=false \
  --set collector.replicaCount=3 \
  --set collector.nats.issuerSeed.existingSecret=cost-collector-issuer \
  --set collector.nats.issuerSeed.format=secret \
  --set collector.ingest.auth.jwks.url=https://issuer.example.com/.well-known/jwks.json \
  --set collector.nats.websocket.ingress.enabled=true \
  --set 'collector.nats.websocket.ingress.hosts[0]=nats.example.com'

# Agent, in each cluster. The token comes from your identity provider.
kubectl create namespace cost-agent
kubectl -n cost-agent create secret generic cost-agent-token --from-literal=token="<agent token>"
helm install cost-agent oci://ghcr.io/lablabs/charts/cost-collector \
  --namespace cost-agent \
  --set mode=remote-nats --set collector.enabled=false \
  --set agent.transport.natsUrl=wss://nats.example.com:443 \
  --set agent.tenantId=acme --set agent.clusterName=prod-eu \
  --set agent.token.existingSecret=cost-agent-token
```

#### NATS issuer seed

In option 3, and in option 2 with more than one collector pod, the collector pods share one issuer seed. The seed signs the auth callout answers and gives the NATS route password. The collector never makes a seed itself: all pods must use the same one, also after a restart. `collector.nats.issuerSeed.format` (flag `--nats-callout-issuer-seed-format`) says what the seed is:

| Format | Seed | Make it with |
|---|---|---|
| `nkey` (default) | An account NKey seed (`SA...`), used as it is | `docker run --rm ghcr.io/lablabs/cost-collector dev-issuer-seed` |
| `secret` | A random secret of at least 32 bytes. The collector derives the account key from it (HKDF-SHA256). | `openssl rand -hex 32`, Terraform `random_id` |

The chart reads the seed from `issuerSeed.value` (tests only), `issuerSeed.existingSecret`, or AWS Secrets Manager with `issuerSeed.externalSecret`. With Secrets Manager, store the seed as a plain string, not JSON. Terraform can own it:

```hcl
resource "random_id" "nats_issuer_seed" {
  byte_length = 32
}

resource "aws_secretsmanager_secret" "nats_issuer_seed" {
  name = "cost-collector/nats-issuer-seed"
}

resource "aws_secretsmanager_secret_version" "nats_issuer_seed" {
  secret_id     = aws_secretsmanager_secret.nats_issuer_seed.id
  secret_string = random_id.nats_issuer_seed.hex
}
```

```yaml
collector:
  nats:
    issuerSeed:
      format: secret
      externalSecret:
        enabled: true
        secret: cost-collector/nats-issuer-seed
  externalSecrets:
    region: eu-west-1
    serviceAccount:
      annotations:
        eks.amazonaws.com/role-arn: arn:aws:iam::111111111111:role/cost-collector-esm  # secretsmanager:GetSecretValue on the seed
```

### Storage, prices and APIs

| What | Values |
|---|---|
| ClickHouse | `collector.clickhouse.url`, `collector.clickhouse.existingSecret` (serve user), `collector.clickhouse.migrate.existingSecret` (DDL user) |
| EC2 prices | `collector.pricing.enabled`, `collector.pricing.regions`. The spot job needs an [IAM role](#iam-role-for-the-spot-prices). |
| Analytics API (Grafana) | `collector.analyticsApi.enabled`, `collector.analyticsApi.auth.*` |
| Data API (UI) | `collector.dataApi.enabled`, `collector.dataApi.auth.*` |
| API base path | `collector.http.apiBasePath` (flag `--http-api-base-path`, default `/api/v1`): the analytics API is under `<base>/analytics`, the data API under `<base>/data`. The Swagger UI stays at `/api/docs` and shows the base path. Change it when one host serves several APIs, for example `/cost-collector/v1`. |
| API docs | `collector.http.apiDocsEnabled` (flag `--http-api-docs-enabled`, default `true`): serve the Swagger UI at `/api/docs` and the OpenAPI document at `/api/docs/swagger.json` without auth. Set `false` to hide them. |

All values have comments in [`values.yaml`](charts/cost-collector/values.yaml). Grafana dashboards: [deploy/grafana](deploy/grafana/README.md).

#### IAM role for the spot prices

The spot job reads prices with the AWS identity of the pod (IRSA). Create a role with this policy:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": ["ec2:DescribeSpotPriceHistory", "ec2:DescribeAvailabilityZones"],
    "Resource": "*"
  }]
}
```

Put the role ARN on the ServiceAccount of the pod that runs the jobs: `agent.serviceAccount.annotations` in mode `local-grpc`, else `collector.serviceAccount.annotations`:

```bash
--set 'collector.serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::111111111111:role/cost-collector-pricing'
```

The on-demand job uses the public AWS price list and needs no permission.

Read the cost of last week by namespace (token with role `cost-reader`):

```bash
curl -H "Authorization: Bearer $TOKEN" \
  "https://cost.example.com/api/v1/analytics/allocation?from=2026-12-07T00:00:00Z&to=2026-12-14T00:00:00Z&aggregate=namespace"
```

## Security

Each entry point has its own verifier: ingest (agents, role `cost-agent`), analytics API (role `cost-reader`) and data API (role `cost-user`). Each verifier uses one of two modes. The token gives the tenants. An agent writes only to its own tenant. A client reads only its own tenants.

### Option A: jwt (default)

The collector checks the JWT signature with the JWK set of your identity provider. It also checks `exp`, `iss`, `aud`, the tenant claim (`tenant_id`) and the role claim (`role`).

```yaml
collector:
  ingest:
    auth:
      jwks:
        url: https://issuer.example.com/.well-known/jwks.json
      issuer: https://issuer.example.com
      audience: cost-collector
```

For development: `cost-collector jwks generate` makes a key pair, and `cost-collector token sign` makes a token.

### Option B: custom authorizer

The collector sends the token to your gRPC service (`cost.authz.v1.AuthorizerService/Authorize`). The service answers ALLOW with the tenants, or DENY. The collector caches the answer. An error or a timeout rejects the request (fail closed).

```yaml
collector:
  ingest:
    auth:
      mode: custom
  authorizer:
    address: dns:///authz.auth.svc:50051
    tokenSecret:
      name: cost-collector-authorizer   # shared secret, key "token"
```

<p align="center"><img src=".github/assets/custom-authorizer.svg" alt="Custom authorizer check: Verify, decision cache, Authorize call, and the answer to the caller" width="100%"></p>

Start from [`authorizer.proto`](proto/cost/authz/v1/authorizer.proto) and the fake in [`test/e2e/authorizer`](test/e2e/authorizer/main.go).

In option 3, NATS asks the collector to check the agent login (auth callout). The agent can then publish only to `cost.agent.v1.data.<tenant>`.

## Development

Needs [mise](https://mise.jdx.dev) and Docker. Run `mise install` once.

| Task | What it does |
|---|---|
| `mise run build` | Build both binaries into `./build` |
| `mise run test` | Unit tests |
| `mise run lint` | Lint Go, the chart and the proto files |
| `mise run generate` | Generate the code from the proto files and the Swagger document |
| `mise run deploy` / `undeploy` | Install / remove the chart in a local kind cluster |
| `mise run e2e:test` | End-to-end tests in kind |
| `mise run test:clickhouse` | ClickHouse integration tests |

Write a failing test first. Keep cluster-specific scripts and secrets in `deploy/local/`, `mise.local.toml` or `.envrc` (git-ignored).

## Contributing

Issues and pull requests are welcome. Open an issue first for a large change. Keep pull requests small, add tests, and run `mise run lint` and `mise run test`. Report a security problem privately: use **Security → Report a vulnerability** on GitHub, not a public issue.

## Release

A tag `vX.Y.Z` publishes `ghcr.io/lablabs/cost-agent`, `ghcr.io/lablabs/cost-collector` and the chart `oci://ghcr.io/lablabs/charts/cost-collector`. Renovate keeps the dependencies up to date.

## License

[Apache License 2.0](LICENSE). Copyright 2026 Labyrinth Labs.
