# HTTP APIs: external and public

Status: base implemented, 2026-12-04. Split into two APIs, 2026-12-07.

`cost-collector` serves two HTTP APIs on the `--listen-address` port:

| API | Path | Callers | Enable flag | Auth flags | Chart values | Default role |
|---|---|---|---|---|---|---|
| External API | `/api/v1/external/` | Grafana, scripts, services | `--external-api-enabled` | `--auth-external-api-*` | `collector.externalApi.*` | `cost-reader` |
| Public API | `/api/v1/public/` | the platform UI, browsers | `--public-api-enabled` | `--auth-public-api-*` | `collector.publicApi.*` | `cost-user` |

The base has authentication, tenant checks, the error format and a Swagger UI.
The only endpoints today are `GET /api/v1/external/whoami` and `GET /api/v1/public/whoami`.
Cost endpoints come later. The designs are in [the public API design](../superpowers/specs/2026-12-04-public-api-design.md) and [the token design](../superpowers/specs/2026-12-07-token-types-design.md).

Both APIs are off by default. Each API always checks the token of each request. It has no mode without auth.
The collector does not issue tokens, rotate keys or revoke tokens. It loads the public JWK sets and verifies the tokens.

## Flags

Each flag has an env variable `COST_COLLECTOR_<FLAG>`, for example `COST_COLLECTOR_AUTH_EXTERNAL_API_JWKS_URL`.
See the rows in the [README](../../README.md#cost-collector). For the chart values, see the [README](../../README.md#helm-values).

The `--auth-external-api-*` and `--auth-public-api-*` flags work like the `--auth-*` flags of the agents in [auth.md](auth.md).
Each API has its own JWK set source, refresh period and claim rules, and its own verifier.
The three verifiers do not change each other. They can load the same JWK set URL.

## Token rules

Each API checks the same things as the agent verifier: signature, `alg`, `kid`, `exp`, `nbf`, `iat`, `iss` and `aud`. See [auth.md](auth.md#token-format).
Two rules differ:

| Claim | Rule |
|---|---|
| role claim | Name from `--auth-<api>-role-claim` (default `role`). It must contain the value of `--auth-<api>-required-role`. |
| tenant claim | Name from `--auth-<api>-tenant-claim` (default `tenant_id`). A string or an array of strings. Each value is a tenant that the token may read. |

An API token has more than one tenant when the claim is an array.
The `--auth-*` verifier of the agents stays single-tenant. Its tenant claim must be a string.

## Token separation

A token must pass only one verifier: the agent verifier, the external API verifier or the public API verifier.
At start, the collector compares each pair of enabled verifiers. Start fails when both verifiers of a pair have all of these:

- the same JWK set source (the same file or the same URL),
- the same issuer, or both empty,
- the same audience, or both empty,
- the same required role.

One difference is enough. The default roles (`cost-agent`, `cost-reader`, `cost-user`) are different, so one shared JWK set works with the defaults.
The agent verifier counts only when it is in use: with `--nats-enabled` or a gRPC listener with `auth=token`.
The chart runs the same check at render time.

## Tenant path rule

Each endpoint with tenant data uses the path `/api/v1/external/tenants/{tenant}/...` or `/api/v1/public/tenants/{tenant}/...`.
The `RequireTenant` middleware compares `{tenant}` with the tenants of the token.
If `{tenant}` is not in the token, the API answers `403` with `tenant not allowed`.
The handler never reads a tenant from the query string or the body.

## Token places

| Place | Rule |
|---|---|
| `Authorization: Bearer <jwt>` | Always allowed. The scheme is not case-sensitive. |
| `Sec-WebSocket-Protocol: bearer.<jwt>` | Allowed only on a WebSocket upgrade request. Browsers cannot set an `Authorization` header on a WebSocket. |
| Query parameter | Never. A URL appears in logs and proxies. |

The `Authorization` header has priority.

## WebSocket rules

No WebSocket endpoint exists yet. A future endpoint must follow these rules:

- Echo only a subprotocol that is not a token (for example `cost.v1`). Never echo the `bearer.` value.
- Close the connection at `Principal.ExpiresAt`. A socket must not live longer than its token.
- Use `PrincipalFrom` and `RequireTenant` as for any other endpoint.

## Errors

Each error answer has the content type `application/json` and this body:

```json
{"error":"invalid token"}
```

| Status | `error` | Cause |
|---|---|---|
| `401` | `missing bearer token` | The request has no token. The answer has `WWW-Authenticate: Bearer`. |
| `401` | `invalid token` | The verifier rejected the token. The API gives no reason. The collector logs the reason. |
| `403` | `tenant not allowed` | `{tenant}` is not in the token. |
| `404` | `not found` | The path is not an API route, or its API is off. |
| `503` | `auth keys not loaded` | The verifier of the API has no JWK set yet. |

A request without a token gets `401`, also when no keys are loaded. The `503` check runs after the check for a token.
The answer for `invalid token` also has the header `WWW-Authenticate: Bearer error="invalid_token"`.

A URL source (`--auth-<api>-jwks-url`) can fail at start. The collector then still starts.
The API answers `503` until the first load works.
The collector logs `first load of the JWK set failed; the API answers 503 until a load works`.
A later failed reload logs `JWK set load failed, the last good set stays in use`. The API keeps the last good set.
A file source (`--auth-<api>-jwks-file`) must load at start. If the first read fails, the collector does not start.
A key source failure does not change `/readyz`. The same pod serves the ingest API, so the pod must stay in the gRPC and NATS Services.

## Swagger UI

The collector serves the API reference without a token:

- `/api/docs/` is the Swagger UI.
- `/api/docs/swagger.json` is the OpenAPI document.

The Swagger UI sends the token in the `Authorization` header. Use the Authorize button and enter `Bearer <jwt>`.

## Add an endpoint

1. Write a failing test in `internal/collector/api`.
2. Write the handler. Register it in `externalRoutes`, `publicRoutes` or both (`router.go`). Each function adds the base path and the `Authenticate` middleware of its API. Add `RequireTenant` for a path with `{tenant}`.
3. Add swag annotations on the handler: `@Summary`, `@Security BearerAuth`, `@Produce`, `@Success`, `@Failure` and `@Router`. The base path is `/api/v1`, so write `@Router /external/whoami [get]`. Add one `@Router` line for each API that serves the handler.
4. Use `ErrorResponse` for each error answer.
5. Run `mise run generate`. It runs `swag fmt` and `swag init`, and writes `internal/collector/api/docs`.
6. Commit the generated files with the code. Do not edit them by hand. `mise run generate:check` fails in CI when they differ.

## Development example

Make a key pair and a token with two tenants. Then start the collector and call the API:

```bash
# 1. Make a key pair.
cost-collector jwks generate --alg ES256 --kid dev-1 \
  --private-out private.jwks.json --public-out public.jwks.json

# 2. Sign an API token for the tenants "a" and "b".
cost-collector token sign --jwks private.jwks.json \
  --tenant-id a --tenant-id b --role cost-reader > api-token

# 3. Run the collector with the external API.
cost-collector serve \
  --external-api-enabled \
  --auth-external-api-jwks-file public.jwks.json

# 4. Call the external API.
curl -H "Authorization: Bearer $(cat api-token)" \
  http://127.0.0.1:8080/api/v1/external/whoami
```

The answer has this shape:

```json
{"subject":"...","tenants":["a","b"],"expires_at":"2026-12-04T12:00:00Z"}
```

`subject` is the `sub` claim, `tenants` has the tenants of the token and `expires_at` is the `exp` time.
The default `--listen-address` port is the one in the [README](../../README.md#cost-collector). Change the URL when you use another port.

## Testing in a cluster

The Kubernetes API server service proxy removes the `Authorization` header.
So the e2e tests check token routes with a short-lived `curl` pod in the cluster (`curlInCluster` in `test/e2e/helpers_test.go`).
Open routes, such as `/api/docs/`, still use the service proxy.
