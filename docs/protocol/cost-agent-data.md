# cost-agent data: what the agent sends

Status: draft, 2026-12-01. Version 1 of the data model.

> **Note:** The agent now sends a windowed report, not one record for each change. The report format is in [v1-message-format.md](v1-message-format.md). This document explains the Pod and Node records and their triggers. The agent still logs these records. It also keeps them in its ledger, which it sends at each window end.

This document defines the data that `cost-agent` sends to `cost-collector`. It explains each decision step by step. The transport and the sync protocol are not part of this document. [README.md](README.md) lists the open decisions.

## Contents

- [Goal](#goal)
- [Step 1: Select the kinds](#step-1-select-the-kinds)
- [Step 2: Select the Pod fields](#step-2-select-the-pod-fields)
- [Step 3: Filter the Pod labels](#step-3-filter-the-pod-labels)
- [Step 4: Do not send Pod annotations](#step-4-do-not-send-pod-annotations)
- [Step 5: Select the Node fields](#step-5-select-the-node-fields)
- [Step 6: Do not send Node annotations](#step-6-do-not-send-node-annotations)
- [Step 7: Send a record only when it changes](#step-7-send-a-record-only-when-it-changes)
- [Step 7a: Pod → Node and edge cases](#step-7a-pod--node-and-edge-cases)
- [Step 8: Check the size](#step-8-check-the-size)
- [Deferred items](#deferred-items)
- [Sources](#sources)

## Goal

The collector must know **what runs where, and when**.

- "What" is a Pod: its identity, namespace and labels.
- "Where" is a Node: its identity, labels and cloud instance.
- "When" is a time range: the Pod start time and the Pod deletion time.

The collector joins Pod and Node with `pod.node_name = node.name`. From this join the collector can later calculate cost.

Version 1 does not measure resource use. It does not send usage.

> **Update, 2026-12-07.** This document is the first design. The code has moved on:
> the agent now sends the Pod `requests` and `limits` (effective values from `resource.PodRequests` and `PodLimits`), the Pod `workload` (controller owner), and the Node `capacity` and `allocatable` (`internal/agent/ledger`, `proto/cost/v1`).
> The cost model v1 does not use requests or capacity. It splits the node price by pod run time ([cost-model.md](cost-model.md)).
> The rows below that say "not in v1 (deferred)" for these fields are out of date.
>
> **Open mismatch: the label drop list.** The agent code has no drop list. The agent sends all Pod labels, so `pod-template-hash` and `controller-revision-hash` are in `pod_usage.labels`.
> The decision is open: add the drop list to the agent, or remove it from this document.
> Until then, the label tables of the collector hold these hash labels. Do not use them to group the cost.

## Step 1: Select the kinds

The agent watches six kinds. Version 1 sends only two of them.

| Kind | In v1 | Reason |
|---|---|---|
| Pod | Yes | The unit that runs and uses a node |
| Node | Yes | The unit that costs money |
| Deployment | No | Workload grouping. Not necessary for "what runs where". |
| Service | No | Load balancer cost. Deferred. |
| PersistentVolumeClaim | No | Storage cost. Deferred. |
| PersistentVolume | No | Storage cost. Deferred. |

The agent continues to watch the other kinds. It does not send them.

## Step 2: Select the Pod fields

**Pod record, v1**

| Field | Source in the Pod object | Why we send it |
|---|---|---|
| `uid` | `metadata.uid` | Unique identity. A recreated Pod can have the same name (for example a StatefulSet Pod), but it always has a new `uid`. |
| `namespace` | `metadata.namespace` | Tenant or team boundary |
| `name` | `metadata.name` | Readable identity |
| `labels` | `metadata.labels`, filtered (see [Step 3](#step-3-filter-the-pod-labels)) | Allocation by application, team or environment |
| `node_name` | `spec.nodeName` | **Where** the Pod runs. It is empty until the scheduler binds the Pod to a node. |
| `phase` | `status.phase` | `Pending`, `Running`, `Succeeded`, `Failed` or `Unknown` |
| `created_at` | `metadata.creationTimestamp` | When the Pod object was created |
| `started_at` | `status.startTime` | **When** the kubelet accepted the Pod on the node |
| `deleted_at` | `metadata.deletionTimestamp` | **When** the deletion started |

Time fields come from the Kubernetes object, not from the time when the collector receives the record. A late record must not change the time range.

**Pod fields that we do not send**

| Field | Reason |
|---|---|
| `metadata.annotations` | See [Step 4](#step-4-do-not-send-pod-annotations) |
| `metadata.ownerReferences` | Not in v1 (deferred) |
| `metadata.managedFields` | Large (about 1.4 KB per Pod), no value |
| `spec.containers`, `spec.initContainers` (images, env, args, probes, volume mounts) | No value for v1. Env and args can contain secrets. |
| Container `resources` (requests and limits) | The agent now sends the effective Pod requests and limits (see the update at the top) |
| `spec.volumes` | No value for v1 |
| `status.conditions`, `status.containerStatuses` | They change often (probes, restarts). No value for v1. |
| `status.podIP`, `status.hostIP` | No value for v1 |

## Step 3: Filter the Pod labels

The design: the agent sends all Pod labels, except a fixed drop list. The code does not implement the drop list yet (see the update at the top). The labels in the drop list are hashes and IDs that controllers add. They have no value for allocation, and they add size and cardinality.

**Drop list**

| Label | Added by | Why we drop it |
|---|---|---|
| `pod-template-hash` | Deployment controller | Hash. It gets a new value at each rollout. |
| `controller-revision-hash` | DaemonSet and StatefulSet controllers | Hash. It gets a new value at each rollout. |
| `statefulset.kubernetes.io/pod-name` | StatefulSet controller | Repeats the Pod name |
| `apps.kubernetes.io/pod-index` | StatefulSet controller | Index only |
| `batch.kubernetes.io/controller-uid`, `controller-uid` | Job controller | UID of the Job. No value without owner references. |
| `batch.kubernetes.io/job-completion-index` | Job controller | Index only |

We keep `batch.kubernetes.io/job-name` and `job-name`. Version 1 has no owner references, so these labels are the only link from a Job Pod to its Job.

**Typical labels that we keep**

| Label | Use |
|---|---|
| `app.kubernetes.io/name`, `app.kubernetes.io/instance`, `app.kubernetes.io/component`, `app.kubernetes.io/part-of`, `app.kubernetes.io/version`, `app.kubernetes.io/managed-by` | Kubernetes recommended labels: application, instance, part, system, version, tool |
| `helm.sh/chart` | Helm chart |
| `app`, `release`, `tier` | Older conventions |
| `team`, `owner`, `env`, `environment`, `cost-center`, `project`, `tenant` | Company conventions. These are the main allocation keys. |

Pod labels almost never change after the Pod is created. The drop list saves size. It does not save sends.

## Step 4: Do not send Pod annotations

Version 1 sends **no** Pod annotations.

**Reasons**

| Reason | Example |
|---|---|
| Size | `kubectl.kubernetes.io/last-applied-configuration` holds the whole manifest (1–50 KB). |
| Frequent changes | Calico writes `cni.projectcalico.org/podIP` after start. Each change causes a new send. |
| Sensitive data | `vault.hashicorp.com/agent-inject-template-*` shows secret paths. |
| Low value | Most Pod annotations are operational. They have no cost value. |

**Typical Pod annotations**

| Annotation | Purpose | Cost value |
|---|---|---|
| `kubectl.kubernetes.io/restartedAt` | Rollout restart | None |
| `checksum/config`, `checksum/secret` | Helm rollout trigger | None |
| `prometheus.io/scrape`, `prometheus.io/port` | Monitoring | None |
| `cluster-autoscaler.kubernetes.io/safe-to-evict` | Autoscaler | None |
| `sidecar.istio.io/*`, `linkerd.io/*` | Service mesh | None |
| `vault.hashicorp.com/*` | Secret injection | None, and possibly sensitive |
| Custom `team`, `owner`, `cost-center` | Ownership | Yes. Teams usually put these on labels or on the Namespace. |

A later version can add an annotation allow-list. Then the customer selects the annotations to send. The default stays "no annotations".

## Step 5: Select the Node fields

**Where the Node keeps its information**

| Information | Location | Example (EKS) | Written by |
|---|---|---|---|
| Instance type | `metadata.labels["node.kubernetes.io/instance-type"]` | `m6i.xlarge` | cloud-controller-manager |
| Region | `metadata.labels["topology.kubernetes.io/region"]` | `eu-central-1` | cloud-controller-manager |
| Zone | `metadata.labels["topology.kubernetes.io/zone"]` | `eu-central-1a` | cloud-controller-manager |
| Instance ID | `spec.providerID` | `aws:///eu-central-1a/i-0abc123def456` | kubelet or cloud-controller-manager |
| Arch, OS | `metadata.labels["kubernetes.io/arch"]`, `metadata.labels["kubernetes.io/os"]` | `amd64`, `linux` | kubelet |
| Spot or on-demand | Provider-specific label (table below) | `karpenter.sh/capacity-type: spot` | Karpenter or the managed node group |
| Node pool | Provider-specific label (table below) | `karpenter.sh/nodepool: default` | Karpenter or the managed node group |

Older clusters can also have the deprecated labels `failure-domain.beta.kubernetes.io/zone`, `failure-domain.beta.kubernetes.io/region` and `beta.kubernetes.io/instance-type`.

**Provider-specific labels**

| Provider | Spot or on-demand | Node pool |
|---|---|---|
| Karpenter (AWS) | `karpenter.sh/capacity-type` | `karpenter.sh/nodepool` |
| EKS managed node group | `eks.amazonaws.com/capacityType` | `eks.amazonaws.com/nodegroup` |
| GKE | `cloud.google.com/gke-spot`, `cloud.google.com/gke-preemptible` | `cloud.google.com/gke-nodepool` |
| AKS | `kubernetes.azure.com/scalesetpriority` | `kubernetes.azure.com/agentpool` |

**`providerID` formats**

| Provider | Format |
|---|---|
| AWS | `aws:///<zone>/<instance-id>` |
| GCP | `gce://<project>/<zone>/<instance-name>` |
| Azure (VM scale set) | `azure:///subscriptions/<sub>/resourceGroups/<rg>/providers/Microsoft.Compute/virtualMachineScaleSets/<vmss>/virtualMachines/<index>` |
| Azure (VM) | `azure:///subscriptions/<sub>/resourceGroups/<rg>/providers/Microsoft.Compute/virtualMachines/<name>` |
| Hetzner | `hcloud://<server-id>` |
| DigitalOcean | `digitalocean://<droplet-id>` |
| OpenStack | `openstack:///<instance-id>` |
| vSphere | `vsphere://<vm-uuid>` |
| kind (local tests) | `kind://docker/<cluster>/<node>` |
| Bare metal | Often empty |

The labels and `spec.providerID` contain all the price information. The agent sends all Node labels without a filter. The collector reads the keys that it needs.

**Node record, v1**

| Field | Source in the Node object | Why we send it |
|---|---|---|
| `uid` | `metadata.uid` | Unique identity. A node name can be reused. |
| `name` | `metadata.name` | Join key with `pod.node_name` |
| `labels` | `metadata.labels` (all) | Instance type, region, zone, spot or on-demand, node pool, arch, OS |
| `provider_id` | `spec.providerID` | Join key with the cloud bill |
| `created_at` | `metadata.creationTimestamp` | When the node joined the cluster |
| `deleted_at` | `metadata.deletionTimestamp` | When the deletion started |

**Node fields that we do not send**

| Field | Reason |
|---|---|
| `metadata.annotations` | See [Step 6](#step-6-do-not-send-node-annotations) |
| `metadata.managedFields` | Large, no value |
| `status.capacity`, `status.allocatable` | The agent now sends them (see the update at the top) |
| `status.conditions` | The kubelet updates them often (heartbeat). They would cause a send each time. |
| `status.images` | Large (a list of all images on the node), no value |
| `status.nodeInfo`, `status.addresses` | Not in v1 |
| `spec.taints` | Not in v1 |

## Step 6: Do not send Node annotations

Version 1 sends **no** Node annotations. Labels and `spec.providerID` already contain the price information.

Nodes carry more noisy annotations than Pods:

| Annotation | Set by | Problem |
|---|---|---|
| `management.cattle.io/pod-requests`, `management.cattle.io/pod-limits` | Rancher | Changes each time a Pod is scheduled on the node |
| `csi.volume.kubernetes.io/nodeid` | kubelet (CSI) | Storage internals |
| `k8s.ovn.org/*` | OVN-Kubernetes | Large JSON values |
| `flannel.alpha.coreos.com/*`, `projectcalico.org/*`, `network.cilium.io/*` | CNI plugins | Network internals |
| `k3s.io/node-args`, `k3s.io/node-env`, `rke2.io/node-args`, `rke2.io/node-env` | k3s, RKE2 | Large, and possibly sensitive |

Some Node annotations have value in special cases:

| Annotation | Case |
|---|---|
| `cluster.x-k8s.io/cluster-name`, `cluster.x-k8s.io/machine` | Cluster API clusters |
| Custom price annotations | On-premises clusters without a cloud price |

A later version can add an annotation allow-list for these cases.

## Step 7: Send a record only when it changes

The agent builds the record from the cached object. It calculates a hash of the record and keeps the last hash per `uid`. It sends the record only when the hash changes.

The record contains only the fields from Steps 2 and 5. A change in any other field does not change the hash. So that change causes no send.

**Rules**

1. Build the record from the object.
2. Encode the record in a deterministic form before the hash. Map order (labels) must not change the hash.
3. Compare the hash with the last hash for this `uid`.
4. If the hash is the same, send nothing.
5. If the hash is different, mark the record for the next send and keep the new hash.
6. When the object is removed from the cluster, send a delete record with the `uid`, and remove the hash.
7. After an agent restart, the hashes are lost. The agent then sends all records again (full snapshot).

**Expected sends in the life of one Pod**

| Event | Changed field | Send |
|---|---|---|
| Pod created | (new record) | Yes |
| Scheduler binds the Pod | `node_name` | Yes |
| Kubelet accepts the Pod | `started_at` | No (filtered). The start time goes with the next record. |
| Containers run | `phase` → `Running` | Yes |
| Probe result, container restart, IP assigned | (not in the record) | No |
| Job Pod finishes | `phase` → `Succeeded` or `Failed` | Yes |
| Deletion starts | `deleted_at` | Yes |
| Pod object removed | (delete record) | Yes |

The agent filters Pod updates before it builds the record. The triggers are `node_name`, `phase`, `deleted_at` and each change of the Pod ledger entry (labels, requests, limits, owner, QoS class, schedule time). A new `started_at` alone is not a trigger. The Node triggers are `provider_id`, `deleted_at` and each change of the Node ledger entry (labels, capacity, allocatable). The log record still has no labels.

This is about 5–6 sends per Pod. If the agent collects changes for a short time before it sends them (for example 30 s), changes close in time merge into one record. Then the count is about 3–4 (estimate).

**Note:** The agent does not log a Pod that is created and deleted before its first reconcile. The queue merges the events. The cache has no object. The store has no record. This has almost no cost effect. The later sync step can handle it.

**Expected sends in the life of one Node**

| Event | Changed field | Send |
|---|---|---|
| Node registered | (new record) | Yes |
| Labels added by Karpenter or the cloud-controller-manager | `labels`, `provider_id` | Yes, a few times at start |
| Heartbeat, condition update, image list update | (not in the record) | **No** |
| Deletion starts | `deleted_at` | Yes |
| Node object removed | (delete record) | Yes |

## Step 7a: Pod → Node and edge cases

### The Pod → Node link

The Pod record holds `node_name`. It holds no Node data. The Node has its own record. The collector joins a Pod to its Node by `node_name` and by time.

The reasons:

- Kubernetes sets `nodeName` once. A Pod never moves to a different Node. So a Pod record stays correct for the full life of the Pod.
- A Node change does not rewrite the Pods on that Node. One change gives one send. With Node data in each Pod record, one Node change on a Node with 100 Pods gives 100 sends.
- Two Nodes can have the same name (a Node is recreated). The time ranges of the Node records tell them apart. So the Pod record needs no `node_uid`.

The agent keeps the last record for each Pod and each Node (the known-records store). For each event it builds the new record and compares it with the stored record. When the record is different, the agent replaces it and sends it. When the record is equal, the agent forgets the event.

### Pod cases

| # | Case | Records |
|---|---|---|
| P1 | Pod created, not scheduled | `added`, `node_name` empty |
| P2 | Scheduler binds the Pod | `updated [node_name]` |
| P3 | Pod created already bound (DaemonSet, static Pod) | `added` with `node_name` |
| P4 | Pod is unschedulable for ever | `added` only |
| P5 | Pod starts | `updated [phase, started_at]` |
| P6 | Only `startTime` changes | None (filtered) |
| P7 | Restart, probe, IP, conditions | None (filtered) |
| P8 | Job Pod ends and stays until TTL | `updated [phase]`, later `removed` |
| P9 | Pod is evicted | `updated [phase]` (Failed) |
| P10 | Delete starts | `updated [deleted_at]` |
| P11 | Pod removed | `removed` with the last record |
| P12 | Pod removed with no `deleted_at` before (force delete) | `removed`, `deleted_at` empty |
| P13 | Same name, new `uid` (StatefulSet) | `removed` (old), `added` (new) |
| P14 | Resync or duplicate event | None (record equal) |
| P15 | Delete event with unknown final state | `removed` |

### Node cases

| # | Case | Records |
|---|---|---|
| N1 | Node joins | `added` |
| N2 | Cloud controller sets `providerID` | `updated [provider_id]` |
| N3 | Heartbeat (status every 5 min, Lease every 10 s) | None (filtered; Leases are not watched) |
| N4 | Labels change | None in the log. The ledger entry changes, so the agent updates the ledger. |
| N4a | Taints change | None (filtered) |
| N5 | Scale-down with drain | Pods: `updated [deleted_at]`, `removed`. Then Node: `updated [deleted_at]`, `removed`. |
| N6 | Node deleted with no drain (`kubectl delete node`) | Node: `removed`. Then `podgc` sets each orphan Pod to Failed and deletes it. Pods: `updated [phase]` (Failed), `updated [deleted_at]`, `removed`. |
| N7 | Node lost (spot reclaim, crash) | Pods: `updated [deleted_at]` about 5 min late. Node: `removed`. Pods: `removed`. |
| N8 | Same Node name, new `uid` | `removed` (old), `added` (new) |
| N9 | Pod refers to a Node that the agent does not know | Pod records as usual |

### Agent cases

| # | Case | Result |
|---|---|---|
| A1 | Agent restart or leader change | `added` for every object again. The collector ignores duplicates by `uid`. |
| A2 | Object deleted while the agent is down | No `removed`. Only a full snapshot can fix this. See the open "Sync" point in [README.md](README.md). |
| A3 | Reconcile error | Retry. The store does not change. |

### End of a Pod

A Pod cannot run longer than its Node. The collector calculates:

```
pod_end = min(pod end, node end)
pod end = deleted_at, or the time of the removed record when deleted_at is empty
```

The timelines show why the collector needs this rule:

- **N6:** the Node is removed at 10:00. `podgc` sets the Pod to Failed and deletes it about 40 s later. The Pod record ends late, but the Node record ends at 10:00.
- **N7:** the instance stops at 10:00. Kubernetes marks the Pods for delete at 10:05, so `deleted_at` is 10:05. The cloud controller removes the Node when it sees that the instance is gone.

The agent does not send Pod `removed` records when a Node is removed:

- Kubernetes (drain or `podgc`) deletes the Pods, and each Pod sends its own records.
- A Node with the same name can come back.
- A second source for the same event can send records in the wrong order.

### Tests

The unit tests in `internal/agent/controller` have the case number in their names (for example `TestPodReconcileP12ForceDelete`). `scenario_test.go` runs N5, N6 and N7 with a Pod and a Node on one client. The e2e test deletes a kind worker Node and checks the N6 records.

## Step 8: Check the size

We measured the v1 records with synthetic objects: an EKS Deployment Pod and an EKS Node with Karpenter. The test program is not part of this repository.

**Method**: Go 1.27.4, `k8s.io/api` v0.37.0, `klauspost/compress` v1.20.5, zstd default level. The Pod has 5 labels (4 after the drop list). The Node has 22 labels. Protobuf is encoded with the field layout of the v1 records, with the `uid` as 16 bytes.

**One record**

| Record | Full object, JSON | v1 record, JSON | v1 record, protobuf | v1 record, protobuf + zstd |
|---|---|---|---|---|
| Pod | 6,272 B | 382 B | 236 B | 205 B |
| Node | 11,017 B | 1,128 B | 1,038 B | 482 B |

Most of the Node record is labels.

**One full snapshot (one batch)**

| Cluster | v1 JSON | v1 JSON + zstd | v1 protobuf | v1 protobuf + zstd |
|---|---|---|---|---|
| 30 nodes, 100 pods | 72 KB | 7.1 KB | 55 KB | 6.4 KB |
| 100 nodes, 3,000 pods | 1.26 MB | 130 KB | 822 KB | 120 KB |

After zstd on a batch, protobuf is only about 10% smaller than JSON. Protobuf gives a typed contract. It does not give a large size saving.

**Traffic estimate for 30 clusters with 30 nodes and 100 pods each**

This is an estimate, not a measurement. Assumptions: 10 Pods replaced per hour per cluster, 4 sends per Pod, no Node changes, and a full snapshot every 6 hours.

| Item | Arithmetic per cluster per hour | Result |
|---|---|---|
| Pod changes | 10 × 4 × 205 B | 8.2 KB |
| Snapshot | 6.4 KB / 6 h | 1.1 KB |
| Total per cluster | | ≈ 9.3 KB per hour |
| Total for 30 clusters | 9.3 KB × 30 × 24 | ≈ 6.7 MB per day, ≈ 0.2 GB per month |

These numbers do not include the request overhead of the transport (HTTP headers, heartbeats). With small batches, the overhead can be larger than the data. The transport decision must take this into account.

**Limits**: the objects are synthetic. Real objects have different labels, so the real record size is different. The send count per Pod is an estimate.

## Deferred items

These items are not in v1. Each can come in a later version.

| Item | Why it is useful | Why it is deferred |
|---|---|---|
| Pod `owners` (owner references) | Link from Pod to workload | Not necessary for "what runs where" |
| Pod `finished_at` | End time of Job Pods before deletion | Not necessary for v1 |
| Container requests and limits | Cost split by reserved resources | Sent now. Used from cost model v2. |
| Resource usage (metrics) | Cost split by real use | Needs a second data source |
| Node `capacity` and `allocatable` | Size of the machine, to split the node cost | Sent now. Used from cost model v2. |
| Annotation allow-list (Pod and Node) | Customer selects annotations | v1 sends no annotations |
| Namespace labels and annotations | Teams often set ownership on the Namespace | New kind |
| Deployment, Service, PersistentVolumeClaim, PersistentVolume | Workload, load balancer and storage cost | Not in v1 |

## Sources

- Kubernetes: [Well-Known Labels, Annotations and Taints](https://kubernetes.io/docs/reference/labels-annotations-taints/)
- Kubernetes: [Recommended Labels](https://kubernetes.io/docs/concepts/overview/working-with-objects/common-labels/)
- Kubernetes: [Pod Lifecycle](https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/)
- Karpenter: [Scheduling, well-known labels](https://karpenter.sh/docs/concepts/scheduling/#well-known-labels)
- This repository: [agent-collector-transport.md](../research/agent-collector-transport.md) (encoding, compression and transport research, with the first measurements)
