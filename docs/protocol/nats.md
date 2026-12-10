# NATS transport

Status: decided, 2026-12-01. All versions and dates are as of this date (nats-server v2.15.3).

The collector always runs an embedded NATS server with JetStream. The job runner keeps the stream `COST_JOBS` on it in every chart mode.
The flag `--ingest-nats-enabled` opens the server to the agents: it adds the client and WebSocket listeners, the auth callout and the stream `COST_INGEST`.
The chart sets `--ingest-nats-enabled=true` only in mode `remote-nats`.

In mode `remote-nats`, `cost-agent` publishes data to the embedded NATS server in `cost-collector`.
The collector stores the data in a JetStream stream and reads it with one consumer.
The message types are in [api.md](api.md). The design is in [the transport design](../superpowers/specs/2026-12-01-agent-collector-transport-design.md).

## Authentication

The collector verifies the agent token with the JWT verifier. It checks the signature against a public JWK set.
See [auth.md](auth.md) for the token format, the flags and key rotation.

## Subject and headers

The agent publishes each report chunk to one subject:

```text
cost.agent.v1.data.<tenant_id>
```

- The agent takes `tenant_id` from its flag `--tenant-id`. It must be the tenant of the token: the callout allows only the subject of the token tenant.
- The cluster ID and the cluster name are the fields `cluster_id` and `cluster_name` of the message. They are not in the subject.
- The tenant ID must not be empty. It must not contain `.`, `*`, `>`, whitespace or control characters. The agent checks this at start.

| Header | Required | Meaning |
|---|---|---|
| `Nats-Msg-Id` | Yes | Report ID. JetStream drops a second message with the same ID in the duplicate window. |

The payload is one protobuf `cost.v1.ReportRequest`, with no wrapper.

The report ID is `<cluster_id>-<window_start unix seconds>-<computed_at unix nanoseconds>-<chunk_index>`.
All clusters share the stream, and the duplicate check works per stream. So the ID has the cluster ID.

The agent waits for the PubAck of JetStream. The PubAck is the ack. The agent then removes the chunk from its queue.

The duplicate window is 2 minutes. The window applies to the full stream, not to one tenant.
A publish that times out can still be stored later. The agent sends the chunk again with the same `Nats-Msg-Id`. This causes no copy inside the duplicate window: JetStream drops it.
After an error, the agent keeps the chunk in its queue. It waits 1 s, doubled up to 5 min, and sends the chunk again.
A chunk larger than the server max payload (`nats: maximum payload exceeded`) is a permanent error. The agent logs `dropped report chunk` and sends the next chunk.

## Stream and consumer

The collector creates the stream at start, or updates its config.

| Setting | Value |
|---|---|
| Name | `COST_INGEST` |
| Subjects | `cost.agent.v1.>` |
| Storage | File |
| Retention | WorkQueue: the stream removes a message when the consumer acknowledges or terminates it. |
| MaxAge | 72 h |
| MaxBytes | 512 MiB |
| Discard | Old: at a limit, the stream removes the oldest messages. |
| Duplicates | 2 min |
| DenyDelete, DenyPurge | On. No client can remove messages. |
| AllowRollup, AllowMsgTTL, AllowMsgSchedules | Off. |
| Replicas | `--nats-stream-replicas` (1, 3 or 5). |

The limits are constants in the code. There are no flags for them.
JetStream cannot change the retention of an existing stream. If the stream has another retention, the collector stops with an error. Delete the stream in development only, because this removes its messages.

The consumer `collector` is durable, uses explicit ack and has the filter `cost.agent.v1.>`.
Each collector pod reads with this consumer. JetStream gives each message to one pod.

The consumer logs `received` and acknowledges each valid report.
It logs `dropped` with a `reason` and terminates the message in these cases:

- The message has no `Nats-Msg-Id` header.
- The subject is not `cost.agent.v1.data.<tenant_id>`.
- The payload is not a valid protobuf `ReportRequest`.
- The report is not valid (the same checks as the gRPC `Report` call).

A terminated message is removed from the stream.

### Operator limits

The WorkQueue retention has these limits:

- Do not add a second consumer with an overlapping filter. JetStream rejects it.
- Do not read the stream with an ordered consumer for debugging. JetStream rejects it.
- You cannot inspect a terminated message. Only the `dropped` log line remains.
- When the stream reaches 512 MiB or a message is 72 h old, the stream removes old messages. It does not log or report this. This can occur when the collector cannot read for a long time.

## Accounts and login

The embedded server has three accounts:

| Account | Users | Purpose |
|---|---|---|
| `SYS` | none | System account. |
| `AUTH` | `callout` (in-process only) | The callout service answers the login requests. |
| `COST` | `collector` (in-process only) and all agents | JetStream account with the stream `COST_INGEST`. |

The static users `callout` and `collector` accept only in-process connections. They get a random password at each start.

### Callout flow

1. The agent connects with its token (`nats.Token`).
2. The server sends an authorization request to `$SYS.REQ.USER.AUTH`.
3. The callout service in the collector verifies the token. The limit for one check is 1.5 s.
4. The callout service checks the tenant ID from the verifier. It must be a safe subject token (see [Subject and headers](#subject-and-headers)). Else the login is rejected.
5. If the token is valid, the callout service issues a user JWT in account `COST`. The issuer seed signs the JWT.
6. If the token or the tenant ID is not valid, the callout service answers `login rejected`. The server closes the connection.
   The callout service also answers `login rejected` when the authorizer is not available (mode `custom`). Over NATS the agent cannot tell a rejected token from an authorizer outage; both count as `token_rejected`. Check the collector log line `login rejected` and its reason.

The callout service subscribes in the queue group `cost-callout`, so one collector pod answers each request.
Each pod handles logins one at a time. A slow verifier can delay other logins on the same pod. For example, a slow JWK set URL can do this after an unknown `kid`. This is a known limit. Add bounded concurrency later.

### User permissions

| Permission | Subject |
|---|---|
| Publish | `cost.agent.v1.data.<tenant_id>` (exactly this subject) |
| Subscribe | `_INBOX.<tenant_id>.>` |

- The agent uses the inbox prefix `_INBOX.<tenant_id>`. The JetStream publish acks come back on this inbox.
- The in-process collector connections use the inbox prefix `_INBOX_COLLECTOR`. No tenant inbox overlaps it.
- The user JWT expires at `min(1 h, token exp)`. The `exp` comes from the verified token. The agent then logs in again.
  The server closes the connection with `authentication expired`. The agent logs this at `info` (`NATS login expired, logging in again`), not as an error.

### Isolation limits

All tenants share the account `COST` and the stream `COST_INGEST`. This is a development design. It has these known limits:

- **Metadata probes.** A tenant can learn facts about the data of other tenants:
  - With the header `Nats-Expected-Last-Msg-Id`, a publish fails or succeeds based on the last message ID in the stream.
  - With the duplicate check, a publish shows if a message ID is in the stream. The window applies to all tenants.
  - The publish ack shows the stream sequence number. The number tells how many messages all tenants send.
- **Reply-subject injection.** A tenant can publish with a reply subject on its own data subject. The JetStream ack then goes to the data subject and the stream stores it. The ack has no `Nats-Msg-Id` header, so the consumer drops it.

The tenant cannot read the data of other tenants. The tenant cannot write to the subject of another tenant.
The probes come from the shared stream, not from the shared account. One account per tenant does not remove them.
The planned fix is one stream per tenant (`COST_INGEST_<tenant_id>`). Each PubAck then shows only the sequence and the duplicates of that tenant.

## Cluster

Each collector pod runs one NATS node. In modes `remote-grpc` and `remote-nats`, the collector runs in a StatefulSet.
When `collector.replicaCount` is greater than 1, the pods form one NATS cluster with JetStream.
In `remote-grpc` the cluster holds only the job stream `COST_JOBS`, and it has no client port. It also needs the issuer seed, because the route password comes from the seed.
In `local-grpc` the collector runs one single NATS node with its store on an `emptyDir`.

### Route authentication

- A route logs in as the user `route`.
- The password is `hex(HMAC-SHA256(issuer seed, "cost-collector-route"))`. Each node derives it from the issuer seed.
- All nodes must use the same issuer seed. A node with another seed cannot join the cluster.
- Route traffic is plaintext inside the Kubernetes cluster. There is no TLS on routes.
- Set `collector.nats.networkPolicy.enabled=true` to allow the route port and the monitor port only from collector pods.

#### Rotate the issuer seed

The route password comes from the issuer seed. A pod with the new seed cannot route to a pod with the old seed.
A rolling update therefore stalls: the new pod cannot join the old pods, and it does not become ready.
Rotating the seed needs a short outage. Restart all collector pods at the same time:

1. Change the seed (`collector.nats.issuerSeed.value`, or the content of the Secret in `existingSecret`).
2. Scale the StatefulSet to 0 and back, or delete all collector pods at once:

   ```bash
   kubectl -n <namespace> delete pod -l app.kubernetes.io/component=collector,app.kubernetes.io/instance=<release>
   ```

The pod annotation `checksum/issuer-seed` tracks only `collector.nats.issuerSeed.value` and the name in `existingSecret`.
It does not track the content of the Secret in `existingSecret`. When you change only that content, no rollout starts. Restart the pods yourself.
The agents keep their tokens. They log in again after the restart.

### Sizing

JetStream needs a quorum of `size/2 + 1` nodes (integer division).

| Nodes | Quorum | Nodes that can fail |
|---|---|---|
| 1 | 1 | 0 |
| 2 | 2 | 0 |
| 3 | 2 | 1 |
| 4 | 3 | 1 |
| 5 | 3 | 2 |

- Use 1, 3 or 5 nodes. An even number of nodes gives no extra fault tolerance.
- The stream replicas must be 1, 3 or 5, and not larger than the node count. The chart default is 3 when `collector.replicaCount` is 3 or more, else 1.
- Without quorum, the agent cannot publish. The agent keeps the chunks in its queue and sends them again when the quorum is back. The queue holds 96 reports and 64 MiB. After that, the agent drops the oldest report.

### Rules for the nodes

- List every node in `--nats-routes`, including this node. On the first start, JetStream takes the expected cluster size from this list. The chart sets one route for each pod.
- The server name (`--nats-server-name`) must be unique and stable. The chart uses the pod name in the StatefulSet modes and `local` in `local-grpc`.
- The Raft state and the stream data are in `--nats-store-dir`. Put this directory on a persistent volume. The chart uses one PVC per pod in the StatefulSet modes. In `local-grpc` it uses an `emptyDir`, so a pod restart removes the store.
- The StatefulSet `volumeClaimTemplates` cannot change. To change `collector.nats.persistence.size` or `collector.nats.persistence.storageClassName`, delete the StatefulSet with `--cascade=orphan` and upgrade the release. Existing PVCs keep their old size.
- The PodDisruptionBudget allows one unavailable pod. It is useful only with more than one pod.

### Change the node count

- A change of `collector.replicaCount` from 1 to 3 or 5 is not an in-place migration. The single node has a standalone JetStream store. A cluster needs a clustered store. Plan for the loss of the messages that the collector did not consume yet. In development, delete the PVCs and install again.
- A change of the stream replicas (`collector.nats.streamReplicas`) needs no extra step. The collector updates the stream config at start (`CreateOrUpdateStream`), and JetStream applies the new replica count.
- Keep `collector.nats.streamReplicas` not larger than `collector.replicaCount`. Scale the nodes up before you raise the stream replicas, and lower the stream replicas before you scale the nodes down.

## Expose the NATS port

The agent connects with one URL in `agent.transport.natsUrl`:

| URL | Use |
|---|---|
| `nats://<service>.<namespace>:4222` | Same Kubernetes cluster. Plaintext. |
| `ws://<host>:<port>` | NATS over plaintext WebSocket. |
| `wss://<host>:443` | NATS over WebSocket through an Ingress that ends TLS. |

The embedded NATS server has no TLS on the client port. The agent and the chart reject a `tls://` URL.
For TLS, use `wss://` through an Ingress. The URL must not contain user info: the agent sends the token from `--collector-token-file`.
`--collector-ca-file` works only with `wss://` URLs.

### WebSocket on port 443

The collector opens a plaintext WebSocket listener (`collector.nats.websocket.port`, default 8443).
Create an Ingress for it with the chart values:

```yaml
collector:
  nats:
    websocket:
      enabled: true
      ingress:
        enabled: true
        className: traefik
        hosts: [nats.example.com]
        tls:
          - secretName: nats-tls
            hosts: [nats.example.com]
```

The Ingress routes path `/` to the WebSocket port and ends TLS.
Set the agent URL to `wss://nats.example.com:443`.
If the server certificate has a private CA, set `agent.transport.caSecret.name` to a Secret with the CA bundle.

The collector does not send the pod addresses of the NATS cluster to the clients (`connect_urls`, NATS option `no_advertise`).
The agent also ignores announced servers (`IgnoreDiscoveredServers`). It connects and reconnects only to its configured URL.
An agent outside the cluster cannot reach the pod addresses.
Plain HTTP requests to the WebSocket port (browsers, scanners) get `400`. The collector logs `websocket handshake error: invalid value for header 'Upgrade'` for each one. These lines do not show an agent problem.

### Monitor port

The port `monitor` (8222) serves `/varz`, `/jsz` and other endpoints without authentication.
It has its own Service `<fullname>-collector-nats-monitor`. This Service is always `ClusterIP`.
`collector.nats.service.type` applies only to the client Service `<fullname>-collector-nats`.
Do not set `collector.nats.service.type=LoadBalancer` without care: it exposes the plaintext client port.
Expose only the WebSocket port through the Ingress.

Read the monitor data through the API server service proxy:

```bash
kubectl get --raw "/api/v1/namespaces/<namespace>/services/http:<fullname>-collector-nats-monitor:monitor/proxy/jsz"
```

With `collector.nats.networkPolicy.enabled=true`, the NetworkPolicy allows the monitor port only from collector pods.
Then the API server service proxy can be blocked, because its traffic does not come from a collector pod.
In that case, use `kubectl port-forward` to a collector pod, or run the request in a collector pod.

The field `meta_cluster.leader` names the meta leader. The field `meta_cluster.cluster_size` gives the known cluster size.
