# Scale and churn simulation for cost-agent

Status: research, 2026-11-30. All versions and dates are as of this date.

## Question

How can we test `cost-agent` against hundreds or thousands of nodes and many thousands of pods, with a high rate of create, update and delete events?
The test must be cheap. It must run on a laptop and in GitHub Actions.
Which tools simulate the cluster, which tools generate the load, and how do we measure the agent?

## Answer

Combine **KWOK** (fake nodes and pods) with **kube-burner** (load, churn and pass/fail checks).

- Keep the kind cluster of `mise run test:e2e`. Install the `kwok` controller into it. cost-agent runs as a real pod on the real kind worker, with the real chart and RBAC. All other nodes and pods are fake.
- Create fake Nodes with cost labels (`node.kubernetes.io/instance-type`, `topology.kubernetes.io/zone`, `karpenter.sh/capacity-type`), `allocatable` and `capacity`. Create Deployments, Services and PVCs that target the fake nodes. KWOK makes the pods `Running` with IPs, and binds the PVCs to fake PVs.
- Use kube-burner `churnConfig` for delete/re-create traffic and `jobType: patch` for update traffic.
- Read the controller-runtime metrics of cost-agent (`workqueue_*`, `controller_runtime_reconcile_*`, `process_*`) through the API server pod proxy. Compare them with thresholds in a new `mise run test:scale` task.
- Do not use kubemark: it was deleted from `kubernetes/kubernetes` in October 2026. Do not use Virtual Kubelet or SimKube for this goal. Keep ClusterLoader2 as an option for later, if we need its SLO measurements.

[Recommendation](#recommendation) has the plan and config sketches.

## Current state in this repo

- `mise run test:e2e` creates a kind cluster with one control plane and one worker (`test/k8s/kind-cluster.yaml`). The worker has the labels `topology.kubernetes.io/zone: eu-central-1a` and `node.kubernetes.io/instance-type: kind-worker`.
- The agent has two reconcilers, `PodReconciler` and `NodeReconciler` (`internal/agent/controller`). Each one logs a `pod record` or `node record` line at info level when a record changes.
- The chart enables agent metrics on port 8080 (`agent.metrics.enabled: true`). The chart has **no Service** for agent metrics. Agent limits: memory 256Mi, no CPU limit (`charts/cost-collector/values.yaml`).
- CI runs `mise run test:e2e` on `ubuntu-24.04` (`.github/workflows/test-e2e.yml`). The repository is private (`gh api repos/lablabs/cost-collector`). A standard private-repo Linux runner has **2 CPUs and 8 GB RAM**; a public-repo runner has 4 CPUs and 16 GB ([GitHub-hosted runners reference](https://docs.github.com/en/actions/reference/runners/github-hosted-runners)).
- controller-runtime is v0.25.3 (`go.mod`).

## Evaluation criteria

1. What the tool simulates (nodes, pods, status, IPs, PV/PVC).
2. Realism of the data that cost-agent will need: node labels, `allocatable`/`capacity`, pod requests, pod IPs and phase, PVC/PV binding.
3. Scale limits and cost on a laptop and a CI runner.
4. Fit with a controller-runtime operator under test (the agent must run in the cluster with its chart).
5. Churn and traffic generation.
6. Metrics collection and pass/fail checks.
7. CI fit (GitHub Actions) and install through mise.
8. Maintenance status.

## Findings per option

### KWOK (kubernetes-sigs/kwok)

- Version **v0.8.0**, released 2026-06-23. The previous release v0.7.0 was 2025-05-16 ([releases](https://github.com/kubernetes-sigs/kwok/releases/tag/v0.8.0)). Last push 2026-11-27. Apache-2.0. Release cadence is about one minor release per year.
- Two tools ([README](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/README.md)):
  - `kwok` is a controller that simulates the lifecycle of fake nodes, pods and other API objects.
  - `kwokctl` creates and manages local clusters whose nodes `kwok` simulates.
- Scale claim: "KWOK can reliably maintain 1k nodes and 100k pods easily" and "can create 20 nodes or pods per second" ([README](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/README.md)). These are the project's own claims. We found no independent benchmark.
- How fake nodes work: you create a plain `v1.Node` object with any labels, `allocatable` and `capacity`. `kwok` keeps it `Ready` and maintains the heartbeat ([Manage nodes and pods](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/user/kwok-manage-nodes-and-pods.md)). The in-cluster default config manages only nodes with the annotation `kwok.x-k8s.io/node=fake` (`manageNodesWithAnnotationSelector` in [kwok.yaml v0.8.0](https://github.com/kubernetes-sigs/kwok/releases/download/v0.8.0/kwok.yaml)). So real kind nodes stay untouched.
- Pods: the real kube-scheduler places the pods. The `pod-ready` Stage then sets `phase: Running`, the conditions, `containerStatuses`, `hostIP` and `podIP` ([pod-ready.yaml](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/kustomize/stage/pod/fast/pod-ready.yaml)). Pod `resources.requests` are whatever the Deployment template says. So requests, node placement, phase and IP are all realistic for cost data.
- Stages: a `Stage` CR selects objects and sets their next status, or deletes them. It supports `delay` with jitter, `weight` (probability) and `immediateNextStage` ([Stages configuration](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/user/stages-configuration.md)). Chaos stages exist, for example `node-not-ready` and `pod-container-running-failed` ([kustomize/stage](https://github.com/kubernetes-sigs/kwok/tree/v0.8.0/kustomize/stage)).
- PVC/PV: v0.8.0 added "Support resource creation for stage api / Support volume provisioner (#1617)" ([release notes](https://github.com/kubernetes-sigs/kwok/releases/tag/v0.8.0)). The `pvc-provision` Stage matches PVCs with `storageClassName: kwok-volume`, creates a PV `pvc-<uid>` with the requested capacity and binds both ([pvc-provision.yaml](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/kustomize/stage/volume/fast/pvc-provision.yaml)). The volume stages are **not** in the `stage-fast.yaml` release asset. Apply them from `kustomize/stage/volume/fast` and `kustomize/stage/volume/rbac` ([tree](https://github.com/kubernetes-sigs/kwok/tree/v0.8.0/kustomize/stage/volume)). Evidence is thin here: the feature is new and we did not run it.
- Resource usage: `ResourceUsage` / `ClusterResourceUsage` CRs, or the annotations `kwok.x-k8s.io/usage-cpu` and `kwok.x-k8s.io/usage-memory`, simulate pod CPU and memory usage. CEL expressions can make usage change over time. `kwok` serves the data at `/metrics/nodes/{nodeName}/metrics/resource` in kubelet format. metrics-server >= 0.7.0 can read it ([ResourceUsage configuration](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/user/resource-usage-configuration.md)). This is useful later, if the agent reads usage from metrics-server.
- Heartbeat load: the `stage-fast.yaml` bundle uses `node-heartbeat-with-lease` ([kustomization](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/kustomize/stage/fast/kustomization.yaml)). It updates Node status only every 600 s + up to 610 s jitter; the lease carries the fast heartbeat. The alternative `node-heartbeat` stage updates Node status every 20 s + up to 25 s jitter ([node-heartbeat.yaml](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/kustomize/stage/node/heartbeat/node-heartbeat.yaml)). This matters to us: each Node status update is one Node `update` event in the agent. With 1000 nodes the second stage gives about 20–50 Node updates per second. Use it on purpose as an update-traffic knob.
- Pod IP range: the in-cluster default is `cidr: 10.0.0.0/24` ([kwok.yaml v0.8.0](https://github.com/kubernetes-sigs/kwok/releases/download/v0.8.0/kwok.yaml)). `PodIPsWith .spec.nodeName ...` takes the IP from the node ([pod-ready.yaml](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/kustomize/stage/pod/fast/pod-ready.yaml)). The `kwokctl` node template sets a distinct `spec.podCIDR` per node with `AddCIDR` ([node.yaml](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/kustomize/kwokctl/resource/node.yaml)). Set `spec.podCIDR` on our fake nodes too, so that thousands of pods get distinct IPs. We did not verify what happens when the /24 runs out.
- Two ways to run it:
  - **`kwok` inside an existing cluster** (kind): `kubectl apply` of `kwok.yaml` + `stage-fast.yaml`, or the Helm charts `kwok-chart-0.3.0`, `kwok-stage-fast-chart-0.3.0` ([kwok in cluster](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/user/kwok-in-cluster.md), [release assets](https://github.com/kubernetes-sigs/kwok/releases/tag/v0.8.0)). Real pods (our agent) still run on the kind worker.
  - **`kwokctl create cluster`**: runs etcd, kube-apiserver, kube-controller-manager, kube-scheduler and kwok-controller as binaries or containers. Runtimes: `binary`, `docker`, `podman`, `nerdctl`, `kind`, `lima` and others. It can add Prometheus, Jaeger and metrics-server (`--prometheus-port`, `--jaeger-port`, metrics-server image flags) ([kwokctl create cluster](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/generated/kwokctl_create_cluster.md)). With the non-kind runtimes **there is no real node**, so the agent must run on the host with `--kubeconfig`. `kwokctl scale node --replicas N` creates N nodes from a template ([kwokctl scale](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/generated/kwokctl_scale.md)). The default node template has no zone or instance-type labels ([node.yaml](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/kustomize/kwokctl/resource/node.yaml)).
- Controller-under-test fit: the design doc lists the user story "As a CRD controller developer, I want to test the controller without fake clients" ([Introduction](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/design/introduction.md)). Karpenter, KubeVirt, Kyverno, YuniKorn and Headlamp use KWOK for performance tests ([Single cluster performance](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/examples/performance/control-plane/single-cluster/_index.md)).
- CI: an action `kubernetes-sigs/kwok@main` installs `kwok` or `kwokctl` ([GitHub Action](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/site/content/en/docs/user/github-action.md)). For this repo, install `kwokctl` through mise instead and pin it.
- mise: `kwokctl` is in the mise registry as `aqua:kubernetes-sigs/kwok/kwokctl`. `mise latest kwokctl` returns `0.8.0` (checked 2026-11-30). `kwok` itself is not in the registry. We do not need the `kwok` binary: in-cluster mode uses the image `registry.k8s.io/kwok/kwok:v0.8.0`.

### kube-burner

- Version **v2.8.7**, released 2026-10-26 ([releases](https://github.com/kube-burner/kube-burner/releases/tag/v2.8.7)). Active: v2.8.5, v2.8.6 and v2.8.7 shipped between September and October 2026. Last push 2026-11-19. Apache-2.0.
- It creates, deletes, reads and patches Kubernetes objects at scale, collects Prometheus metrics and fires alerts ([docs index](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/index.md)).
- Job types: `create`, `delete`, `read`, `patch` (patch types JSON, merge, strategic-merge, apply). Rate control: `qps`, `burst`, `jobIterationDelay`, `objectDelay` ([configuration](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/reference/configuration.md)). Templates use Go templates + sprig, with `{{.Iteration}}`, `{{.Replica}}` and `inputVars` (same file).
- Churn: `churnConfig` with `percent`, `cycles`, `duration`, `delay`, `deleteDelay` and `mode` (`namespaces` or `objects`). Churn deletes and re-creates a random share of the iterations, again and again, until `cycles` or `duration` ends. `mode: objects` also churns cluster-scoped objects ([configuration, "Churning Jobs"](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/reference/configuration.md)). So it can churn fake Nodes too.
- Measurements: `podLatency` with thresholds per condition, for example `Ready` P99 < 2000 ms ([measurements](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/measurements/index.md)). With KWOK this measures scheduler + kwok, not our agent; it is only a sanity check.
- Metrics: a metrics profile is a list of PromQL queries that kube-burner runs at the end of each job ([metrics](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/observability/metrics.md)). An alert profile with `severity: error` makes kube-burner exit with rc 1 ([alerting](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/observability/alerting.md)). Both **need a Prometheus server**. The `local` indexer writes results as files ([indexing](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/observability/indexing.md)).
- Hooks: commands can run at `afterJobExecution`, `beforeChurn`, `afterChurn` ([configuration, hooks](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/reference/configuration.md)). We can scrape agent metrics in a hook without Prometheus.
- Its own CI tests run on kind ([tests](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/contributing/tests.md)). We found no KWOK reference in the kube-burner repo (GitHub code search, 2026-11-30). The combination works in principle (kube-burner only talks to the API server), but we have no primary source that shows it.
- mise: not in the mise registry. `mise latest ubi:kube-burner/kube-burner` returns `2.8.7` (checked 2026-11-30). It is a single Go binary.

### ClusterLoader2 (kubernetes/perf-tests)

- "The official K8s scalability and performance testing framework". A test declares desired states (for example 10k pods) and the throughput to reach them ([README](https://github.com/kubernetes/perf-tests/blob/master/clusterloader2/README.md)).
- No releases. `kubernetes/perf-tests` has one release branch per Kubernetes minor (up to `release-1.37`); `master` was pushed 2026-11-30 ([branches](https://github.com/kubernetes/perf-tests/branches)). You build it from source.
- Providers: `gce, gke, kind, kubemark, aws, local, vsphere, skeleton` ([README, flags](https://github.com/kubernetes/perf-tests/blob/master/clusterloader2/README.md)).
- Measurements (Go sources in [pkg/measurement/common](https://github.com/kubernetes/perf-tests/tree/master/clusterloader2/pkg/measurement/common)): API responsiveness, pod startup latency, scheduling throughput, resource usage, `WaitForControlledPods`, `WaitForPVCs`/`WaitForPVs`, a generic Prometheus query, and more. Many need its Prometheus stack (`--enable-prometheus-server`) ([README](https://github.com/kubernetes/perf-tests/blob/master/clusterloader2/README.md)).
- Fit: very strong for control-plane SLOs. It is heavy for our goal: build from source, its own Prometheus stack, templated test DSL. It has no built-in "churn N % for D minutes" knob like kube-burner; you write phases that scale objects up and down.

### kubemark (kubernetes perf-tests / kubernetes)

- kubemark runs "hollow" kubelets as pods to fake many nodes.
- **Deleted from `kubernetes/kubernetes`** by PR [#142700 "delete kubemark"](https://github.com/kubernetes/kubernetes/pull/142700), merged 2026-10-06. The PR says: "kubemark is unmaintained by the community and we dropped all the jobs that use it in 1.37" ([commit 8739d50](https://github.com/kubernetes/kubernetes/commit/8739d508bdc438138938e4e87418dcdd5fe9dcaf)).
- ClusterLoader2 still has kubemark provider files ([pkg/provider](https://github.com/kubernetes/perf-tests/tree/master/clusterloader2/pkg/provider)).
- Verdict: do not use. It is unmaintained and each hollow node is a real pod, so it costs more than KWOK.

### Virtual Kubelet

- Version v1.14.1, released 2026-10-06 ([releases](https://github.com/virtual-kubelet/virtual-kubelet/releases/tag/v1.14.1)). Active.
- "A Kubernetes kubelet implementation that masquerades as a kubelet for the purposes of connecting Kubernetes to other APIs", for example ACI and Fargate ([README](https://github.com/virtual-kubelet/virtual-kubelet/blob/main/README.md)).
- It is a library to build a node backed by another service. It has no lifecycle Stages, no resource-usage simulation and no "N nodes" helper.
- Verdict: wrong tool for scale simulation. KWOK replaced the fake-kubelet approach for this use case.

### SimKube (acrlabs/simkube)

- Version v2.7.1, released 2026-11-09 ([releases](https://github.com/acrlabs/simkube/releases/tag/v2.7.1)). MIT. Active.
- "A record-and-replay simulation environment for the Kubernetes control plane based on KWOK" ([README](https://github.com/acrlabs/simkube/blob/main/README.md)). `sk-tracer` runs in a production cluster and records changes of configured kinds (`trackedObjects`, for example `apps/v1.Deployment`) ([tracer config](https://github.com/acrlabs/simkube/blob/main/docs/ref/tracer-config.md)). `sk-ctrl` + `sk-driver` replay the trace in a simulation cluster ([concepts](https://github.com/acrlabs/simkube/blob/main/docs/intro/concepts.md)).
- Needs Rust/Cargo, KWOK >= 0.4.0 and cert-manager in the simulation cluster ([installation](https://github.com/acrlabs/simkube/blob/main/docs/intro/installation.md)). The CI guide uses GitHub Actions with self-hosted AWS EC2 runners ([ci-sim](https://github.com/acrlabs/simkube/blob/main/docs/infra/ci-sim.md)).
- Verdict: valuable **later**, when we want to replay real customer churn (for example a Karpenter consolidation day) against the agent. Too heavy for a first CI scale test. It uses KWOK underneath, so a KWOK-based setup now does not block it.

### Others

- **Karpenter KWOK provider**: a Karpenter cloud provider that creates KWOK nodes with `node.kubernetes.io/instance-type`, `topology.kubernetes.io/zone`, `karpenter.sh/capacity-type` and instance-size/family/cpu/memory labels from `instance_types.json` ([kwok/README.md](https://github.com/kubernetes-sigs/karpenter/blob/v1.15.1/kwok/README.md), [helpers.go](https://github.com/kubernetes-sigs/karpenter/blob/v1.15.1/kwok/cloudprovider/helpers.go)). Karpenter v1.15.1, 2026-10-23. It gives realistic node churn (provisioning, consolidation) but you must build and push the Karpenter image yourself. Good follow-up for "node churn driven by an autoscaler"; not needed for the first step. Cluster Autoscaler also has a KWOK cloud provider ([SimKube installation notes](https://github.com/acrlabs/simkube/blob/main/docs/intro/installation.md)).
- **kube-scheduler-simulator** (kubernetes-sigs): last release `simulator/v0.4.0` on 2024-11-09, last push 2025-09-21 ([releases](https://github.com/kubernetes-sigs/kube-scheduler-simulator/releases)). It is a scheduler debugging tool, not a load tool. Not relevant.

### What we can measure in cost-agent today

controller-runtime v0.25.3 registers these metrics in its registry, which `--metrics-bind-address` serves:

- `controller_runtime_reconcile_total{controller,result}`, `controller_runtime_reconcile_errors_total`, `controller_runtime_reconcile_time_seconds` (histogram), `controller_runtime_active_workers`, and more ([metrics.go](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/internal/controller/metrics/metrics.go)).
- The process collector and the Go collector, so `process_resident_memory_bytes`, `process_cpu_seconds_total`, `go_memstats_*` exist ([metrics.go, lines 95-107](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/internal/controller/metrics/metrics.go#L95-L107)).
- Workqueue metrics with subsystem `workqueue`: `depth`, `adds_total`, `queue_duration_seconds`, `work_duration_seconds`, `unfinished_work_seconds`, `longest_running_processor_seconds`, `retries_total` ([workqueue.go](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/metrics/workqueue.go)).
- `rest_client_requests_total` and related client-go metrics ([client_go_adapter.go](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/metrics/client_go_adapter.go)).

There is **no event counter** today. The e2e test counts events from `kubectl logs`. At scale this is not reliable: the kubelet rotates container logs (`containerLogMaxSize`, default 10Mi, [kubelet config reference](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/)), and `kubectl logs` reads only the current file. Add a counter (for example `cost_agent_watch_events_total{kind,event}`) before the scale test depends on event counts.

## Comparison

| Criterion | KWOK in kind | kwokctl (no kind) | kube-burner | ClusterLoader2 | kubemark | Virtual Kubelet | SimKube |
|---|---|---|---|---|---|---|---|
| Role | fake nodes/pods | fake cluster | load + churn + checks | load + SLO checks | hollow nodes | node backend lib | trace replay |
| 1000 nodes on a laptop | yes (project claim: 1k nodes / 100k pods) | yes | n/a | n/a | no (one pod per node) | no | yes (via KWOK) |
| Agent runs as real pod with chart | **yes** | no (host process) | n/a | n/a | yes | n/a | yes |
| Cost labels, allocatable | any (we write the Node) | template; custom needed | templated | templated | limited | n/a | from trace |
| Pod phase, IP, requests | yes (Stage) | yes | n/a | n/a | yes | n/a | yes |
| PVC/PV | yes, new in v0.8.0 | yes | creates PVCs | creates PVCs | real | n/a | partial |
| Churn | Stages (delete, jitter) | Stages | **`churnConfig`, patch jobs** | phases | n/a | n/a | replay |
| Pass/fail | none | none | alerts (need Prometheus), podLatency thresholds | many measurements (need Prometheus) | n/a | n/a | own metrics |
| mise install | `kwokctl` yes; in-cluster via image | yes (`kwokctl` 0.8.0) | `ubi:` backend (2.8.7) | build from source | removed | n/a | cargo |
| Last release | v0.8.0, 2026-06-23 | same | v2.8.7, 2026-10-26 | no releases; active master | deleted 2026-10-06 | v1.14.1, 2026-10-06 | v2.7.1, 2026-11-09 |

## Recommendation

### Tools

1. **KWOK v0.8.0, in-cluster mode, inside the existing kind cluster.** It reuses `kind:up`, `kind:load` and the Helm install of `test:e2e`. The agent runs as a real pod with real RBAC and a real memory limit.
2. **kube-burner v2.8.7** to create fake Nodes, workloads, Services and PVCs, and to churn and patch them.
3. **A small Go check (or shell) that scrapes agent `/metrics`** through the API server pod proxy, before, during and after the load. This gives pass/fail without a Prometheus stack. Add Prometheus (kube-burner alert profile) later, if we need time series.
4. Later: SimKube to replay real customer traces; the Karpenter KWOK provider for autoscaler-driven node churn; ClusterLoader2 only if we need Kubernetes SLO measurements.

Do not use `kwokctl` as the main path, because the agent would run outside the cluster. It is still the fastest way to profile the agent binary locally (`kwokctl create cluster --runtime binary`, then `build/cost-agent --kubeconfig ...` with pprof).

### Sizes

Start small, so CI on a 2-CPU / 8 GB private runner stays green. Grow later.

| Profile | Fake nodes | Pods | Deployments | Services | PVCs | Churn | Where |
|---|---|---|---|---|---|---|---|
| `ci` | 200 | 2 000 | 200 | 200 | 200 | 20 % per cycle, 5 min | GitHub Actions |
| `laptop` | 1 000 | 10 000 | 1 000 | 1 000 | 1 000 | 20 % per cycle, 15 min | local (colima ≥ 4 CPU / 8 GB) |
| `stress` | 2 000 | 30 000 | 3 000 | 3 000 | 3 000 | 30 %, 30 min, `node-heartbeat` stage | manual / larger runner |

These numbers are starting points. KWOK claims 1k nodes and 100k pods ([README](https://github.com/kubernetes-sigs/kwok/blob/v0.8.0/README.md)); the bottleneck on a laptop will be the kind control plane (etcd, apiserver), not KWOK. Calibrate after the first runs.

### New mise tasks

```toml
[tools]
kwokctl = "0.8.0"                       # registry: aqua:kubernetes-sigs/kwok/kwokctl
"ubi:kube-burner/kube-burner" = "2.8.7"

[env]
KWOK_VERSION = "v0.8.0"
SCALE_PROFILE = "ci"                    # ci | laptop | stress

[tasks."kwok:install"]
description = "Install the kwok controller and its Stages into the kind cluster"
run = """
#!/usr/bin/env bash
set -euo pipefail
base="https://github.com/kubernetes-sigs/kwok/releases/download/${KWOK_VERSION}"
kubectl apply -f "$base/kwok.yaml"
kubectl apply -f "$base/stage-fast.yaml"
kubectl apply -k "github.com/kubernetes-sigs/kwok/kustomize/stage/volume/rbac?ref=${KWOK_VERSION}"
kubectl apply -k "github.com/kubernetes-sigs/kwok/kustomize/stage/volume/fast?ref=${KWOK_VERSION}"
kubectl -n kube-system rollout status deploy/kwok-controller --timeout=120s
"""

[tasks."test:scale"]
description = "Run the scale and churn test with KWOK and kube-burner. SCALE_PROFILE=ci|laptop|stress"
run = """
#!/usr/bin/env bash
set -euo pipefail
mise run kind:up
trap '[ "${SKIP_CLEANUP:-false}" = "true" ] || mise run kind:down' EXIT
mise run kind:deploy
mise run kwok:install
go test -tags scale -count=1 -timeout 60m ./test/scale/ -v -ginkgo.v
"""
```

The Go test in `test/scale` (build tag `scale`) runs `kube-burner init -c test/scale/kube-burner.yaml --user-data test/scale/profiles/$SCALE_PROFILE.yaml`, scrapes metrics in a loop, and asserts the thresholds below. Pin the kwok manifests by tag; Renovate can bump `KWOK_VERSION` with a regex manager.

Keep the agent pod on the real worker: the fake nodes have the taint `kwok.x-k8s.io/node=fake:NoSchedule`, and the agent has no toleration for it.

### Fake node template (kube-burner object, cluster-scoped)

```yaml
# test/scale/templates/node.yaml
{{- $types := list "m6i.large" "m6i.xlarge" "c6i.2xlarge" "r6i.xlarge" -}}
{{- $zones := list "eu-central-1a" "eu-central-1b" "eu-central-1c" -}}
{{- $type := index $types (mod .Iteration 4) -}}
apiVersion: v1
kind: Node
metadata:
  name: kwok-node-{{ .Iteration }}
  annotations:
    kwok.x-k8s.io/node: fake
    node.alpha.kubernetes.io/ttl: "0"
  labels:
    type: kwok
    kubernetes.io/arch: amd64
    kubernetes.io/os: linux
    kubernetes.io/hostname: kwok-node-{{ .Iteration }}
    node.kubernetes.io/instance-type: {{ $type }}
    topology.kubernetes.io/region: eu-central-1
    topology.kubernetes.io/zone: {{ index $zones (mod .Iteration 3) }}
    karpenter.sh/capacity-type: {{ if eq (mod .Iteration 5) 0 }}spot{{ else }}on-demand{{ end }}
    eks.amazonaws.com/capacityType: {{ if eq (mod .Iteration 5) 0 }}SPOT{{ else }}ON_DEMAND{{ end }}
spec:
  # Distinct pod CIDR per node, so fake pods get distinct IPs (10.<a>.<b>.0/24).
  podCIDR: 10.{{ div .Iteration 256 | add 64 }}.{{ mod .Iteration 256 }}.0/24
  taints:
  - key: kwok.x-k8s.io/node
    value: fake
    effect: NoSchedule
status:
  allocatable: {cpu: "3920m", memory: "15Gi", pods: "110", ephemeral-storage: "95Gi"}
  capacity:    {cpu: "4",     memory: "16Gi", pods: "110", ephemeral-storage: "100Gi"}
  nodeInfo: {architecture: amd64, operatingSystem: linux, kubeletVersion: fake}
  phase: Running
```

In a real test, map `allocatable`/`capacity` to the instance type (a `dict` in the template). The values above are placeholders. The label `eks.amazonaws.com/capacityType` copies the EKS managed node group style; keep whichever labels the agent will read.

### Workload template (namespaced)

```yaml
# test/scale/templates/deployment.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: app-{{ .Replica }}
spec:
  replicas: {{ .podsPerDeployment }}
  selector: {matchLabels: {app: app-{{ .Replica }}}}
  template:
    metadata:
      labels: {app: app-{{ .Replica }}, team: team-{{ mod .Iteration 7 }}}
    spec:
      nodeSelector: {type: kwok}
      tolerations:
      - {key: kwok.x-k8s.io/node, operator: Exists, effect: NoSchedule}
      containers:
      - name: app
        image: fake-image
        resources:
          requests: {cpu: "{{ randInt 50 500 }}m", memory: "{{ randInt 64 1024 }}Mi"}
---
# test/scale/templates/pvc.yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data-{{ .Replica }}
spec:
  storageClassName: kwok-volume
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: "{{ randInt 1 100 }}Gi"}}
```

Add a `Service` template in the same way. The fake pods never mount the PVC; KWOK binds it through the `pvc-provision` Stage.

### kube-burner config

```yaml
# test/scale/kube-burner.yaml
global:
  gc: true
  measurements:
  - name: podLatency          # sanity check of kind + kwok, not of the agent
    thresholds:
    - {conditionType: Ready, metric: P99, threshold: 30s}
jobs:
- name: nodes
  jobIterations: {{ .nodes }}
  namespacedIterations: false
  qps: 20
  burst: 40
  objects:
  - {objectTemplate: templates/node.yaml, replicas: 1}

- name: workloads
  jobIterations: {{ .namespaces }}
  namespace: scale
  namespacedIterations: true
  qps: 20
  burst: 40
  churnConfig:
    percent: 20
    duration: {{ .churnDuration }}
    delay: 30s
    mode: namespaces
  objects:
  - {objectTemplate: templates/deployment.yaml, replicas: {{ .deploymentsPerNamespace }}, inputVars: {podsPerDeployment: 10}}
  - {objectTemplate: templates/service.yaml,    replicas: {{ .deploymentsPerNamespace }}}
  - {objectTemplate: templates/pvc.yaml,        replicas: {{ .deploymentsPerNamespace }}}

- name: update-traffic
  jobType: patch
  jobIterations: 5
  jobIterationDelay: 30s
  objects:
  - kind: Deployment
    labelSelector: {kube-burner.io/job: workloads}
    objectTemplate: templates/deployment-patch.yaml   # e.g. bump an annotation or replicas
    patchType: application/strategic-merge-patch+json
```

Treat this as a sketch: we did not run it. Check the exact field names (for example `labelSelector` on patch objects and `--user-data` for profile values) against the [configuration reference](https://github.com/kube-burner/kube-burner/blob/v2.8.7/docs/reference/configuration.md) when you implement it.

For node churn, add a second job with `churnConfig.mode: objects` on a small node pool (for example 10 % of the nodes). Deleting a fake node makes the node lifecycle controller evict its pods, so this also creates pod delete traffic.

### What to measure on cost-agent

Scrape `/metrics` of the agent pod every 10 s through the API server pod proxy. This needs no Service and no port-forward:

```sh
pod=$(kubectl -n cost-collector get pod -l app.kubernetes.io/component=agent -o jsonpath='{.items[0].metadata.name}')
kubectl get --raw "/api/v1/namespaces/cost-collector/pods/${pod}:8080/proxy/metrics"
```

| Signal | Metric / source | Why |
|---|---|---|
| Memory | `process_resident_memory_bytes`, `go_memstats_heap_inuse_bytes`; pod `restartCount` and `lastState.terminated.reason == OOMKilled` | The informer caches hold every Node, Pod, PV, PVC, Service and Deployment. Memory grows with object count. |
| CPU | `rate(process_cpu_seconds_total)` | Event handling and JSON decoding cost. |
| Queue backlog | `workqueue_depth{name=~"pod-records|node-records"}` | Must drain after churn stops. |
| Queue wait | `workqueue_queue_duration_seconds` (histogram) | Time from event to reconcile. |
| Reconcile latency | `controller_runtime_reconcile_time_seconds{controller=~"pod-records|node-records"}` | Today it builds and logs one record; becomes important when the agent aggregates. |
| Errors | `controller_runtime_reconcile_errors_total`, `controller_runtime_reconcile_panics_total` | Must stay 0. |
| API load from the agent | `rest_client_requests_total{code}` | A watch-based agent must not LIST in a loop; 429/5xx must stay 0. |
| Event volume | new counter `cost_agent_watch_events_total{kind,event}` (to add); until then, log lines per second from `kubectl logs --since` | Log volume at info level can become a cost in itself. |

### Pass/fail thresholds to start with

These are our first guesses, not values from a source. Record the real numbers of the first 3 runs per profile, then set each threshold to about 1.5× the observed value.

| Check | `ci` profile | `laptop` profile |
|---|---|---|
| Agent restarts / OOMKilled | 0 | 0 |
| Peak `process_resident_memory_bytes` | < 200 MiB (limit is 256Mi) | < 512 MiB, run with `agent.resources.limits.memory=1Gi` |
| Mean CPU during churn | < 0.5 core | < 1 core |
| `workqueue_depth` 60 s after churn ends | 0 | 0 |
| p99 `workqueue_queue_duration_seconds` during churn | < 5 s | < 10 s |
| p99 `controller_runtime_reconcile_time_seconds` | < 100 ms | < 100 ms |
| `reconcile_errors_total` + `panics_total` | 0 | 0 |
| `rest_client_requests_total{code=~"429|5.."}` | 0 | 0 |
| Event completeness (after the counter exists) | count of `Pod/delete` events ≥ pods deleted by kube-burner | same |

Fail the test on the first two rows even if everything else passes: an OOM in a customer cluster means lost cost data.

### Next steps

1. Add the `cost_agent_watch_events_total` counter (TDD, unit test with the fake client).
2. Add `test/scale` with the Go driver, the templates and the `ci` profile. Add `kwok:install` and `test:scale` to `mise.toml`, and `kwokctl` + kube-burner to `[tools]`.
3. Add a manual (`workflow_dispatch`) and nightly workflow that runs `SCALE_PROFILE=ci mise run test:scale`. Do not put it in the PR path until it is stable.
4. After the first runs, tune the thresholds and the `laptop` sizes.
5. Later: SimKube replay of a real customer trace; the Karpenter KWOK provider for realistic node churn.

## Sources

- KWOK: [repo](https://github.com/kubernetes-sigs/kwok), [v0.8.0 release](https://github.com/kubernetes-sigs/kwok/releases/tag/v0.8.0), [docs source at v0.8.0](https://github.com/kubernetes-sigs/kwok/tree/v0.8.0/site/content/en/docs), [stages at v0.8.0](https://github.com/kubernetes-sigs/kwok/tree/v0.8.0/kustomize/stage).
- kube-burner: [repo](https://github.com/kube-burner/kube-burner), [v2.8.7 release](https://github.com/kube-burner/kube-burner/releases/tag/v2.8.7), [docs at v2.8.7](https://github.com/kube-burner/kube-burner/tree/v2.8.7/docs).
- ClusterLoader2: [README](https://github.com/kubernetes/perf-tests/blob/master/clusterloader2/README.md), [measurements](https://github.com/kubernetes/perf-tests/tree/master/clusterloader2/pkg/measurement/common).
- kubemark removal: [kubernetes/kubernetes#142700](https://github.com/kubernetes/kubernetes/pull/142700).
- Virtual Kubelet: [README](https://github.com/virtual-kubelet/virtual-kubelet/blob/main/README.md), [v1.14.1](https://github.com/virtual-kubelet/virtual-kubelet/releases/tag/v1.14.1).
- SimKube: [README](https://github.com/acrlabs/simkube/blob/main/README.md), [docs](https://github.com/acrlabs/simkube/tree/main/docs), [v2.7.1](https://github.com/acrlabs/simkube/releases/tag/v2.7.1).
- Karpenter KWOK provider: [kwok/ at v1.15.1](https://github.com/kubernetes-sigs/karpenter/tree/v1.15.1/kwok).
- kube-scheduler-simulator: [releases](https://github.com/kubernetes-sigs/kube-scheduler-simulator/releases).
- controller-runtime v0.25.3 metrics: [controller metrics](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/internal/controller/metrics/metrics.go), [workqueue](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/metrics/workqueue.go), [client-go adapter](https://github.com/kubernetes-sigs/controller-runtime/blob/v0.25.3/pkg/metrics/client_go_adapter.go).
- GitHub runners: [GitHub-hosted runners reference](https://docs.github.com/en/actions/reference/runners/github-hosted-runners).
- Kubelet log rotation: [kubelet config v1beta1](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/).
