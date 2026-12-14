# CLAUDE.md

## Description

Kubernetes cost inventory and allocation. The repository is public. Two Go applications ship in two images (one binary each) and one Helm chart:

- **cost-agent** (`cmd/cost-agent`) runs in each customer cluster. It is a read-only controller-runtime operator. It watches Nodes and Pods. It logs one record for each change that is relevant for cost.
- **cost-collector** (`cmd/cost-collector`) runs centrally. It receives the agent data over gRPC, runs scheduled price jobs and will analyse the data.

The project is at an early step. The agent logs these records and keeps them in a ledger. At the end of each window (default 15 min) it sends a windowed report to the collector. The collector serves `/healthz`, `/readyz` and the gRPC ingest API. It validates and logs each report. When `--clickhouse-url` is set, it also stores each report in ClickHouse. It also loads EC2 spot and on-demand prices into ClickHouse with scheduled jobs. Add features one at a time on top of this skeleton. The report format is in `docs/protocol/v1-message-format.md`.

## Architecture

- `internal/agent/controller` has three reconcilers: `PodReconciler`, `NodeReconciler` and `NamespaceReconciler`. The Pod and Node reconcilers build a record (`PodRecord`, `NodeRecord`) from the object. All three also write a ledger entry.
- `internal/agent/ledger` holds the entries (`PodEntry`, `NodeEntry`, `NamespaceEntry`) and the `Ledger`. `Build` makes the report chunks of one window. `internal/report` has the report ID, the validation and the log fields.
- Predicates drop updates that do not change a trigger field. Pod triggers: `nodeName`, `phase`, `deletionTimestamp` set or removed, and each change of the Pod ledger entry (labels, requests, limits). Node triggers: `providerID`, `deletionTimestamp` set or removed, and each change of the Node ledger entry (labels, capacity, allocatable).
- A known-records store keeps the last record for each namespace and name. When the uid changes, the reconciler logs `removed` for the old record and `added` for the new one. The reconciler logs a record only when it really changed. It logs `removed` together with the last record.
- The Pod record links to its Node by `node_name`. A Node change does not touch Pod entries. The edge cases and their tests are listed in `docs/protocol/cost-agent-data.md` (Step 7a).
- Cache transforms strip the fields that the agent does not use. They keep the memory small.
- To watch a new kind: add a record type, a trigger predicate, a cache transform and a reconciler. Add a read-only rule (`get/list/watch`) to `charts/cost-collector/templates/agent/rbac.yaml`.
- The `Dockerfile` has two final targets: `cost-agent` and `cost-collector` (default). Each image holds one binary. The chart has `agent.image` and `collector.image`; `image.registry` and `image.tag` are shared. The release workflow (`.github/workflows/release.yml`, tag `vX.Y.Z`) pushes both images and the chart to ghcr.io. The architecture, the deploy options, the security setup and the values and flag reference are in `README.md`. Do not add other Markdown files for now.
- **CLI: cobra + pflag in both apps, no viper.** The reasons are in `docs/research/cli-framework.md`. `cmd/<app>/main.go` only executes the root command. The command tree lives in `internal/<app>/app`:
  - `options.go`: one `Options` struct with `NewOptions` (defaults), `AddFlags` (registers flags only), `Validate` (all errors joined with `errors.Join`) and a converter to run-time config (`ManagerOptions`, `Logger`).
  - `command.go`: `NewRootCommand` built on `cliutil.NewRoot`, subcommands, and the run function. `RunE` calls `Validate` first.
- **Precedence: flag > env > default.** `cliutil.BindEnv` reads `COST_AGENT_<FLAG>` / `COST_COLLECTOR_<FLAG>` (upper case, `-` → `_`) for every flag in `PersistentPreRunE`. Do not read `os.Getenv` for settings; add a flag instead, so help, env and validation stay in one place.
- Flags are long, kebab-case and use `--`. The controller-runtime `--zap-*` and `--kubeconfig` flags come into the agent through `pflag.AddGoFlagSet` on a new `flag.FlagSet` (not `flag.CommandLine`).
- A config file (`--config`) is not supported yet. When needed, decode YAML strictly into the same `Options` and apply env and flags on top (see the research doc).
- **Protocol:** the agent sends `ReportRequest` chunks (at most 1,000 Pods each). The ack is the gRPC response or the JetStream PubAck. The proto files are in `proto/cost/v1`. The generated Go code is in `gen/go/cost/v1`. The generated API docs are in `docs/protocol/api.md`. Do not edit generated files. Run `mise run generate`. The protocol is documented in `docs/protocol/grpc.md` and `docs/protocol/nats.md`.
- **Collector storage:** `internal/collector/store` holds the settings (`Config`, from the `--clickhouse-*` flags), the row mapping (`rows.go`), the `Writer` (insert with `insert_deduplication_token` = `<tenant_id>/<report ID>`) and the goose migrations (`migrations/*.sql`, embedded). The `migrate up|down|status` command runs them. `migrate up` uses a fast path and the table lock `_migration_lock` (`lock.go`). The chart runs `migrate up` as the init container `migrate` with the DDL user. The migrations also create the price tables (`0002`, `0003`). Only additive changes in one release.
- **Auth:** each verifier has a mode: `jwt` (default) or `custom` (`--auth-ingest-mode`, `--auth-analytics-api-mode`, `--auth-data-api-mode`). In `custom`, `internal/authz` asks an external gRPC authorizer (`--authorizer-*`, one client for all verifiers, cache; see `docs/protocol/authorizer.md`). `internal/auth` is the JWT verifier core for gRPC and NATS. It checks the signature against a public JWK set from a file or an HTTPS URL (`source_file.go`, `source_url.go`, one reload loop in `source.go`). It checks `alg`, `kid`, `exp`, `nbf`, `iat`, `iss`, `aud`, the tenant claim and the role claim. Flags: `--auth-ingest-*` (see `docs/protocol/auth.md`). `jwks generate` and `token sign` in `internal/collector/app/devauth.go` are for development and tests only. `internal/identity` keeps `Identity`, `Principal` and `ValidSubjectToken`.
- **Collector HTTP APIs:** `internal/collector/api` serves two APIs on `--listen-address`: the analytics API (`/api/v1/analytics/`, Grafana and services; `--analytics-api-enabled`, `--auth-analytics-api-*`, role `cost-reader`) and the data API (`/api/v1/data/`, the UI; `--data-api-enabled`, `--auth-data-api-*`, role `cost-user`). Each API has its own verifier (`Mount`). `NewHandler` (`router.go`) is the router; register routes in `analyticsRoutes` or `dataRoutes`. `Authenticate` verifies the bearer token (header; on a WebSocket upgrade also `Sec-WebSocket-Protocol: bearer.<jwt>`; never a query parameter). `RequireTenant` checks the path value `{tenant}` against the tenants of the token. Errors are JSON `{"error":"..."}`. Swagger comes from swag annotations; `mise run generate` writes `internal/collector/api/docs` (do not edit). Two enabled verifiers (ingest, analytics, data) must not accept the same tokens (`validateTokenSeparation` in `options.go`). See `docs/protocol/http-apis.md`.
- **Collector gRPC:** `--ingest-grpc-listen` is repeatable. Its value is `tcp://<host>:<port>` (auth `token` by default) or `unix://<path>` (auth `none` by default). The code is in `internal/collector/ingest`. Auth applies only to `IngestService`. The interceptor calls the JWT verifier from `internal/auth` for `auth=token` listeners.
- **Collector NATS:** the collector always starts an embedded NATS server with JetStream (`internal/collector/natsserver`). Its store is `--nats-store-dir` (default `/data/nats`); the directory must be writable. The job runner (`internal/collector/jobs`) keeps the stream `COST_JOBS` there and logs `job stream ready`. `--ingest-nats-enabled` opens the server to the agents: client and WebSocket listeners, the auth callout (`callout.go`), the stream `COST_INGEST` and the consumer `collector` (`consumer.go`). `--nats-cluster-listen` and `--nats-routes` join the nodes. All nodes share the issuer seed.
- **Collector jobs:** `internal/collector/jobs` runs scheduled jobs. The schedules are NATS messages in the stream `COST_JOBS`. Each trigger gives one run in the cluster, even with many collector pods.
- **Collector pricing:** `internal/collector/pricing` has the spot job and the on-demand job. They write through the `PriceStore` interface; the jobs do not know ClickHouse. A job error does not stop the collector.
- **Collector costs:** `internal/collector/costs` has the cost model v1 (`docs/protocol/cost-model.md`). The migration `0004` creates the table `node_cost`. The node cost job (`job.go`, `--cost-schedule`, `--cost-recompute-period`; it uses `--pricing-job-timeout`) writes one row for each node and window. The allocation queries (`allocation.go`) split the node cost between the pods by run time at request time. The job and the API run only with `--clickhouse-url`.
- **Cost endpoints:** `GET /api/v1/analytics/allocation` and `.../allocation/values` (`internal/collector/api`: `allocation.go`, `allocation_params.go`, `allocation_shape.go`). They are on the analytics API (role `cost-reader`) and have no `{tenant}`: the tenants come from the token (`Principal.TenantIDs`). Formats are `long` and `wide`. `aggregate` takes pod keys and node keys (`node_pool`, `node_label:<key>`, …); with only node keys the answer is the node cost (`costs.NodeOnly`, `nodes.go`). Rows have `cluster_name` from `report_log` (`ClusterNames`). The Grafana dashboards are `deploy/grafana/cost-allocation.json` and `deploy/grafana/dashboards/` (`mise run grafana:provision`).
- **Collector ClickHouse prices:** `internal/collector/pricing/clickhouse` implements `PriceStore` with the tables `ec2_spot_prices` and `ec2_ondemand_prices`. It uses `store.Config` (the same `--clickhouse-*` flags) and `store.Dial`. It runs no DDL; the goose migrations create its tables. Its tests use the build tag `clickhouse` (`mise run test:clickhouse`).
- **Agent sender:** `internal/agent/sender` has the `Sender` interface with two implementations: a unary gRPC `Report` call (`grpc.go`) and a JetStream publish with `Nats-Msg-Id` = report ID (`nats.go`, `--nats-url`). The `Reporter` (`reporter.go`) is the runnable that builds the report at each window end (`--report-window`, `--report-backfill-windows`). It keeps an in-memory queue of 96 reports, retries from 1 s up to 5 min, and sends a partial report at shutdown. The sender reads the token file once at start. The agent does not read the token. The tenant ID comes from `--tenant-id` (required with a token file; else `local`). It sets the NATS subject `cost.agent.v1.data.<tenant>`. The agent puts `cluster_id` and `cluster_name` (`--cluster-name`) in every report chunk (`ledger.BuildParams`). Only the collector verifies tokens.
- **Chart modes:** the Helm value `mode` is `local-grpc` (default; one Deployment pod, Unix socket, no auth, NATS store on an `emptyDir`), `remote-grpc` (separate installs, token; collector StatefulSet) or `remote-nats` (collector StatefulSet, NATS open to the agents, agent with `agent.transport.natsUrl` and a token). Every mode runs the embedded NATS server for the jobs. Both StatefulSet modes have one PVC per pod (`collector.nats.persistence`) and form one NATS cluster when `collector.replicaCount > 1`.

## Commands

Everything runs through **mise** from the repo root. There is no Makefile. `mise tasks` lists every task with its description.

- `mise run test` runs unit tests. They use the controller-runtime fake client and `httptest`, not envtest, so they need no cluster.
- `mise run e2e:test` creates a kind cluster, builds and loads both images, installs the chart and runs `test/e2e` (Ginkgo, build tag `e2e`). It deletes the cluster at the end; `SKIP_CLEANUP=true` keeps it. Needs a running Docker daemon (locally: `colima start`).
- `mise run deploy` creates the kind cluster, builds and loads both images and installs the chart. `mise run undeploy` removes it.
- `mise run test:clickhouse` runs the ClickHouse integration tests (build tag `clickhouse`: report store, price store and node cost) in a Docker container (`$CLICKHOUSE_IMAGE`). Needs a running Docker daemon.
- `mise run build` writes binaries to `./build` (git-ignored).
- `mise run lint` runs golangci-lint, `helm lint` and `buf lint`.
- `mise run generate` makes the Go code and `docs/protocol/api.md` from the proto files (buf), and the Swagger document from the API annotations (swag). `mise run generate:check` fails when the committed files differ.
- `mise run helm:template` renders the chart with each `charts/cost-collector/ci` values file into `build/helm`.
- `mise run grafana:provision` installs or replaces the dashboards of `deploy/grafana/dashboards/` and their Infinity data source in `$GRAFANA_URL` (`GRAFANA_*` environment variables). See `deploy/grafana/README.md`.

The e2e tests read agent records from the JSON pod logs (`kubectl logs`). They reach the collector through the API server service proxy (`kubectl get --raw .../services/http:<svc>:http/proxy/...`; NATS `/jsz` on the port `monitor`). The API server service proxy strips `Authorization`. So token routes (the data API) use a curl pod: `curlInCluster` in `test/e2e/helpers_test.go`. Use these patterns for new e2e checks; they need no port-forward.

## Rules

- Keep cluster-specific deploy scripts, values, hostnames, account IDs and secrets out of git. They go in `deploy/local/`, `mise.local.toml` or `.envrc` (all git-ignored).

- Always use TDD: write the failing test first.
- Write a one-sentence comment on top of every exported type and function. It states what the type or function does.
- Run `mise run lint` and `mise run test` before you commit. Run `mise run e2e:test` when you change the chart, RBAC, the Dockerfile or the watched kinds.
- When you add a flag, add a test for its validation, and add it to `charts/cost-collector/values.yaml`, the matching deployment template and the flag table in the `README.md` reference. Its env variable follows from the flag name; do not add a separate one.
- Pin tool versions in `mise.toml` and action versions by commit SHA in `.github/workflows`. Renovate updates both.

## How to write

- When you explain something to me (answers, summaries, explanations of files or code), write 80% of the way to ASD-STE100 Simplified Technical English:
  - One idea per sentence. Keep sentences short (procedures: max 20 words; descriptions: max 25 words).
  - Use the active voice and the imperative for instructions.
  - Use one word for one meaning. Do not use synonyms for variety.
  - Keep product names, code names and domain terms as they are. Do not replace them with simpler words.
- Write code comments, `README.md` and docs in the same STE style.
- When you draft or edit text for publication (articles, posts, introductions), do not use STE. Write in a natural voice with varied sentence length.
