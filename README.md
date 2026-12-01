# cost-collector

Kubernetes cost inventory for the Lablabs platform.

- **cost-agent** runs in a customer cluster. It watches Nodes and Pods. It logs one record for each change that is relevant for cost. It has read-only access to the cluster.
- **cost-collector** runs centrally. It will receive and analyse the data that the agents send.

Both binaries ship in one image, `ghcr.io/lablabs/cost-collector`, and one Helm chart, `oci://ghcr.io/lablabs/cost-collector/cost-collector`.

> **Status: first step.** The agent only logs a record for each Pod and Node change that is relevant for cost (added, updated, removed). The collector only serves `/healthz` and `/readyz`. The agent does not send data to the collector yet.

## Install in a cluster

Install both components:

```bash
helm upgrade --install cost-collector oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-collector --create-namespace
```

Install the agent only (for example in a customer cluster):

```bash
helm upgrade --install cost-agent oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-agent --create-namespace \
  --set collector.enabled=false
```

Read the agent records:

```bash
kubectl -n cost-collector logs -f -l app.kubernetes.io/component=agent
```

Each record is one JSON log line:

```json
{"level":"info","logger":"records","msg":"pod record","change":"updated","changed":["phase","started_at"],"uid":"7c1e0a52-3f64-4b0e-9a57-0d1f2a6b8c11","namespace":"shop","name":"api-5d8f-x2k9q","node_name":"kind-worker","phase":"Running","created_at":"2026-12-01T10:00:00Z","started_at":"2026-12-01T10:00:01Z","deleted_at":""}
```

## Configuration

### Helm values

| Value | Default | Description |
|---|---|---|
| `agent.enabled` | `true` | Deploy cost-agent. |
| `agent.leaderElection` | `true` | Enable leader election. |
| `agent.log.level` | `info` | `debug`, `info`, `error`, or an integer. |
| `agent.log.encoder` | `json` | `json` or `console`. |
| `collector.enabled` | `true` | Deploy cost-collector. |
| `collector.service.port` | `8080` | Port of the HTTP server. |
| `collector.log.level` | `info` | `debug`, `info`, `warn`, `error`. |
| `image.fullNameOverride` | `""` | Full image reference, for example for a private registry. |

See [`charts/cost-collector/values.yaml`](charts/cost-collector/values.yaml) for all values.

### Command line

Both apps use the same rules:

- Flags are long and use `--`, for example `--leader-elect=false`.
- Each flag can also come from an environment variable: the app prefix plus the flag name in upper case, with `-` replaced by `_`. For example `--zap-log-level` comes from `COST_AGENT_ZAP_LOG_LEVEL`.
- A flag on the command line wins over the environment variable. The environment variable wins over the default.
- `<app> version` prints the version. `<app> --help` and `<app> <command> --help` list all flags.

### cost-agent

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
| `--transport` | `none` | How the agent sends data: `none` or `grpc`. |
| `--collector-endpoint` | empty | gRPC target of the collector. Required for `--transport=grpc`. |
| `--collector-tls` | `false` | Use TLS for the collector connection. Not allowed with a `unix://` endpoint. |
| `--collector-ca-file` | empty | CA bundle that verifies the collector certificate. Requires `--collector-tls`. |
| `--collector-token-file` | empty | File that holds the JWT for the collector. |
| `--cluster-name` | empty | Display name of the cluster. |
| `--send-interval` | `30s` | Time between two sends of the inventory. |
| `--zap-devel`, `--zap-encoder`, `--zap-log-level`, `--zap-stacktrace-level`, `--zap-time-encoding` | | Log settings of controller-runtime. |

### cost-collector

```text
cost-collector serve     start the HTTP server
cost-collector dev-token print an unsigned development token
cost-collector version   print the version
```

Env prefix: `COST_COLLECTOR_`.

| Flag | Scope | Default | Description |
|---|---|---|---|
| `--log-level` | all commands | `info` | `debug`, `info`, `warn`, `error`. |
| `--log-format` | all commands | `json` | `json` or `text`. |
| `--listen-address` | `serve` | `:8080` | HTTP server address. |
| `--shutdown-timeout` | `serve` | `15s` | Graceful shutdown timeout. |
| `--grpc-listen` | `serve` | none | gRPC listener: `tcp://<host>:<port>` (auth `token` by default) or `unix://<absolute path>` (auth `none` by default). Add `?auth=token\|none` to change the auth mode. Repeat the flag for more listeners. No flag means no gRPC server. The env variable `COST_COLLECTOR_GRPC_LISTEN` takes one spec. |
| `--tenant-id` | `dev-token` | | Tenant ID in the token. Required. |
| `--ttl` | `dev-token` | `0` | Token lifetime. `0` means no `exp` claim. |

## Development

Install [mise](https://mise.jdx.dev), then run `mise install` in the repo root. It installs Go, golangci-lint, Helm, kubectl, kind, k9s and the AWS CLI at the pinned versions.

| Task | Description |
|---|---|
| `mise run test` | Unit tests. No cluster needed. |
| `mise run test:e2e` | E2E tests in a kind cluster. Needs Docker. `SKIP_CLEANUP=true` keeps the cluster. |
| `mise run build` | Build both binaries into `./build`. |
| `mise run lint` | golangci-lint and helm lint. |
| `mise run image:build` | Build the image `$IMG`. |
| `mise run kind:deploy` | Create a kind cluster and install the chart for manual testing. |

`mise tasks` lists all tasks.

Run the agent locally against your current kubeconfig context:

```bash
mise run build
./build/cost-agent --leader-elect=false --zap-devel
```

## Release

Push a tag `vX.Y.Z`. The `release` workflow builds the multi-arch image `ghcr.io/lablabs/cost-collector:vX.Y.Z` and pushes the Helm chart with the same version to `oci://ghcr.io/lablabs/cost-collector`.
