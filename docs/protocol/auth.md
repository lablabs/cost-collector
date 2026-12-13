# Agent token authentication

Status: implemented, 2026-12-03.

`cost-collector` accepts agent data only with a signed JWT.
The gRPC interceptor and the NATS auth callout use the same verifier (`internal/auth`) and the same flags.
The collector checks the token signature against a public JWK set (RFC 7517).
The collector never holds a private key for agent tokens.

The `local-grpc` Unix socket has no auth. See [grpc.md](grpc.md).

This verifier is single-tenant: the tenant claim is one string. The analytics API (`--auth-analytics-api-*`) and the data API (`--auth-data-api-*`) have their own verifiers and allow a tenant claim that is an array. A token must pass only one of the three verifiers. See [http-apis.md](http-apis.md#token-separation).

## Modes

Each verifier has a mode flag: `--auth-ingest-mode`, `--auth-analytics-api-mode` and `--auth-data-api-mode`.

| Mode | Token check |
|---|---|
| `jwt` (default) | The collector checks the JWT itself against a public JWK set. The rest of this document describes this mode. |
| `custom` | The collector asks an external gRPC service, the authorizer. The contract is in [authorizer.md](authorizer.md). |

One authorizer client serves all verifiers in mode `custom`. The `api` field of the request tells them apart.

| Flag | Default | Meaning |
|---|---|---|
| `--authorizer-address` | empty | gRPC target of the authorizer, for example `dns:///authz.example.svc:50051`. Required when a verifier is `custom`. |
| `--authorizer-token-file` | empty | File with the shared secret. Required when a verifier is `custom`. The collector reads it again when the file changes. |
| `--authorizer-ca-file` | empty | PEM CA bundle for TLS. Empty means the system CAs. |
| `--authorizer-insecure` | `false` | Plaintext gRPC. Use it only for an authorizer in the same cluster, tests and development. |
| `--authorizer-timeout` | `2s` | Deadline of one call on gRPC ingest and HTTP. The NATS callout keeps its limit of 1.5 s. |
| `--authorizer-max-cache-ttl` | `5m` | Upper limit for the cache time of an answer. `0` turns the cache off. |

Validation rules:

- The mode must be `jwt` or `custom`. The collector always checks the mode value, also for a verifier that is not in use. The mode takes effect only when the verifier is in use.
- A verifier in use in mode `custom` needs `--authorizer-address` and `--authorizer-token-file`. A verifier is in use when its consumer is on: `--analytics-api-enabled`, `--data-api-enabled`, or for ingest a gRPC listener with `auth=token` or `--ingest-nats-enabled`.
- In mode `custom`, the JWT flags of the verifier must stay at their defaults: `jwks-file`, `jwks-url`, `jwks-ca-file`, `jwks-refresh-interval`, `jwks-min-refresh-interval`, `issuer`, `audience`, `required-role`, `tenant-claim`, `role-claim` and `algorithms`.
- An `--authorizer-*` flag with a value that is not its default needs a verifier in use in mode `custom`.
- `--authorizer-insecure` and `--authorizer-ca-file` exclude each other.
- `--authorizer-timeout` must be greater than `0`. `--authorizer-max-cache-ttl` must not be negative.
- The [token separation](http-apis.md#token-separation) check compares only verifiers in mode `jwt`.

In mode `custom`, an authorizer outage gives gRPC `Unavailable`, a rejected NATS login or HTTP 503. `/readyz` does not depend on the authorizer.

## Token format

Header:

| Field | Rule |
|---|---|
| `alg` | Required. It must be in `--auth-ingest-algorithms` (default `ES256`, `EdDSA`, `RS256`). It must match the `alg` of the selected key, when the key has one. `none` and `HS*` are always rejected. |
| `kid` | Required. It selects the key in the JWK set. |
| `typ` | Optional. Not checked. |

Claims:

| Claim | Rule |
|---|---|
| `exp` | Required. It must be after now minus the clock skew. |
| `nbf` | Optional. When present, it must be before now plus the clock skew. |
| `iat` | Optional. The verifier rejects it when it is more than the clock skew in the future. |
| `iss` | Checked when `--auth-ingest-issuer` is set. Exact match. |
| `aud` | Checked when `--auth-ingest-audience` is set. The `aud` claim (string or array) must contain the value. |
| `sub` | Optional. The collector does not log it, because it can be personal data. The data API `whoami` returns it to the caller. |
| `jti` | Optional. The collector logs it when present. |
| tenant claim | Name from `--auth-ingest-tenant-claim` (default `tenant_id`). Required. A string that is a safe subject token: not empty, and no `.`, `*`, `>`, whitespace or control characters. |
| role claim | Name from `--auth-ingest-role-claim` (default `role`). Required. A string or an array of strings. It must contain the value of `--auth-ingest-required-role` (default `cost-agent`). |

Claim names are top-level names. Nested paths are not supported.
The clock skew is `--auth-ingest-clock-skew` (default `1m`).

The verifier returns only `invalid token` to the client.
It logs the real reason at info level with `kid` and `jti` when known. It never logs the token.

## Collector flags

Each flag has an env variable `COST_COLLECTOR_<FLAG>`. See the flag table in [configuration.md](../configuration.md#cost-collector).

| Flag | Default | Meaning |
|---|---|---|
| `--auth-ingest-jwks-file` | empty | Path of the public JWK set file. |
| `--auth-ingest-jwks-url` | empty | HTTPS URL of the public JWK set. |
| `--auth-ingest-jwks-ca-file` | empty | PEM CA bundle for `--auth-ingest-jwks-url`. |
| `--auth-ingest-jwks-refresh-interval` | `15m` | Time between two scheduled loads. The minimum is `1m`. |
| `--auth-ingest-jwks-min-refresh-interval` | `1m` | Shortest time between two loads that an unknown `kid` causes. |
| `--auth-ingest-issuer` | empty | Required `iss`. Empty means no check. |
| `--auth-ingest-audience` | empty | Required `aud` value. Empty means no check. |
| `--auth-ingest-tenant-claim` | `tenant_id` | Name of the tenant claim. |
| `--auth-ingest-role-claim` | `role` | Name of the role claim. |
| `--auth-ingest-required-role` | `cost-agent` | Role value that the token must have. |
| `--auth-ingest-algorithms` | `ES256,EdDSA,RS256` | Allowed `alg` values. |
| `--auth-ingest-clock-skew` | `1m` | Tolerance for `exp`, `nbf` and `iat`. |

Validation rules (mode `jwt`):

- Set exactly one of `--auth-ingest-jwks-file` and `--auth-ingest-jwks-url` when a consumer needs the verifier. A consumer is a gRPC listener with `auth=token`, or `--ingest-nats-enabled`. Else set neither.
- `--auth-ingest-jwks-ca-file` needs `--auth-ingest-jwks-url`.
- `--auth-ingest-jwks-url` must use `https`.
- The tenant claim, the role claim and the required role must not be empty.

The agent does not read its token. The agent flag `--tenant-id` sets the tenant of the NATS subject and the inbox prefix.
It must be the tenant of the token. Else the NATS callout rejects the publish, because the user permissions allow only the subject of the token tenant.
gRPC ingest ignores the agent tenant. The collector takes the tenant only from the token.

## Key sources

Both sources reject a JWK set that is empty, has a private key, has a symmetric key (`kty: oct`) or has a key without `kid`.
Both sources keep the last good set when a load fails, and log an error.
A bad load never removes the good keys.

If a token has an unknown `kid`, the verifier asks the source for a new load, and looks once more.
The source skips this load when the last load is younger than `--auth-ingest-jwks-min-refresh-interval`.
So a flood of bad tokens cannot flood the file system or the URL.
The load is synchronous. The caller waits for it, up to its own timeout.
The NATS callout gives the verifier 1.5 s, so a slow URL rejects that login. The agent then tries again.
Callers that arrive during a running load wait for the same load.

### File source

`--auth-ingest-jwks-file` reads a JWK set file in the format `{"keys":[...]}`.

- The collector reads the file at start. If this read fails, the collector does not start.
- The collector opens the path again on each load. Each load happens at `--auth-ingest-jwks-refresh-interval`, or after an unknown `kid`.
- A Secret or ConfigMap update changes the mounted file in place, so key rotation needs no restart.
  Mount the Secret or ConfigMap as a directory. A `subPath` mount never updates. The chart mounts a directory.

### URL source

`--auth-ingest-jwks-url` fetches the JWK set over HTTPS.

- Only `https://` URLs are allowed. Redirects must also use `https`. The limit is 10 redirects.
- The HTTP client has a timeout of 10 s. The response body has a limit of 1 MiB.
- With `--auth-ingest-jwks-ca-file`, the client trusts only the CAs in that PEM file. Without it, the client uses the system roots.
- The source has its own reload loop. It does not use the jwx cache.
- The first fetch can fail. The collector then starts, but `/readyz` returns 503 and the verifier rejects every token. This way, an outage of the key server does not crash all collectors in a loop.
- While no set is loaded, the loop tries again at each `--auth-ingest-jwks-min-refresh-interval`. After the first good load, it uses `--auth-ingest-jwks-refresh-interval`.
- The loop stops at shutdown. A running load also stops.

With a file source, `/readyz` is ready after the first read, because the collector does not start without it.

## Key rotation

Rotation needs no restart of the collector or the agent. Agent tokens stay valid until the old key leaves the set.

With a file source (Secret or ConfigMap):

1. Make a new key pair. Keep the old public key in the set.
2. Add the new public key to the public JWK set. Update the Secret or ConfigMap.
3. Wait for the kubelet to update the mount (about 1 minute) and for the collector to reload (at most `--auth-ingest-jwks-refresh-interval`). A token with the new `kid` triggers a reload sooner, at most once per `--auth-ingest-jwks-min-refresh-interval`.
4. Sign new tokens with the new key. Update the agent token Secrets. Restart the agents, because they read the token only at start.
5. When no agent uses the old `kid`, remove the old public key from the set.

The chart value `collector.ingest.auth.jwks.value` creates a ConfigMap. The `checksum/jwks` pod annotation then restarts the collector pods when the set changes. This also works.

With a URL source:

1. Add the new public key to the set at the URL. Keep the old key.
2. Wait for the collector to load it, or send a token with the new `kid`.
3. Do steps 4 and 5 above.

If a load fails during the rotation, the collector keeps the old set. Check the collector log for `JWK set load failed`.

## Development CLI

The `cost-collector` binary has two subcommands for development and tests only.
Do not use them to make production keys.

- `cost-collector jwks generate` writes a private and a public JWK set. Flags: `--alg` (default `ES256`), `--kid` (default 16 random hex characters), `--private-out` (mode `0600`), `--public-out`, `--append` (add the key to existing files).
- `cost-collector token sign` prints a signed JWT. It always sets `iat`, `exp` and a random `jti`. Flags: `--jwks`, `--kid`, `--tenant-id`, `--role`, `--ttl` (default `8760h`), `--issuer`, `--audience`, `--subject`, `--tenant-claim`, `--role-claim`, `--claim key=value` (repeatable).

Example, from key to a working agent:

```bash
# 1. Make a key pair.
cost-collector jwks generate --alg ES256 --kid dev-1 \
  --private-out private.jwks.json --public-out public.jwks.json

# 2. Sign a token for the tenant "acme".
cost-collector token sign --jwks private.jwks.json --tenant-id acme > token

# 3. Run the collector with a token listener.
cost-collector serve \
  --ingest-grpc-listen tcp://127.0.0.1:9090 \
  --auth-ingest-jwks-file public.jwks.json

# 4. Send with the agent.
cost-agent --transport=grpc \
  --collector-endpoint 127.0.0.1:9090 \
  --collector-token-file token \
  --leader-elect=false
```

For NATS, add `--ingest-nats-enabled`, `--nats-server-name` and the issuer seed to the collector. Use `--transport=nats --nats-url nats://127.0.0.1:4222` in the agent. The flags are in [configuration.md](../configuration.md#cost-collector).

To test a rotation, run `jwks generate --kid dev-2 --append` with the same output paths.
The public file then has both keys.

## Non-goals

- No token issuance. An external identity provider issues the tokens and publishes the JWK set. The verifier reads the JWK set from a file or an HTTPS URL.
- No revocation. There is no `jti` deny list. A token is valid until `exp`. To stop an agent, remove its key from the set.
  All dev tokens share one key today. Removing it stops every agent.
  The change takes time: the kubelet sync, plus up to `--auth-ingest-jwks-refresh-interval` (default 15m), plus up to 1 h for open NATS connections (the user JWT maximum age).
- A token is valid up to `--auth-ingest-clock-skew` after `exp` in gRPC. NATS rejects the login in this case, because the user JWT would already be expired.
- The URL client honours `HTTPS_PROXY` and `NO_PROXY`. Do not put secrets in the query of the JWK set URL. The URL can appear in errors and logs.
- No token reload in the agent. The agent reads its token file once at start. A new token needs a restart.
- No per-tenant keys, no mTLS and no OIDC discovery.
- The NATS issuer nkey (`--nats-callout-issuer-seed-file`) is not related to agent tokens. It signs the callout answers.
