# CLAUDE.md

Coding standards for cost-collector. The project overview is in `README.md`.

## Layout

| Path | Content |
|---|---|
| `cmd/<app>` | `main.go` only executes the root command |
| `internal/<app>/app` | Command tree: `options.go` (`Options`, `NewOptions`, `AddFlags`, `Validate`) and `command.go` (`NewRootCommand`, run function) |
| `internal/agent` | Reconcilers, ledger, reporter, senders (gRPC, NATS) |
| `internal/collector` | Ingest, embedded NATS server and auth callout, jobs, pricing, costs, HTTP APIs, ClickHouse store and migrations |
| `internal/auth`, `internal/authz`, `internal/identity` | JWT verifier, client of the external authorizer, shared `Principal` |
| `proto/` → `gen/go/` | Protocol buffers and their generated code |
| `charts/cost-collector` | Helm chart for both apps |
| `test/chart` | Chart tests: `helm template` with good and bad values |
| `test/e2e` | End-to-end tests in kind (build tag `e2e`) |

## Commands

Everything runs through mise from the repository root. `mise tasks` lists all tasks.

- `mise run lint` and `mise run test` before each commit.
- `mise run e2e:test` when you change the chart, RBAC, the Dockerfile or the watched kinds. Needs Docker.
- `mise run test:clickhouse` when you change ClickHouse code (build tag `clickhouse`). Needs Docker.
- `mise run generate` after a change of a proto file or a swag annotation. Commit the result. `mise run generate:check` runs in CI.

## Code rules

- Use TDD: write the failing test first. Unit tests use the controller-runtime fake client and `httptest`, not envtest.
- Write a one-sentence comment on top of every exported type and function. It states what the type or function does.
- Do not edit generated files: `gen/`, `internal/collector/api/docs`.
- CLI: cobra + pflag, no viper. `RunE` calls `Validate` first. `Validate` joins all errors with `errors.Join`.
- Settings come only from flags. Precedence: flag > env > default. `cliutil.BindEnv` maps each flag to `COST_AGENT_<FLAG>` / `COST_COLLECTOR_<FLAG>`. Do not read `os.Getenv` for settings.
- Flags are long, kebab-case and use `--`.
- A new flag needs: a validation test, a value in `charts/cost-collector/values.yaml` with a comment, the matching template and a case in `test/chart`.
- A new `fail` rule in the chart needs a case in `TestRejects` (`test/chart`).
- A new watched kind needs: a record type, a trigger predicate, a cache transform, a reconciler and a read-only RBAC rule (`get/list/watch`) in `charts/cost-collector/templates/agent/rbac.yaml`.
- ClickHouse migrations are additive in one release. Drop or rename in a later release.
- A new HTTP route goes into `analyticsRoutes` or `dataRoutes` in `router.go`, with swag annotations. Errors are JSON `{"error":"..."}`.
- Two enabled verifiers must not accept the same tokens (`validateTokenSeparation`).
- Never log or return a token or a shared secret. Log a token hash only.
- e2e checks read pod logs and use the API server service proxy. Token routes use `curlInCluster`. Do not use a port-forward.
- Pin tool versions in `mise.toml` and actions by commit SHA. Renovate updates both.

## Repository rules

- The repository is public. Keep cluster-specific scripts, values, hostnames, account IDs, customer names and secrets out of git. Put them in `deploy/local/`, `mise.local.toml` or `.envrc` (git-ignored).
- Use placeholders in examples: `example.com`, `acme`, account `111111111111`.
- `README.md` is the only project doc. Do not add other Markdown files.

## README rules

- Keep it short. Write it, code comments and commit messages in ASD-STE100 style: short sentences, active voice, one word for one meaning.
- Each install option shows every step: namespaces, Secrets and the `helm install`.
- Use only commands that a user can run: the published images and chart, not a local binary.
- Each `helm install` command must render with `helm template` against the local chart.
- Keep these sections current: requirements, the three deploy options, the two security options, one example API call, development tasks, contributing with the security report path, release, license.
- A change of a Helm value, a flag or an endpoint used in the README updates the README in the same commit.
