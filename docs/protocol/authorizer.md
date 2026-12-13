# The authorizer contract

Status: contract `cost.authz.v1`.

In `custom` auth mode, the collector does not check a JWT itself. It asks an external gRPC service, the authorizer, if a bearer token may use one API. This document is the contract between the collector and the authorizer. The schema is `proto/cost/authz/v1/authorizer.proto`. The generated reference is in [api.md](api.md).

## The service

`cost.authz.v1.AuthorizerService/Authorize` is one unary call. The request has:

| Field | Meaning |
|---|---|
| `token` | The bearer token as the client sent it |
| `api` | `API_INGEST`, `API_ANALYTICS` or `API_DATA` |
| `transport` | `TRANSPORT_GRPC`, `TRANSPORT_NATS` or `TRANSPORT_HTTP` |
| `context` | Reserved for later facts. It is empty in v1. |

The response has `decision`, `tenant_ids`, `token_id`, `expires_at`, `cache_ttl`, `attributes` and `reason`. Field 3 (`subject`) is reserved. The authorizer must not send personal data such as an email address.

## Rules

- **Deny is an answer, not an error.** The authorizer returns `OK` with `DECISION_DENY` for a bad, unknown, revoked or expired token.
- **A gRPC error means "cannot decide".** The collector treats each status that is not `OK` as "authorizer unavailable". This includes `UNAUTHENTICATED` for a bad shared secret. The collector fails closed.
- **Shared secret.** The collector sends `authorization: Bearer <secret>` in the call metadata. The authorizer returns `UNAUTHENTICATED` when the secret is missing or wrong.
- **Deadline.** The collector sets a deadline (default 2 s). The authorizer must answer in this time.
- **`DECISION_UNSPECIFIED` is a deny.**
- **Allow checks in the collector.** The collector turns an `ALLOW` into a deny when:
  - `tenant_ids` is empty, or a value is not a valid tenant ID;
  - the API is `API_INGEST` and `tenant_ids` does not have exactly one value;
  - `expires_at` is set and is not in the future.
- **Mapping to the principal.** `tenant_ids` gives the tenants. The one tenant is the tenant when there is only one. `token_id` is for logs. It must identify the token, not a person. `expires_at` is the end of the token; empty means no end.
- **Cache.** The collector can reuse an answer for `cache_ttl`, and never longer than its own maximum (`--authorizer-max-cache-ttl`). Empty or 0 means no reuse. The collector never uses an answer after `expires_at`.
- **Secrets.** `token_id` is never the token. The collector never logs the token or the shared secret. `reason` goes to the collector log only. The collector never sends it to the client.
- **Versioning.** Only additive changes inside `v1`. `buf breaking` checks them.

## Failure behaviour

| Event | gRPC ingest | NATS ingest | HTTP API |
|---|---|---|---|
| Authorizer answers deny | `Unauthenticated` | login rejected | 401 |
| Authorizer error, timeout or bad secret | `Unavailable` | login rejected | 503 |
| Answer in cache | no call | no call | no call |

The collector never allows a request without an `ALLOW` answer (fresh or cached).

NATS gives the client no reason for a rejected login. Over NATS the agent cannot tell a rejected token from an authorizer outage; both count as `token_rejected`. Check the collector log line `login rejected` and its reason.

## Sequence per transport

### gRPC ingest

```mermaid
sequenceDiagram
    participant A as Agent
    participant C as Collector
    participant Z as Authorizer
    A->>C: Report (authorization: Bearer token)
    alt answer in cache
        C->>C: reuse the answer
    else no answer in cache
        C->>Z: Authorize(token, API_INGEST, TRANSPORT_GRPC)
        Z-->>C: decision, tenant_ids, cache_ttl
    end
    alt allow
        C-->>A: ReportResponse
    else deny
        C-->>A: Unauthenticated "invalid token"
    else authorizer error
        C-->>A: Unavailable "auth service unavailable"
    end
```

### NATS auth callout

```mermaid
sequenceDiagram
    participant A as Agent
    participant N as Embedded NATS
    participant C as Collector callout
    participant Z as Authorizer
    A->>N: connect (token)
    N->>C: auth callout request
    C->>Z: Authorize(token, API_INGEST, TRANSPORT_NATS)
    Z-->>C: decision, tenant_ids, cache_ttl
    alt allow
        C-->>N: signed user claims for the tenant
        N-->>A: connected
    else deny or authorizer error
        C-->>N: error
        N-->>A: login rejected
    end
```

### HTTP API

```mermaid
sequenceDiagram
    participant U as Client
    participant C as Collector
    participant Z as Authorizer
    U->>C: GET /api/v1/... (Authorization: Bearer token)
    alt answer in cache
        C->>C: reuse the answer
    else no answer in cache
        C->>Z: Authorize(token, API_ANALYTICS or API_DATA, TRANSPORT_HTTP)
        Z-->>C: decision, tenant_ids, cache_ttl
    end
    alt allow
        C-->>U: 200
    else deny
        C-->>U: 401
    else authorizer error
        C-->>U: 503 {"error":"auth service unavailable"}
    end
```

## Test vectors

An authorizer implementation must give these answers. The tests of each side use the same rows.

| # | Request | Authorizer state | Expected answer |
|---|---|---|---|
| V1 | valid key, `API_INGEST`, `TRANSPORT_GRPC` | key ok, feature on | `ALLOW`, one tenant, `token_id` set, `expires_at` = key expiry |
| V2 | valid key, `API_ANALYTICS`, `TRANSPORT_HTTP` | key ok, feature on | `ALLOW`, one tenant |
| V3 | valid key, `API_DATA` | key ok | `DENY` |
| V4 | valid key, `API_UNSPECIFIED` | key ok | `DENY` |
| V5 | unknown or malformed token | - | `DENY` |
| V6 | revoked key | - | `DENY` |
| V7 | expired key | - | `DENY` |
| V8 | valid key, `API_INGEST` | feature off for the tenant | `DENY` |
| V9 | any | metadata secret missing or wrong | status `UNAUTHENTICATED` |
| V10 | any | key store unreachable | status `UNAVAILABLE` |

V3 is an example of a policy of one authorizer: it allows only the APIs that its key kind allows. The collector does not set this policy.

## New fields in `ReportRequest`

The agent sends `cluster_id` (the UID of the `kube-system` namespace), `cluster_name` (at most 128 characters) and `environment` (reserved; v1 agents leave it empty). The collector does not pass these fields to the authorizer: the auth check runs before the collector reads the message. `context` is empty in v1. It is reserved for later facts.
