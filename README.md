# cost-collector

Kubernetes cost inventory for the Lablabs platform.

- **cost-agent** runs in a customer cluster. It watches Nodes and Pods. It logs one record for each change that is relevant for cost. It has read-only access to the cluster.
- **cost-collector** runs centrally. It will receive and analyse the data that the agents send.

Each binary ships in its own image, `cost-agent` and `cost-collector`. One Helm chart, `oci://ghcr.io/lablabs/cost-collector/cost-collector`, installs both. The chart pulls `ghcr.io/lablabs/cost-agent` and `ghcr.io/lablabs/cost-collector` by default. The files in [`deploy/`](deploy/README.md) override them with the ECR images.

> **Status: first step.** The agent logs a record for each Pod and Node change that is relevant for cost (added, updated, removed). At each window end it sends a windowed report to the collector over gRPC or NATS. The collector serves `/healthz` and `/readyz`, accepts the gRPC `Report` call or runs an embedded NATS server, and logs each report.

## Install in a cluster

Install both components in one pod (mode `local-grpc`, the default):

```bash
helm upgrade --install cost-collector oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-collector --create-namespace
```

Install the collector centrally (mode `remote-grpc`):

```bash
helm upgrade --install cost-collector oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-collector --create-namespace \
  --set mode=remote-grpc \
  --set agent.enabled=false
```

Install the agent in a customer cluster (mode `remote-grpc`):

```bash
helm upgrade --install cost-agent oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-agent --create-namespace \
  --set mode=remote-grpc \
  --set collector.enabled=false \
  --set agent.transport.collectorEndpoint=dns:///cost.example.com:443 \
  --set agent.transport.tls=true \
  --set agent.token.existingSecret=cost-agent-token
```

Read the agent records in mode `local-grpc`:

```bash
kubectl -n cost-collector logs -f -l app.kubernetes.io/component=local -c cost-agent
```

Install the collector centrally with embedded NATS (mode `remote-nats`, three NATS nodes):

```bash
helm upgrade --install cost-collector oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-collector --create-namespace \
  --set mode=remote-nats \
  --set agent.enabled=false \
  --set collector.replicaCount=3 \
  --set collector.nats.issuerSeed.existingSecret=cost-collector-issuer
```

Install the agent in a customer cluster (mode `remote-nats`):

```bash
helm upgrade --install cost-agent oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-agent --create-namespace \
  --set mode=remote-nats \
  --set collector.enabled=false \
  --set agent.transport.natsUrl=wss://nats.example.com:443 \
  --set agent.token.existingSecret=cost-agent-token
```

In modes `remote-grpc` and `remote-nats`, use the label `app.kubernetes.io/component=agent`.

Each record is one JSON log line:

```json
{"level":"info","logger":"records","msg":"pod record","change":"updated","changed":["phase","started_at"],"uid":"7c1e0a52-3f64-4b0e-9a57-0d1f2a6b8c11","namespace":"shop","name":"api-5d8f-x2k9q","node_name":"kind-worker","phase":"Running","created_at":"2026-12-01T10:00:00Z","started_at":"2026-12-01T10:00:01Z","deleted_at":""}
```

## Deployment modes

The Helm value `mode` selects the topology. `agent.enabled` and `collector.enabled` select the components of an install.

| Mode | Agent | Collector | Link |
|---|---|---|---|
| `local-grpc` (default) | Container in the collector pod. One Deployment, two containers. | Same pod. One NATS node with its store on an `emptyDir` (`/data/nats`). | `unix:///run/cost/grpc.sock` on a shared `emptyDir`. No auth. |
| `remote-grpc` | Deployment. Agent install: `collector.enabled=false`. | StatefulSet with a persistent volume per pod. Each pod is one embedded NATS node with JetStream, without a client port. Collector install: `agent.enabled=false`. Headless Service (port `cluster`) for the routes. Service port `grpc` (h2c). Optional Ingress and optional Gateway API `GRPCRoute`. PodDisruptionBudget. | `agent.transport.collectorEndpoint`. Token from a Secret. |
| `remote-nats` | Deployment. Agent install: `collector.enabled=false`. | StatefulSet with a persistent volume per pod. Each pod is one embedded NATS node with JetStream. Collector install: `agent.enabled=false`. Headless Service (port `cluster`) for the routes. Service `<fullname>-collector-nats` with ports `client` and `websocket`. ClusterIP Service `<fullname>-collector-nats-monitor` with port `monitor`. Optional Ingress for the WebSocket port. PodDisruptionBudget. | `agent.transport.natsUrl`. Token from a Secret. |

Rules:

- In `local-grpc`, both components must be enabled. The chart fails otherwise.
- In `local-grpc`, the pod uses the agent ServiceAccount. Pod-level settings (security context, `nodeSelector`, `tolerations`, `affinity`) come from the `collector` values. `collector.service.port`, `agent.health.port` and `agent.metrics.port` must differ.
- Every mode runs the embedded NATS server for the jobs (stream `COST_JOBS`). The collector needs a writable `/data/nats`. The chart gives it an `emptyDir` in `local-grpc` and a PVC (`collector.nats.persistence`) in the StatefulSet modes.
- In `remote-grpc`, an enabled agent needs `agent.transport.collectorEndpoint` and a token (`agent.token.value` or `agent.token.existingSecret`). The chart mounts the token at `/var/run/cost-agent/token`.
- In `remote-nats`, an enabled agent needs `agent.transport.natsUrl` and a token. The URL must use `nats://`, `ws://` or `wss://` and must not contain user info. A `wss://` URL enables TLS. The embedded NATS server has no `tls://` listener, so the chart rejects a `tls://` URL. `agent.transport.tls` is not used.
- In `remote-nats`, an enabled collector needs the callout issuer seed (`collector.nats.issuerSeed.value` or `collector.nats.issuerSeed.existingSecret`). All pods use the same seed.
- In `remote-grpc`, a collector with `collector.replicaCount` greater than 1 needs the issuer seed too: the route password comes from the seed. The pods then form one NATS cluster for the jobs.
- In `remote-grpc` and `remote-nats`, the chart computes one `--nats-routes` for each pod from `collector.replicaCount` and the headless Service. With one pod, the chart sets no routes. `collector.nats.streamReplicas` must be 1, 3 or 5 and not larger than `collector.replicaCount`. Use an odd `collector.replicaCount`.
- In `remote-nats`, rotating the issuer seed needs a short outage. The route password comes from the seed, so a rolling update stalls. Restart all collector pods at the same time: scale the StatefulSet to 0 and back, or delete all collector pods. The `checksum/issuer-seed` annotation tracks only `issuerSeed.value`, not the content of `existingSecret`. See [docs/protocol/nats.md](docs/protocol/nats.md#rotate-the-issuer-seed).
- In `remote-grpc` and `remote-nats`, a change of `collector.replicaCount` from 1 to 3 or 5 is not an in-place migration: the standalone JetStream store becomes a clustered store. Plan for the loss of unconsumed messages. The collector applies a new stream replica count at start.
- In `remote-grpc` and `remote-nats`, an even `collector.replicaCount` works, but it gives no extra fault tolerance. The install notes print a warning.
- The collector HTTP server has a Service in every mode and an optional Ingress (`collector.http.ingress`).
- `charts/cost-collector/ci/` has one values file for each install. `mise run helm:template` renders each file into `build/helm/<name>.yaml`.

Create a development token for the agent:

```bash
cost-collector dev-token --tenant-id <tenant>
```

The token has no signature. Use it only for development.

Create a development issuer seed for `remote-nats` and store it in a Secret:

```bash
kubectl -n cost-collector create secret generic cost-collector-issuer \
  --from-literal=seed="$(cost-collector dev-issuer-seed)"
```

## Upgrade: embedded NATS in every mode

The collector always runs an embedded NATS server for the jobs. Read these changes before you upgrade:

- In `remote-grpc`, the collector is a StatefulSet. It replaces the collector Deployment. Helm deletes the old Deployment and creates the StatefulSet, so the collector has a short outage. The agents keep their reports in the queue and send them again.
- In `remote-grpc`, a StatefulSet with one replica has no surge. Each `helm upgrade` stops the collector pod before the new pod starts. Ingest has a short outage at each rollout. The agents queue their reports, so no data is lost.
- In `remote-grpc`, each collector pod gets a PVC (`collector.nats.persistence`, default `1Gi`). The cluster needs a default StorageClass, or set `collector.nats.persistence.storageClassName`. When you uninstall the release, the PVCs stay. Delete them yourself.
- In `remote-grpc` with `collector.replicaCount` greater than 1, set the issuer seed (`collector.nats.issuerSeed.value` or `collector.nats.issuerSeed.existingSecret`). The chart fails without it.
- In `local-grpc`, the pod gets an `emptyDir` volume `nats-store` at `/data/nats`.

## Upgrade to 0.3.0

Chart 0.3.0 adds the mode `remote-nats`. It also splits the image:

- The agent and the collector have separate images. Each image holds one binary.
- `image.repository` and `image.fullNameOverride` are removed. The chart fails when you set them. Use `agent.image.repository` and `collector.image.repository`, or `agent.image.fullNameOverride` and `collector.image.fullNameOverride`.
- The default images are `ghcr.io/lablabs/cost-agent` and `ghcr.io/lablabs/cost-collector`. `image.registry` and `image.tag` apply to both.

Apart from the images, the modes `local-grpc` and `remote-grpc` render the same objects as in 0.2.0.

## Upgrade from 0.1.x

Chart 0.2.0 changes the default topology. Read these changes before you upgrade:

- The default `mode` is `local-grpc`. It replaces the two Deployments (agent and collector) with one Deployment. Its pod has both containers.
- The agent metrics port changes from `8080` to `8082` (`agent.metrics.port`). Update your scrape configs and NetworkPolicies.
- An agent-only install (`collector.enabled=false`) now needs `mode: remote-grpc`, `agent.transport.collectorEndpoint` and a token (`agent.token.value` or `agent.token.existingSecret`). The chart fails without them. See [Install in a cluster](#install-in-a-cluster).

## Configuration

### Helm values

| Value | Default | Description |
|---|---|---|
| `mode` | `local-grpc` | Topology: `local-grpc`, `remote-grpc` or `remote-nats`. See [Deployment modes](#deployment-modes). |
| `agent.enabled` | `true` | Deploy cost-agent. |
| `agent.leaderElection` | `true` | Enable leader election. |
| `agent.log.level` | `info` | `debug`, `info`, `error`, or an integer. |
| `agent.log.encoder` | `json` | `json` or `console`. |
| `agent.metrics.port` | `8082` | Prometheus metrics port of the agent. |
| `agent.clusterName` | `""` | Display name of the cluster (`--cluster-name`). |
| `agent.transport.collectorEndpoint` | `""` | gRPC target of the collector (`remote-grpc`), for example `dns:///cost.example.com:443`. |
| `agent.transport.tls` | `false` | Use TLS for the collector connection (`remote-grpc`). In `remote-nats`, use a `wss://` `natsUrl`. |
| `agent.transport.natsUrl` | `""` | NATS URL of the collector (`remote-nats`): `nats://`, `ws://` or `wss://<host>:<port>`, without user info. For example `nats://cost-collector-collector-nats.cost:4222` or `wss://nats.example.com:443`. |
| `agent.transport.caSecret.name` | `""` | Secret with a CA bundle for the collector certificate. Needs `agent.transport.tls=true` (`remote-grpc`) or a `wss://` `natsUrl` (`remote-nats`). |
| `agent.transport.caSecret.key` | `ca.crt` | Key of the CA bundle in the Secret. |
| `agent.report.window` | `15m` | Length of one report window (`--report-window`). At least `1s`, whole seconds, and it must divide one hour exactly. Production: `5m`, `10m`, `15m`, `30m` or `60m`. |
| `agent.report.backfillWindows` | `1` | Number of complete windows that the agent reports at start (`--report-backfill-windows`), 0 to 8. |
| `agent.token.value` | `""` | JWT for the collector (`remote-grpc`, `remote-nats`). The chart creates a Secret from it. |
| `agent.token.existingSecret` | `""` | Existing Secret with the JWT. It replaces `agent.token.value`. |
| `agent.token.key` | `token` | Key of the JWT in the Secret. |
| `agent.hostAliases` | `[]` | Extra `/etc/hosts` entries of the agent pod (the local pod in `local-grpc`). Use it when DNS cannot resolve the collector host. |
| `collector.enabled` | `true` | Deploy cost-collector. |
| `collector.replicaCount` | `1` | Number of collector pods (`remote-grpc`, `remote-nats`). Each pod is one NATS node: use 1, 3 or 5. In `remote-grpc`, more than 1 needs the issuer seed. `local-grpc` always runs one pod and ignores `collector.replicaCount` and `agent.replicaCount`. |
| `collector.service.port` | `8080` | Port of the HTTP server. |
| `collector.log.level` | `info` | `debug`, `info`, `warn`, `error`. |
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
| `collector.pricing.enabled` | `false` | Turn on the EC2 price jobs (all modes). Needs `collector.pricing.regions` and `collector.clickhouse.url`. See [EC2 price jobs](#ec2-price-jobs). |
| `collector.pricing.regions` | `[]` | AWS regions to load prices for, for example `[eu-west-1]`. |
| `collector.pricing.spot.schedule` | `0 5 * * * *` | Cron schedule of the spot price job: 6 fields with seconds first. |
| `collector.pricing.spot.initialLookback` | `24h` | Start point of the spot price job when the store has no spot price for a region. Max `2160h` (90 days). |
| `collector.pricing.spot.productDescriptions` | `[Linux/UNIX]` | Spot product descriptions to load. |
| `collector.pricing.onDemand.schedule` | `0 0 */6 * * *` | Cron schedule of the on-demand price job: 6 fields with seconds first. |
| `collector.pricing.onDemand.operatingSystems` | `[Linux]` | Operating systems of the on-demand prices. |
| `collector.pricing.onDemand.baseUrl` | `https://pricing.us-east-1.amazonaws.com` | Base URL of the AWS Price List bulk files. |
| `collector.pricing.ec2Endpoint` | `""` | EC2 API endpoint URL. Empty means the AWS endpoint of each region. |
| `collector.pricing.jobTimeout` | `30m` | Maximum run time of one price job. |
| `collector.clickhouse.url` | `""` | ClickHouse native protocol URL without user info, for example `clickhouse://clickhouse:9000`. Required with `collector.pricing.enabled=true`. |
| `collector.clickhouse.database` | `cost` | Database of the price tables. The database must exist. The collector creates the tables. |
| `collector.clickhouse.username` | `default` | ClickHouse user name. |
| `collector.clickhouse.passwordSecret.name` | `""` | Existing Secret with the ClickHouse password. The chart mounts it read-only at `/etc/cost-collector/clickhouse/password` and sets `--clickhouse-password-file`. Empty means no password. |
| `collector.clickhouse.passwordSecret.key` | `password` | Key of the password in the Secret. |
| `collector.pdb.enabled` | `true` | Create a PodDisruptionBudget (`maxUnavailable: 1`) for the collector StatefulSet (`remote-grpc`, `remote-nats`). It is useful only with more than one pod. |
| `collector.podSecurityContext` | non-root, `RuntimeDefault` seccomp | Pod security context of the collector. In `remote-grpc` and `remote-nats` the chart adds `fsGroup: 65532` when it is not set, so the pod can write to `/data`. |
| `image.registry` | `ghcr.io` | Registry of both images. |
| `image.tag` | chart `appVersion` | Tag of both images. |
| `image.pullPolicy` | `IfNotPresent` | Pull policy of both images. |
| `agent.image.repository` | `lablabs/cost-agent` | Repository of the cost-agent image in `image.registry`. |
| `agent.image.fullNameOverride` | `""` | Full cost-agent image reference. It replaces `image.registry`, the repository and `image.tag`. |
| `collector.image.repository` | `lablabs/cost-collector` | Repository of the cost-collector image in `image.registry`. |
| `collector.image.fullNameOverride` | `""` | Full cost-collector image reference. It replaces `image.registry`, the repository and `image.tag`. |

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
| `--transport` | `none` | How the agent sends data: `none`, `grpc` or `nats`. With `none`, the agent only logs the records and keeps no ledger. |
| `--nats-url` | empty | NATS URL of the collector, for example `nats://collector-nats:4222` or `wss://nats.example.com:443`. Required for `--transport=nats`. Not allowed with `--transport=grpc`. Allowed schemes: `nats://`, `ws://` and `wss://`. A `wss://` URL enables TLS. A URL with user info is not allowed; the agent sends the token from `--collector-token-file`. |
| `--collector-endpoint` | empty | gRPC target of the collector. Required for `--transport=grpc`. Not allowed with `--transport=nats`. |
| `--collector-tls` | `false` | Use TLS for the gRPC collector connection (`--transport=grpc` only). Not allowed with a `unix://` endpoint. For NATS, use a `wss://` `--nats-url`. |
| `--collector-ca-file` | empty | CA bundle that verifies the collector certificate. Requires `--collector-tls` (gRPC) or a `wss://` `--nats-url` (NATS). Every URL in the list must use `wss://`. |
| `--collector-token-file` | empty | File that holds the JWT for the collector. Required for `--transport=nats`. |
| `--cluster-name` | empty | Display name of the cluster. |
| `--report-window` | `15m` | Length of one report window. The leader sends a report at each window end. At least `1s`, whole seconds, and it must divide one hour exactly (3600 s % window = 0), so windows align to the hour. Production: `5m`, `10m`, `15m`, `30m` or `60m`. Tests use `10s`. |
| `--report-backfill-windows` | `1` | Number of complete windows before the start that the agent reports from the live objects. 0 to 8. |
| `--zap-devel`, `--zap-encoder`, `--zap-log-level`, `--zap-stacktrace-level`, `--zap-time-encoding` | | Log settings of controller-runtime. |

### cost-collector

```text
cost-collector serve     start the HTTP health server, the embedded NATS server with the price jobs and the optional gRPC listeners
cost-collector dev-token print an unsigned development token
cost-collector dev-issuer-seed print a new NATS account seed for development and tests
cost-collector version   print the version
```

Env prefix: `COST_COLLECTOR_`.

| Flag | Scope | Default | Description |
|---|---|---|---|
| `--log-level` | all commands | `info` | `debug`, `info`, `warn`, `error`. |
| `--log-format` | all commands | `json` | `json` or `text`. |
| `--listen-address` | `serve` | `:8080` | HTTP server address. |
| `--shutdown-timeout` | `serve` | `15s` | Graceful shutdown timeout. See [Shutdown](#shutdown). |
| `--grpc-listen` | `serve` | none | gRPC listener: `tcp://<host>:<port>` (auth `token` by default) or `unix://<absolute path>` (auth `none` by default). Add `?auth=token\|none` to change the auth mode. Repeat the flag for more listeners. No flag means no gRPC server. The env variable `COST_COLLECTOR_GRPC_LISTEN` takes one spec. |
| `--nats-enabled` | `serve` | `false` | Open the embedded NATS server to the agents: client and WebSocket listeners, auth callout, ingest stream and consumer. The server always runs for the price jobs; without this flag it has no client port. |
| `--nats-server-name` | `serve` | empty | Unique, stable name of this NATS server. Required with `--nats-enabled` or `--nats-cluster-listen`. Empty means `cost-collector`. |
| `--nats-client-listen` | `serve` | `:4222` | NATS client port. Used only with `--nats-enabled`. |
| `--nats-websocket-listen` | `serve` | empty | NATS WebSocket port (plaintext). Empty disables it. Used only with `--nats-enabled`. |
| `--nats-cluster-name` | `serve` | `cost` | NATS cluster name. |
| `--nats-cluster-listen` | `serve` | empty | NATS route port, for example `:6222`. Empty means a single node. Required with `--nats-routes`. |
| `--nats-routes` | `serve` | none | Route URL `nats://<host>:<port>` without credentials. The collector adds the route credentials. Repeat the flag. List all nodes, including this one. |
| `--nats-store-dir` | `serve` | `/data/nats` | JetStream store directory. The server always uses it, also without `--nats-enabled`. |
| `--nats-stream-replicas` | `serve` | `1` | Replicas of the ingest stream and the job stream: 1, 3 or 5. Not larger than the node count. |
| `--nats-callout-issuer-seed-file` | `serve` | empty | File with the account NKey seed that signs callout answers and makes the route password. Required with `--nats-enabled` or `--nats-cluster-listen`. |
| `--nats-monitor-listen` | `serve` | empty | NATS HTTP monitoring port, for example `:8222`. Empty disables it. |
| `--pricing-enabled` | `serve` | `false` | Turn on the EC2 price jobs. Needs `--pricing-regions` and `--clickhouse-url`. See [EC2 price jobs](#ec2-price-jobs). |
| `--pricing-regions` | `serve` | none | AWS region to load prices for, for example `eu-west-1`. Repeat the flag or separate the regions with commas. |
| `--pricing-spot-schedule` | `serve` | `0 5 * * * *` | Cron schedule of the spot price job: 6 fields with seconds first, or `@every <duration>`. |
| `--pricing-spot-initial-lookback` | `serve` | `24h` | Start point of the spot price job when the store has no spot price for the region. Max `2160h` (90 days). |
| `--pricing-spot-product-descriptions` | `serve` | `Linux/UNIX` | Spot product descriptions to load. Repeat the flag or separate the values with commas. |
| `--pricing-ondemand-schedule` | `serve` | `0 0 */6 * * *` | Cron schedule of the on-demand price job: 6 fields with seconds first, or `@every <duration>`. |
| `--pricing-ondemand-operating-systems` | `serve` | `Linux` | Operating systems of the on-demand prices. Repeat the flag or separate the values with commas. |
| `--pricing-ondemand-base-url` | `serve` | `https://pricing.us-east-1.amazonaws.com` | Base URL of the AWS Price List bulk files (`http` or `https`). Tests set a fake server. |
| `--pricing-ec2-endpoint` | `serve` | empty | EC2 API endpoint URL (`http` or `https`). Empty means the AWS endpoint of each region. Tests set a fake server. |
| `--pricing-job-timeout` | `serve` | `30m` | Maximum run time of one price job. |
| `--clickhouse-url` | `serve` | empty | ClickHouse native protocol URL, for example `clickhouse://clickhouse:9000`. Required with `--pricing-enabled`. User info is not allowed; use `--clickhouse-username` and `--clickhouse-password-file`. |
| `--clickhouse-database` | `serve` | `cost` | Database of the price tables: letters, digits and `_`. The database must exist. The collector creates the tables. |
| `--clickhouse-username` | `serve` | `default` | ClickHouse user name. |
| `--clickhouse-password-file` | `serve` | empty | File with the ClickHouse password. Empty means no password. A file keeps the password out of the process list. |
| `--tenant-id` | `dev-token` | | Tenant ID in the token. Required. |
| `--ttl` | `dev-token` | `0` | Token lifetime. `0` means no `exp` claim. |

### EC2 price jobs

With `--pricing-enabled` (Helm: `collector.pricing.enabled=true`), the collector runs two jobs. The job runner on the embedded NATS server starts them on their schedules:

- `spot-prices` loads the EC2 spot price history of each region in `--pricing-regions`. It calls the EC2 API.
- `ondemand-prices` loads the EC2 on-demand list prices from the public AWS Price List bulk files. It needs no AWS credentials.

Both jobs write to ClickHouse. A failed job does not stop the collector. The runner tries the job again later.

ClickHouse:

- Create the database (`--clickhouse-database`, default `cost`) before you turn on the jobs. The collector creates the tables, but not the database.
- Put no credentials in `--clickhouse-url`. Use `--clickhouse-username` and `--clickhouse-password-file`. In the chart, set `collector.clickhouse.passwordSecret.name` to an existing Secret.

AWS identity:

- The spot job uses the default AWS SDK credential chain: IRSA or EKS Pod Identity in the cluster, environment variables or a profile on a workstation. It uses one account: the account of the pod identity.
- Give the role this IAM policy:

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

- Put the IRSA annotation `eks.amazonaws.com/role-arn: <role ARN>` on the ServiceAccount of the collector pod. In `local-grpc`, the pod uses the agent ServiceAccount: set `agent.serviceAccount.annotations`. In `remote-grpc` and `remote-nats`, set `collector.serviceAccount.annotations`.

Coverage limit:

- An account sees spot prices only for the AZ IDs that it can use. Some old AZ IDs (for example `use1-az3`) are closed to new accounts. A node in an AZ ID that the account cannot see gets no spot price.
- After each run, the spot job logs the AZ IDs that the account sees in each region (`spot AZ coverage`).
- Enable opt-in regions in the account once: `aws account enable-region --region-name <region>`. The job logs an error for a region that is not enabled.

### Shutdown

The agent keeps its gRPC stream open. So at shutdown the collector waits for open streams up to `--shutdown-timeout` (default `15s`). Then it closes them.
The pod `terminationGracePeriodSeconds` must be greater than `--shutdown-timeout`, or Kubernetes kills the collector before the graceful shutdown ends.
The chart uses the Kubernetes default of `30s`. If you set a longer `--shutdown-timeout` in `collector.extraArgs`, keep it below `30s`. In `remote-nats`, set `collector.nats.terminationGracePeriodSeconds` instead.

## Development

Install [mise](https://mise.jdx.dev), then run `mise install` in the repo root. It installs Go, golangci-lint, Helm, kubectl, kind, k9s and the AWS CLI at the pinned versions.

| Task | Description |
|---|---|
| `mise run test` | Unit tests. No cluster needed. |
| `mise run test:e2e` | E2E tests in a kind cluster. It installs Traefik (`TRAEFIK_CHART_VERSION`) as the ingress controller. It refuses to run when the kubectl context is not `kind-$KIND_CLUSTER`. Needs Docker. `SKIP_CLEANUP=true` keeps the cluster. |
| `mise run build` | Build both binaries into `./build`. |
| `mise run lint` | golangci-lint, helm lint (plain and with each `ci/` values file) and buf lint. |
| `mise run helm:template` | Render the chart with each `ci/` values file into `build/helm/`. |
| `mise run image:build` | Build the local images `$IMG_AGENT` and `$IMG_COLLECTOR`. |
| `mise run image:push:ecr` | Build both images and push them to ECR. Defaults: `ECR_REGISTRY=111111111111.dkr.ecr.eu-central-1.amazonaws.com`, `ECR_TAG=latest`, `PUSH_PLATFORMS=linux/amd64`. Set a variable in the shell to change it, for example `PUSH_PLATFORMS=linux/amd64,linux/arm64 mise run image:push:ecr` for a multi-arch image. Needs AWS credentials of the registry account (`AWS_CONFIG_FILE=~/.aws/config`, `AWS_PROFILE=shared`). It stops when the credentials belong to another account. |
| `mise run eks:template` | Render the chart for each EKS test mode with the ECR images into `build/eks/` and print the install steps. |
| `mise run eks:install:<mode>` | Install `local-grpc`, `remote-grpc` or `remote-nats` in the EKS test cluster (`EKS_CONTEXT`). See [deploy/README.md](deploy/README.md). |
| `mise run eks:uninstall` | Remove all EKS test releases and their namespaces. |
| `mise run kind:deploy` | Create a kind cluster and install the chart for manual testing. |

`mise tasks` lists all tasks.

Run the agent locally against your current kubeconfig context:

```bash
mise run build
./build/cost-agent --leader-elect=false --zap-devel
```

## Release

Push a tag `vX.Y.Z`. The `release` workflow builds the multi-arch images `ghcr.io/lablabs/cost-agent:vX.Y.Z` and `ghcr.io/lablabs/cost-collector:vX.Y.Z` and pushes the Helm chart with the same version to `oci://ghcr.io/lablabs/cost-collector`.
