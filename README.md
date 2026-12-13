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
  --set agent.enabled=false \
  --set collector.ingest.auth.jwks.url=https://platform.example.com/.well-known/jwks.json
```

Install the agent in a customer cluster (mode `remote-grpc`):

```bash
helm upgrade --install cost-agent oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-agent --create-namespace \
  --set mode=remote-grpc \
  --set collector.enabled=false \
  --set agent.transport.collectorEndpoint=dns:///cost.example.com:443 \
  --set agent.transport.tls=true \
  --set agent.tenantId=acme \
  --set agent.clusterName=prod-eu \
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
  --set collector.nats.issuerSeed.existingSecret=cost-collector-issuer \
  --set collector.ingest.auth.jwks.url=https://platform.example.com/.well-known/jwks.json
```

Install the agent in a customer cluster (mode `remote-nats`):

```bash
helm upgrade --install cost-agent oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-agent --create-namespace \
  --set mode=remote-nats \
  --set collector.enabled=false \
  --set agent.transport.natsUrl=wss://nats.example.com:443 \
  --set agent.tenantId=acme \
  --set agent.clusterName=prod-eu \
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

Create a development key pair and a signed token for the agent:

```bash
cost-collector jwks generate --private-out private.jwks.json --public-out public.jwks.json
cost-collector token sign --jwks private.jwks.json --tenant-id <tenant>
```

The collector checks the signature with the public JWK set (`--auth-ingest-jwks-file`). Use these commands only for development. Install the public set in the collector and the token in the agent:

```bash
helm upgrade --install cost-collector oci://ghcr.io/lablabs/cost-collector/cost-collector \
  --namespace cost-collector --create-namespace \
  --set mode=remote-grpc --set agent.enabled=false \
  --set-file collector.ingest.auth.jwks.value=public.jwks.json
kubectl -n cost-agent create secret generic cost-agent-token \
  --from-literal=token="$(cost-collector token sign --jwks private.jwks.json --tenant-id <tenant>)"
```

Create a development issuer seed for `remote-nats` and store it in a Secret:

```bash
kubectl -n cost-collector create secret generic cost-collector-issuer \
  --from-literal=seed="$(cost-collector dev-issuer-seed)"
```

## Upgrade to 0.5.0

Chart 0.5.0 splits the HTTP API into two APIs. Each API has its own token verifier:

- The analytics API (Grafana, services) is under `/api/v1/analytics/`. Its values are `collector.analyticsApi.*`. Its flags are `--analytics-api-enabled` and `--auth-analytics-api-*`. The default role is `cost-reader`.
- The data API (UI) is under `/api/v1/data/`. Its values are `collector.dataApi.*`. Its flags are `--data-api-enabled` and `--auth-data-api-*`. The default role is `cost-user`.
- The old values `collector.api.*`, the flags `--api-enabled` and `--api-auth-*`, and the path `/api/v1/whoami` are removed. Move `collector.api.*` to `collector.analyticsApi.*`.
- Two enabled verifiers must not accept the same tokens. The chart and the collector fail when two verifiers have the same JWK set source, issuer, audience and required role.
- All ExternalSecrets of the chart share one SecretStore. Its values are `collector.externalSecrets.*`. Move `collector.clickhouse.externalSecret.region`, `.refreshInterval` and `.serviceAccount` to `collector.externalSecrets.region`, `.refreshInterval` and `.serviceAccount`.

## Upgrade to 0.4.0

Chart 0.4.0 verifies the agent tokens:

- In `remote-grpc` and `remote-nats`, the collector needs a public JWK set (`collector.ingest.auth.jwks.*`). The chart fails without one.
- The collector rejects unsigned tokens. Sign a new agent token with your key, or for development with `cost-collector token sign`, and replace the agent token Secret.
- The token must have the role `cost-agent` (`collector.ingest.auth.requiredRole`) and an `exp` claim.

`local-grpc` renders the same objects as in 0.3.0.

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
| `--collector-token-file` | empty | File that holds the token for the collector (a JWT in mode `jwt`, an opaque token in mode `custom`). Required for `--transport=nats`. |
| `--tenant-id` | empty | Tenant ID of the agent. It sets the NATS subject `cost.agent.v1.data.<tenant>`. Required with `--collector-token-file`. It must not contain `.`, `*`, `>`, whitespace or control characters. Without a token file, the tenant is `local`. The agent does not read the token. |
| `--cluster-name` | empty | Display name of the cluster, at most 128 characters. Required with `--collector-token-file`. The agent sends it in every report chunk. |
| `--pod-label-exclude` | `*-hash`, `pod-template-generation`, `controller-uid`, `batch.kubernetes.io/controller-uid`, `job-name`, `batch.kubernetes.io/job-name`, `statefulset.kubernetes.io/pod-name`, `apps.kubernetes.io/pod-index` | Glob patterns of the pod label keys that the agent does not send. `*` matches any characters, also `/`. `?` matches one character. Repeat the flag or use a comma list. A value replaces the default list. An empty value (`--pod-label-exclude=`) sends all labels. These keys have a value per rollout, job run or pod, so they cannot group cost. |
| `--ready-failure-threshold` | `5` | Number of failed sends in a row that make the readiness check `collector` fail. At least 1. The agent has this check only with `--collector-token-file` or `--nats-url`. One accepted report resets the counter. The check error names the class of the last failure: `collector rejected the token` or `collector not reachable`. Over NATS the agent cannot tell a rejected token from an authorizer outage; both count as `token_rejected`. Check the collector log line `login rejected` and its reason. `/healthz` does not use this check. |
| `--report-window` | `15m` | Length of one report window. The leader sends a report at each window end. At least `1s`, whole seconds, and it must divide one hour exactly (3600 s % window = 0), so windows align to the hour. Production: `5m`, `10m`, `15m`, `30m` or `60m`. Tests use `10s`. |
| `--report-backfill-windows` | `1` | Number of complete windows before the start that the agent reports from the live objects. 0 to 8. |
| `--zap-devel`, `--zap-encoder`, `--zap-log-level`, `--zap-stacktrace-level`, `--zap-time-encoding` | | Log settings of controller-runtime. |

### cost-collector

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
| `--pricing-enabled` | `serve` | `false` | Turn on the EC2 price jobs. Needs `--pricing-regions` and `--clickhouse-url`. See [EC2 price jobs](#ec2-price-jobs). |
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

The data API rules (token, tenant path, errors, Swagger UI at `/api/docs/`) are in [docs/protocol/http-apis.md](docs/protocol/http-apis.md).

The cost allocation endpoints (`/api/v1/analytics/allocation`) are on the analytics API. The cost model is in [docs/protocol/cost-model.md](docs/protocol/cost-model.md). The Grafana dashboard and its setup are in [deploy/grafana](deploy/grafana/README.md).

### ClickHouse

When `--clickhouse-url` is set, `serve` stores each report in the tables `pod_usage`, `node_usage`, `namespace_info` and `report_log`. The EC2 price jobs use the same settings and write to `ec2_spot_prices` and `ec2_ondemand_prices` (see [EC2 price jobs](#ec2-price-jobs)). The migrations create all six tables. The design is in [`docs/superpowers/specs/2026-12-03-clickhouse-storage-design.md`](docs/superpowers/specs/2026-12-03-clickhouse-storage-design.md).

The command `cost-collector migrate` manages the schema:

- `migrate up` applies the pending files. It creates the database when it is missing. It needs the DDL user.
- `migrate status` prints each file and its state. It does not create the database. When the database is missing, it prints every file as pending. It needs `SELECT` on `system.databases`, `system.tables` and `<db>.goose_db_version`. The DDL user has these grants.
- `migrate down` undoes the last file. It needs the DDL user. Use it only for development and tests. In production, fix a bad change with a new `up` file.

The chart runs `migrate up` as the init container `migrate` before each collector pod starts. With N replicas, N init containers run in parallel. `migrate up` takes the fast path when no file is pending: one `SELECT`, no lock. Otherwise it takes the lock table `_migration_lock`, so only one pod applies the files. A lock older than 10 minutes is stale and a new pod removes it. A failed migration stops the new pods. During a rolling update, the old pods keep serving.

The init container ties the start of a pod to ClickHouse. A pod that starts or restarts while ClickHouse is not reachable waits in its init container (`Init:CrashLoopBackOff`) until ClickHouse is back. In `local-grpc`, this also blocks the agent of that pod. Running pods are not affected. To remove this coupling, set `collector.clickhouse.migrate.enabled=false` and run `cost-collector migrate up` by hand before each release.

To turn storage on for a running release, upgrade it with `collector.clickhouse.url`. During the rollout, old pods still acknowledge reports without storing them. The windows that they acknowledge are not stored.

Rule: a release makes only additive changes (for example `ADD COLUMN ... DEFAULT ...`). During a rolling update, old pods still write to the new schema. A drop or rename comes in a later release.

Use two ClickHouse users:

| User | Grants | Used by |
|---|---|---|
| DDL user (`collector.clickhouse.migrate.existingSecret`) | `CREATE DATABASE`, `CREATE TABLE`, `ALTER`, `DROP TABLE`, `INSERT`, `SELECT` on `<db>.*`, and `SELECT` on `system.tables` | init container `migrate` |
| Serve user (`collector.clickhouse.existingSecret`) | `INSERT`, `SELECT` on `<db>.*` | container `cost-collector` |

### EC2 price jobs

With `--pricing-enabled` (Helm: `collector.pricing.enabled=true`), the collector runs two jobs. The job runner on the embedded NATS server starts them on their schedules:

- `spot-prices` loads the EC2 spot price history of each region in `--pricing-regions`. It calls the EC2 API.
- `ondemand-prices` loads the EC2 on-demand list prices from the public AWS Price List bulk files. It needs no AWS credentials.

Both jobs write to ClickHouse. A failed job does not stop the collector. The runner tries the job again later.

ClickHouse:

- The jobs use the same `--clickhouse-*` settings as the report storage (see [ClickHouse](#clickhouse)). They write to the tables `ec2_spot_prices` and `ec2_ondemand_prices` in `--clickhouse-database` (default `k8s_cost`).
- `cost-collector migrate up` creates the price tables (migrations `0002` and `0003`). The chart runs it in the init container `migrate`. The jobs do not create tables, so the serve user needs only `INSERT` and `SELECT`.
- Put no credentials in `--clickhouse-url`. Use `--clickhouse-username` or `--clickhouse-username-file`, and `--clickhouse-password-file`. In the chart, set `collector.clickhouse.existingSecret`.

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
| `mise run test:clickhouse` | ClickHouse integration tests of the report store, the price store and the node cost in a Docker container (`$CLICKHOUSE_IMAGE`). Needs Docker. |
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
