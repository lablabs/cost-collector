# Public API

Status: base implemented, 2026-12-04.

`cost-collector` serves a public HTTP API for clients such as Grafana and the platform.
The base has authentication, tenant checks, the error format and a Swagger UI.
The only endpoint today is `GET /api/v1/whoami`.
Cost endpoints come later. The design is in [the public API design](../superpowers/specs/2026-12-04-public-api-design.md).

The API is off by default. `--api-enabled` mounts it under `/api/` on the `--listen-address` port.
The API always checks the token of each request. It has no mode without auth.

## Flags

Each flag has an env variable `COST_COLLECTOR_<FLAG>`. See the `--api-*` rows in the [README](../../README.md#cost-collector).
The chart values are `collector.api.*`. See the [README](../../README.md#helm-values).

The `--api-auth-*` flags work like the `--auth-*` flags in [auth.md](auth.md).
The API has its own JWK set and its own verifier.
The API verifier does not change the agent verifier.

## Token rules

The API checks the same things as the agent verifier: signature, `alg`, `kid`, `exp`, `nbf`, `iat`, `iss` and `aud`. See [auth.md](auth.md#token-format).
Two rules differ:

| Claim | Rule |
|---|---|
| role claim | Name from `--api-auth-role-claim` (default `role`). It must contain the value of `--api-auth-required-role` (default `cost-reader`). |
| tenant claim | Name from `--api-auth-tenant-claim` (default `tenant_id`). A string or an array of strings. Each value is a tenant that the token may read. |

An API token has more than one tenant when the claim is an array.
The `--auth-*` verifier of the agents stays single-tenant. Its tenant claim must be a string.

When the agent verifier is in use, `--api-auth-required-role` must differ from `--auth-required-role`.
So an agent token cannot call the API, and an API token cannot send agent data.

## Tenant path rule

Each endpoint with tenant data uses the path `/api/v1/tenants/{tenant}/...`.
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
| `404` | `not found` | The path is not an API route. |
| `503` | `auth keys not loaded` | The API has no JWK set yet. |

A request without a token gets `401`, also when no keys are loaded. The `503` check runs after the check for a token.
The answer for `invalid token` also has the header `WWW-Authenticate: Bearer error="invalid_token"`.

A URL source (`--api-auth-jwks-url`) can fail at start. The collector then still starts.
The API answers `503` until the first load works.
The collector logs `first load of the JWK set failed; the API answers 503 until a load works`.
A later failed reload logs `JWK set load failed, the last good set stays in use`. The API keeps the last good set.
A file source (`--api-auth-jwks-file`) must load at start. If the first read fails, the collector does not start.
A key source failure does not change `/readyz`. The same pod serves the ingest API, so the pod must stay in the gRPC and NATS Services.

## Swagger UI

The collector serves the API reference without a token:

- `/api/docs/` is the Swagger UI.
- `/api/docs/swagger.json` is the OpenAPI document.

The Swagger UI sends the token in the `Authorization` header. Use the Authorize button and enter `Bearer <jwt>`.

## Add an endpoint

1. Write a failing test in `internal/collector/api`.
2. Write the handler. Register it in `NewHandler` (`router.go`) behind `Authenticate`. Add `RequireTenant` for a path with `{tenant}`.
3. Add swag annotations on the handler: `@Summary`, `@Security BearerAuth`, `@Produce`, `@Success`, `@Failure` and `@Router`. The base path is `/api/v1`, so write `@Router /whoami [get]`.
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

# 3. Run the collector with the API.
cost-collector serve \
  --api-enabled \
  --api-auth-jwks-file public.jwks.json

# 4. Call the API.
curl -H "Authorization: Bearer $(cat api-token)" \
  http://127.0.0.1:8080/api/v1/whoami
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
