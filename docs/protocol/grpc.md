# gRPC ingest API

Status: decided, 2026-12-01. All versions and dates are as of this date.

`cost-agent` sends data to `cost-collector` with one unary gRPC call, `Report`.
The message types are in [api.md](api.md). That file is generated from `proto/cost/v1`.
The research behind the transport choice is in [agent-collector-transport.md](../research/agent-collector-transport.md).

## Contract

- The service is `cost.v1.IngestService`. It has one method: `Report` (unary).
- One call sends one chunk of the report of one window. The request is `ReportRequest`. The response is the ack: an empty `ReportResponse`.
- The agent treats a response as the ack and then removes the chunk from its queue. After an error, it keeps the chunk and sends it again. The codes `InvalidArgument` and `ResourceExhausted` are permanent errors: the agent drops the chunk and does not send it again.
- The collector checks the token and the metadata on each call. A rejected call returns its status code at once.
- The collector validates the report. A bad report gets `InvalidArgument`. The agent then logs `dropped report chunk` and sends the next chunk. See [v1-message-format.md](v1-message-format.md).
- The collector does not check the token again when the JWT expires. This is a known limit. The check at each call applies only to the token that the agent sends.
- The agent reads the token file once, at start. A rotated Secret needs a restart of the agent pod. This is a known limit.
- Each call has a timeout of 10 s. After an error that is not permanent, the agent waits 1 s, doubled up to 5 min, and sends the chunk again.
- At shutdown, the collector waits for open calls up to `--shutdown-timeout` (default 15 s). Then it closes them. The pod `terminationGracePeriodSeconds` (Kubernetes default 30 s) must be greater than `--shutdown-timeout`.
- The agent sends client keepalive pings every 6 minutes (timeout 20 s) while a call is open. The collector default `MinTime` is 5 minutes, so the pings are allowed.

## Listeners

The flag `--ingest-grpc-listen` defines one listener. Repeat the flag for more listeners.
No flag means no gRPC server.

```text
tcp://<host>:<port>[?auth=token|none]
unix://<absolute path>[?auth=token|none]
```

| Scheme | Default `auth` |
|---|---|
| `tcp` | `token` |
| `unix` | `none` |

The env variable `COST_COLLECTOR_GRPC_LISTEN` takes one spec only. Use the flag for more.

Examples:

```bash
cost-collector serve --ingest-grpc-listen tcp://0.0.0.0:9090 --ingest-grpc-listen unix:///run/cost/grpc.sock
```

Each listener serves plaintext HTTP/2 (h2c). TLS ends at the ingress or the gateway.
Reflection and `grpc.health.v1` are open on every listener. The auth check applies only to `/cost.v1.IngestService/*`.

## Metadata and identity

| Key | Required | Meaning |
|---|---|---|
| `authorization` | On `auth=token` listeners | `Bearer <jwt>`. The JWT holds the claim `tenant_id`. |

The cluster ID and the cluster name are fields of the `ReportRequest` message, not metadata keys. The collector ignores any `cost-cluster-*` metadata.

| Field | Required | Meaning |
|---|---|---|
| `cluster_id` | Yes | Cluster ID. It is the UID of the `kube-system` namespace. It must not be empty. It must not contain `.`, `*`, `>`, whitespace or control characters. |
| `cluster_name` | No | Display name of the cluster. At most 128 characters. |

Errors:

| Code | Cause |
|---|---|
| `InvalidArgument` | The report is not valid (for example `chunk_count` is 0), or `cluster_id` is missing or not valid, or `cluster_name` is too long. The status message names the problems. |
| `Unauthenticated` | The `authorization` metadata is missing, is not a Bearer token, or the verifier rejects the token. |

On an `auth=none` listener, the tenant ID is `local`.

The identity is `(tenant ID, cluster ID)`. The tenant ID comes from the token. The cluster ID comes from the `cluster_id` field of the message.

### Token

The collector verifies the signature of each token against a public JWK set. It checks `exp`, the tenant claim and the role claim.
A rejected token gets `Unauthenticated` with the message `invalid token`. The collector logs the real reason.
See [auth.md](auth.md) for the token format, the flags, the key sources and key rotation.
For development, `cost-collector jwks generate` and `cost-collector token sign` make a key and a token.
The collector creates the verifier only when a listener uses `auth=token`.

A `tcp://` listener with `auth=none` accepts calls without a token from the network. All calls get the tenant `local`.
The collector logs a warning at start for each such listener, also at error level.

## grpcurl examples

Use the Unix socket of mode `local-grpc` (no TLS, no token):

```bash
grpcurl -plaintext -unix /run/cost/grpc.sock list
grpcurl -plaintext -unix /run/cost/grpc.sock describe cost.v1.IngestService
```

Use TLS through an ingress or gateway (token listener):

```bash
export TOKEN="$(cost-collector token sign --jwks private.jwks.json --tenant-id acme)"
grpcurl -cacert ca.crt \
  -H "authorization: Bearer ${TOKEN}" \
  cost.example.com:443 list
```

Call `Report` with one JSON message. This is an example with the minimum fields:

```bash
grpcurl -cacert ca.crt \
  -H "authorization: Bearer ${TOKEN}" \
  -d '{"clusterId": "7c1e0a52-3f64-4b0e-9a57-0d1f2a6b8c11", "clusterName": "prod-eu",
       "windowStart": "2026-12-03T10:00:00Z", "windowEnd": "2026-12-03T10:15:00Z",
       "observedTo": "2026-12-03T10:15:00Z", "computedAt": "2026-12-03T10:15:01Z", "chunkCount": 1}' \
  cost.example.com:443 cost.v1.IngestService/Report
```

The collector answers with the ack: `{}`.

## Expose the collector

The chart creates a Service with the port `grpc` (default 9090) in mode `remote-grpc`.
The listener is plaintext h2c. The ingress or gateway must do TLS and must speak HTTP/2 to the backend.

### Service port protocol

A Service port has an `appProtocol` field. It is a hint for implementations.
The value `kubernetes.io/h2c` means HTTP/2 over cleartext.
Source: [Kubernetes docs, Service, Application protocol](https://kubernetes.io/docs/concepts/services-networking/service/#application-protocol) (feature state stable since Kubernetes v1.20, checked 2026-12-01).

Gateway API uses this field for route backends. Source: [Gateway API, backend protocol](https://gateway-api.sigs.k8s.io/guides/backend-protocol) (checked 2026-12-01).

### Gateway API GRPCRoute

`GRPCRoute` is GA (`gateway.networking.k8s.io/v1`) since Gateway API v1.1.0, released in May 2024.
Source: [Gateway API v1.1 release](https://github.com/kubernetes-sigs/gateway-api/releases/tag/v1.1.0) and [Kubernetes blog, 2024-05-09](https://kubernetes.io/blog/2024/05/09/gateway-api-v1-1/).

The chart creates a `GRPCRoute` when `collector.grpc.grpcRoute.enabled=true`:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: GRPCRoute
metadata:
  name: cost-collector
spec:
  parentRefs:
    - name: gw
      namespace: gateway
  hostnames:
    - cost.example.com
  rules:
    - backendRefs:
        - name: cost-collector
          port: 9090
```

The Service port must have `appProtocol: kubernetes.io/h2c`. The gateway terminates TLS.

### Envoy Gateway

Envoy Gateway supports `GRPCRoute` (v1). Its docs (v1.10) show a `GRPCRoute` that attaches to a `Gateway` and test it with `grpcurl`.
A `Report` call is short and fits in the Envoy default request timeout of 15 s.
Source: [Envoy Gateway v1.10, gRPC routing](https://gateway.envoyproxy.io/docs/tasks/traffic/grpc-routing/) (checked 2026-12-01).

### Traefik

Traefik ignores `appProtocol: kubernetes.io/h2c` on Ingress backends (observed in our e2e test, Traefik chart 42.4.1, Traefik 3.7).
Set the annotation `traefik.ingress.kubernetes.io/service.serversscheme: h2c` on the **Service**.
The annotation applies to all ports of the Service.
Source: [Traefik, Kubernetes Ingress reference](https://doc.traefik.io/traefik/reference/routing-configuration/kubernetes/ingress/) (the page lists the annotation `service.serversscheme` with the example value `h2c`; page for v3.8, checked 2026-12-01).

Chart values for an Ingress:

```yaml
collector:
  grpc:
    ingress:
      enabled: true
      className: traefik
      hosts: [cost.example.com]
      tls:
        - secretName: cost-tls
          hosts: [cost.example.com]
```

Set the Traefik annotation on the Service with the chart value `collector.service.annotations`:

```yaml
collector:
  service:
    annotations:
      traefik.ingress.kubernetes.io/service.serversscheme: h2c
```

The annotation applies to all ports of the Service. Traefik then also calls the `http` port with h2c.

### AWS Application Load Balancer

An ALB target group can use the protocol version `gRPC`. Then the ALB sends gRPC to the targets.
Limits from the AWS docs: the listener protocol must be HTTPS, the listener rule action must be `forward`, and the target type must be `instance` or `ip`.
You must give a custom health check method in the form `/package.service/method`, and the gRPC status codes that mean success.
Source: [AWS, Target groups for Application Load Balancers, Protocol version](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/load-balancer-target-groups.html#target-group-protocol-version) (checked 2026-12-01).
For the health check method, use `/grpc.health.v1.Health/Check`. It is open on the listener.

### ingress-nginx

The Kubernetes project retired Ingress NGINX in March 2026. As of this document, it gets no releases, no bug fixes and no security fixes.
Do not use it for a new install. Use Gateway API (`GRPCRoute`) or another controller.
Sources: [Kubernetes blog, 2025-11-11](https://kubernetes.io/blog/2025/11/11/ingress-nginx-retirement/) and [statement of 2026-01-29](https://kubernetes.io/blog/2026/01/29/ingress-nginx-statement/).

### Not confirmed

We did not confirm the gRPC setup of GKE Gateway or GKE Ingress from the Google docs.
The GKE Gateway class table lists the backend protocols HTTP, HTTPS and HTTP/2 and does not mention gRPC
([GKE, GatewayClass capabilities](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/gatewayclass-capabilities), checked 2026-12-01).
Check the Google docs before you use GKE.
