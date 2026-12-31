# Roadmap: sax k, a Kubernetes replacement for containers and micro-VMs

**Goal:** people run their workloads on a sax cluster instead of Kubernetes, with the tools they already use. kubectl, helm, Argo CD and k9s talk to sax's API server as if it were Kubernetes. Each workload chooses: a container, or a micro-VM with its own kernel. Both run side by side on the same nodes and behind the same Services.

```
sxp -i k                                    # install the k module (needs cm; vm for micro-VM pods)
sax k init                                  # node 1: the control plane
sxk join https://10.0.0.1:6443 --token …    # nodes 2 and 3 (sxk = sax k)
sxk apply -f deploy.yaml                    # standard Kubernetes YAML
sxk get pods -o wide                        # or: kubectl get pods -o wide
kubectl logs -f deploy/web; kubectl exec -it web-7d9-x2 -- sh
```

**Decisions (2026-12-29):**

| # | Decision | Choice |
|---|---|---|
| 1 | Compatibility | **The full Kubernetes API is the goal.** kubectl, helm and controllers work without changes. Get there in steps, from an MVP. |
| 2 | Strategy | **sax's own API server** (option B). Not an embedded kube-apiserver and not a k3s-style distribution. sax owns the storage, the controllers and the node agent. It may reuse the `k8s.io/api` types and `k8s.io/apimachinery` helpers (serialization, strategic merge patch, label selectors), so the wire format is exactly Kubernetes'. |
| 3 | Scale | **Small fleets first:** 1 to ~20 nodes. Homelabs, small teams, edge sites, your own servers. |
| 4 | Isolation | **Per workload.** Containers by default; `runtimeClassName: saxvm` gives a pod its own micro-VM. Both mix on every node that has KVM. |
| 5 | Milestone 1 | **A 3-node cluster demo** (section 5). |
| 6 | Packaging | **A sax module, like term, cm and vm**: the `k` module, binary `sax-k`, installed with `sxp -i k` (or `apt`/`dnf install sax-k`). The commands are `sax k …` and the short name `sxk …`. |

---

## 1. Landscape

| Product | Model | Gap sax targets |
|---|---|---|
| Kubernetes (kubeadm) | etcd, kube-apiserver, scheduler, controllers, kubelet, kube-proxy, a CNI, CoreDNS | Many moving parts and a steep setup; VM workloads need Kata or KubeVirt bolted on |
| k3s / k0s | Upstream Kubernetes in one binary, SQLite/etcd | Still Kubernetes inside, with the same operational surface; micro-VMs are an add-on |
| Nomad | Its own API and job format; containers, VMs and plain binaries | Not Kubernetes: no kubectl, helm or Kubernetes YAML |
| Kata Containers | A container runtime that puts pods in VMs, under Kubernetes | Not an orchestrator; ~1–2 s VM start (we measured 1.9 s; saxvm boots in ~170 ms) |
| KubeVirt | Full VMs as Kubernetes objects | Heavy: full VM images, a separate model from pods |
| Docker Swarm | Docker's own cluster mode | Frozen; not Kubernetes |

**What sax k offers:**
- one binary and one command to a working cluster, with networking, DNS and Services built in;
- micro-VMs as a first-class runtime: one field per pod, ~170 ms boot;
- the same tools on a laptop and in production: `sax cmm` compose files deploy to the cluster, the monitor alerts, and agents drive the cluster through MCP.

## 2. Architecture

```
          kubectl / helm / sax k / Argo           (HTTPS, client certificates)
                         │
   ┌─────────────────────▼──────────────────────────┐
   │ sax k server (control plane)                   │
   │  API server: discovery, CRUD, watch, patch,    │
   │    status, scale, logs/exec/port-forward proxy │
   │  storage: revisioned KV with watch             │
   │    (bbolt on 1 server; Raft on 3)              │
   │  controllers: Deployment, ReplicaSet, Job,     │
   │    EndpointSlice, Node lifecycle, Namespace,   │
   │    garbage collection                          │
   │  scheduler                                     │
   └─────────────────────┬──────────────────────────┘
                         │ watch pods for my node, report status
   ┌─────────────────────▼──────────────────────────┐
   │ saxlet (every node)                            │
   │  pods on the sax engine: a sandbox per pod     │
   │    (shared network namespace) + containers;    │
   │    runtimeClassName saxvm → the saxvm runtime  │
   │  probes, restarts, volumes, env from           │
   │    ConfigMaps and Secrets                      │
   │  logs/exec/port-forward endpoints              │
   │  networking: pod CIDR per node, WireGuard      │
   │    between nodes, Service VIPs (nftables),     │
   │    cluster DNS                                 │
   └────────────────────────────────────────────────┘
```

**The `k` module.** sax k is a sax module ([sax-modules.md](sax-modules.md)), like term, cm and vm:

| | |
|---|---|
| Binary | `sax-k`, found as every module is (`$SAX_MODULES`, `~/.sax/modules/<version>/`, the package's `libexec/sax/`), and answering `--module-version` |
| Commands | `sax k …`, and the short name `sxk …` (a link to the core, which reads `argv[0]`, as `sxcm` does). Help and errors name the command the way it was typed |
| Install | `sxp -i k`; on Linux packages, `sax-k` (deb/rpm) next to `sax`, `sax-cm` and `sax-vm`; lockstep versions with the core |
| Needs | `cm` (the engine runs the pods). `vm` for micro-VM pods: without it, a node does not offer `saxvm` |
| Roles | One binary, two long-running roles under systemd: `sax-k server` (the control plane: the `sax-k-server.service` unit) and `sax-k agent` (saxlet: `sax-k-agent.service`). The CLI commands talk to the server through the Kubernetes API, as kubectl does |
| Missing module | `sxk get pods` without k asks to install it, as `sxcm` does without cm |

The code lives in a new Go module, `kube/` (`github.com/asc/sax/kube`), so its dependencies (`k8s.io/api`, `k8s.io/apimachinery`, bbolt, WireGuard) stay out of the core, as `engine/` and `machine/` do.

**Reused from sax:**
- the engine, with containerd, runc and the saxvm shim, runs pod containers;
- vnet's address and port handling;
- the monitor's alert webhooks;
- the Linux packaging (systemd units, deb/rpm/tarball, install.sh);
- the canary VM for end-to-end tests.

## 3. What "Kubernetes-compatible" takes

kubectl, helm and controllers rely on the following. Each item is a compatibility test in CI, run with the real kubectl.

| Area | What it means | Phase |
|---|---|---|
| Discovery | `/version`, `/api`, `/apis`, `/api/v1`, `/apis/<group>/<version>`; aggregated discovery; OpenAPI v2/v3 (kubectl apply and explain read it) | MVP (OpenAPI for the MVP types) |
| CRUD | GET, LIST, POST, PUT, DELETE on namespaced and cluster objects; `resourceVersion` and optimistic concurrency (409 Conflict); `generation` and `observedGeneration`; `metadata.uid`, timestamps and finalizers | MVP |
| List options | `labelSelector`, `fieldSelector` (at least `metadata.name`, `metadata.namespace`, `spec.nodeName`, `status.phase`), `limit`/`continue`, the Table format (`application/json;as=Table`, which `kubectl get` uses) | MVP |
| Watch | `?watch=1` streaming from a resourceVersion; bookmarks; 410 Gone when too old | MVP |
| Patch | JSON patch, merge patch, strategic merge patch (`kubectl apply` client-side); server-side apply (managedFields) | MVP: the first three. Phase 3: server-side apply |
| Subresources | `status`, `scale`, `pods/log` (follow), `pods/exec` and `pods/attach` (WebSocket and SPDY), `pods/portforward`, `pods/eviction` | MVP: status, scale, log, exec. Phase 2: the rest |
| Errors | `metav1.Status` bodies with the right reason and code (NotFound, AlreadyExists, Conflict, Invalid with field causes) | MVP |
| Auth | TLS with a cluster CA, client certificates, bearer tokens (join, service accounts); RBAC; admission (defaulting, validation, webhooks) | MVP: certificates and tokens, no RBAC. Phase 3: RBAC, ServiceAccounts, admission webhooks |
| Types | core/v1, apps/v1, batch/v1, networking.k8s.io/v1, node.k8s.io/v1 (RuntimeClass), coordination.k8s.io/v1 (Lease), discovery.k8s.io/v1, events, policy | Section 5 lists the MVP set |
| CRDs | apiextensions/v1: dynamic types, schema validation, status/scale subresources, conversion | Phase 3 (operators and Argo need them) |
| Conformance | The CNCF conformance suite (Sonobuoy / hydrophone) | Phase 4: run it in CI and fix failures to 100% |

**Rule:** a feature counts as compatible only when the real kubectl (pinned to a recent version), or helm, does it in a CI test. No claim without a test.

## 4. Pods, containers and micro-VMs

- **Container pods.** saxlet creates a sandbox: a pause container that owns the network namespace and the pod IP. The pod's containers join it (`--network container:<sandbox>`) and share `localhost`, as in Kubernetes. Init containers run first, in order.
- **Micro-VM pods.** With `runtimeClassName: saxvm`, saxlet runs the pod on the saxvm runtime.
  - **MVP:** one micro-VM per container, with the containers sharing the pod's network namespace (what `--isolation vm` does today).
  - **Phase 3:** one VM per pod, holding all its containers (a pod sandbox VM, as Kata does), plus VM resource limits.
  - A node advertises `saxvm` only when it has KVM. The scheduler places saxvm pods only on those nodes.
- **RuntimeClass objects.** `saxvm` (handler `saxvm`) and `runc` (the default). Other names are refused at admission.
- **Status.** Pod phase, conditions (PodScheduled, Initialized, ContainersReady, Ready), container states, restart counts and exit codes, all reported as Kubernetes reports them.

## 5. Milestone 1 (MVP): a 3-node cluster

**Done when this script passes in CI, on 3 Linux VMs:**

1. `sax k init` on node 1 creates the cluster CA, the server and an admin kubeconfig. It starts the `sax-k-server` and `sax-k-agent` systemd units, and prints a join command.
2. `sax k join` on nodes 2 and 3. `kubectl get nodes` shows 3 Ready nodes.
3. `kubectl apply -f web.yaml`: a Deployment of 4 replicas (nginx; 2 with `runtimeClassName: saxvm` in a second Deployment) and a ClusterIP Service. Pods spread over the 3 nodes.
4. From a pod on node 1: `curl web.default.svc.cluster.local` reaches replicas on every node.
5. `kubectl logs -f`, `kubectl exec -it … -- sh`, `kubectl scale --replicas 6`, `kubectl set image` with a rolling update (`kubectl rollout status` finishes), `kubectl delete`.
6. Stop node 2. After the grace period it is NotReady, and its pods come back on nodes 1 and 3. The Service keeps answering.
7. A NodePort Service answers on every node's IP.
8. `sax k get/apply/delete/logs/exec` do the same as kubectl for these cases.

**API types in the MVP:**
- core/v1: Namespace, Node, Pod, Service, Endpoints, ConfigMap, Secret, Event, ServiceAccount (stub);
- apps/v1: Deployment, ReplicaSet;
- discovery.k8s.io/v1: EndpointSlice;
- node.k8s.io/v1: RuntimeClass;
- coordination.k8s.io/v1: Lease (node heartbeats).

**Out of the MVP:**
- 3 control-plane servers (HA): phase 2;
- Ingress, PersistentVolumes, StatefulSet, DaemonSet, Job/CronJob: phase 2;
- RBAC, CRDs, admission webhooks, server-side apply: phase 3;
- Mac hosts: phase 2, as sax machines;
- autoscaling, network policies: phase 4.

### MVP steps (each is a PR with tests)

| Step | Content |
|---|---|
| k0.0 | The `k` module skeleton: `kube/` Go module, the `sax-k` binary (`--module-version`, `server`, `agent`), `sax k` / `sxk` dispatch and the `sxk` link, the missing-module prompt, and the module in the build and the packages. |
| k0.1 | The storage layer: a revisioned KV (bbolt) with list-at-revision, watch from a revision, compaction, transactions with compare-on-revision. Behaves like etcd's subset, so Raft can replace it later. |
| k0.2 | API server core: TLS and client-certificate auth, discovery, generic REST storage for any registered type (CRUD, list options, watch, the three patches, the Table format, Status errors), defaulting and validation from `k8s.io/api`. Test: kubectl get/apply/delete for ConfigMaps and Namespaces. |
| k0.3 | Controllers runtime: informers on our own watch, work queues, leader lock. Deployment → ReplicaSet → Pod (rolling updates, `kubectl rollout`), garbage collection by ownerReferences, Namespace deletion. |
| k0.4 | Scheduler: filters (resources, nodeSelector, node affinity basics, taints/tolerations, runtimeClass support) and scoring (spread by node, then least allocated); binds pods. |
| k1.1 | saxlet: registers its Node and a heartbeat Lease, watches its pods, runs container pods on the engine (sandbox + containers, init containers, env, ConfigMap/Secret env and volumes, emptyDir, hostPath, resources), restart policy, liveness/readiness/startup probes, status. |
| k1.2 | saxlet streaming: `pods/log` (follow), `pods/exec` (WebSocket v5 and SPDY, as kubectl negotiates), proxied by the server. |
| k1.3 | Micro-VM pods through saxvm; node labels and a capacity for VM pods. |
| k2.1 | Networking: a pod CIDR per node, WireGuard between nodes (kernel WireGuard, or wireguard-go without it), routes, masquerade for egress. |
| k2.2 | Services: EndpointSlice controller, ClusterIP and NodePort through nftables on every node, session affinity none/ClientIP. |
| k2.3 | Cluster DNS in saxlet: `svc.cluster.local` names, pod resolv.conf, upstream forwarding. |
| k3.1 | `sax k init` / `join` / `status` / `kubeconfig`, certificates and join tokens, systemd units in the packages, node lifecycle (NotReady, eviction after a timeout, pod rescheduling). |
| k3.2 | `sax k` / `sxk` commands (get/apply/delete/describe/logs/exec/scale/rollout), the `k` module in the release (tarballs, `modules.json`, the `sax-k` deb/rpm, `sxk` link), and the 3-VM end-to-end test in CI. Release. |

## 6. Phases after the MVP

| Phase | Content |
|---|---|
| 2: production basics (steps below) | 3 control-plane servers on Raft (HA) with backup/restore of the store; Ingress with a built-in controller and automatic TLS (ACME); PersistentVolumes with a local-path provisioner and sax volume backups; StatefulSet, DaemonSet, Job, CronJob, PodDisruptionBudget; port-forward and attach; Mac hosts as sax machines |
| 3: the ecosystem | RBAC, ServiceAccounts and their tokens, admission webhooks, CRDs (apiextensions/v1), server-side apply; helm install and Argo CD work unchanged (CI tests); one VM per pod for saxvm, VM resource limits, faster VM start from snapshots |
| 4: full compatibility | The CNCF conformance suite in CI, to 100%; HorizontalPodAutoscaler and metrics; NetworkPolicy; certification |
| 5: sax experience | `sax cmm` deploys a compose project to the cluster; sax views with a tab per pod; MCP tools for agents; monitor alerts for pods and nodes; a dashboard |

Phase 2, step by step (each its own release):

| Step | Content |
|---|---|
| k4.1 | `batch/v1`: Job (NonIndexed and Indexed, parallelism, backoffLimit with the pod failure backoff, activeDeadlineSeconds, suspend, ttlSecondsAfterFinished) and CronJob (schedules in a time zone, concurrency policies, starting deadlines, history limits). |
| k4.2 | DaemonSet: a pod per eligible node (node selectors, affinity, taints), rolling updates with maxUnavailable or maxSurge, OnDelete, ControllerRevisions for `kubectl rollout history` and `undo`. |
| k4.3 | StatefulSet: ordered or parallel pods with stable names and hostnames under a headless Service, scaling from the top, rolling updates with a partition, OnDelete, ordinals, ControllerRevisions. (volumeClaimTemplates come with k4.6.) |
| k4.4 | PodDisruptionBudget and the eviction API, so `kubectl drain` works. |
| k4.5 | `kubectl port-forward` (SPDY, and SPDY tunneled through a WebSocket, as kubectl 1.30+ sends it) and `attach` (and so `kubectl run -i`). A forward connects to the pod's IP from its node, so a port the pod binds to 127.0.0.1 only is out of reach. |
| k4.6 | PersistentVolumes, claims and StorageClasses. The binder binds a claim to the smallest available volume that fits (hostPath and local volumes). The built-in default class `local-path` waits for the claim's first pod: the scheduler picks its node, the provisioner makes a directory there, and the pod's later replacements follow the volume. A released local-path volume is deleted by its node's agent once no pod there mounts it. StatefulSet volumeClaimTemplates, with the retention policy. Not yet: claim expansion, snapshots, CSI, and the pvc-protection finalizer. |
| k4.7 | Ingress and IngressClass, with a built-in default class `sax`: every node's agent serves its Ingresses on :80 and :443 (`--ingress-http`, `--ingress-https`), routing by host (wildcards too) and path (Exact, then the longest Prefix) to the ready endpoints of their Services, with TLS certificates from Secrets by SNI; the controller puts the ready nodes' addresses in their status. Ingresses annotated `kubernetes.io/tls-acme: "true"` get certificates over ACME HTTP-01 (Let's Encrypt, or the server's `--acme-directory`), renewed 30 days before they expire; every node answers the challenges. Not yet: DNS-01 (so wildcard certificates), annotations for rewrites, redirects or timeouts. |
| k4.8 | Backup and restore of the store: `sax k backup FILE` takes a consistent copy of the running server's store (the admin only), `sax k restore FILE` puts one back with the server stopped, the revision moved past the old one's and history compacted, as etcd's `--bump-revision --mark-compacted`, so clients and agents relist. |
| k4.9 | 3 control-plane servers on Raft (HA), on etcd's raft library (Apache-2.0). k4.9a: the store replicated (writes through the Raft log, linearizable reads, snapshots that carry the store). k4.9b: every server runs on Raft (a cluster of one until others join); `sax k token create --control-plane` and `sax k join --control-plane` add servers, which get the CA; the kubernetes service lists the servers the leader reaches; the leader compacts; a restore starts a control plane of one. k4.9c: every server's certificate carries the kubernetes service's names, so clients fail over: agents dial the servers the kubernetes service lists in turn, and set aside one whose /readyz fails (it lost its quorum); `sax k` on a server's machine does the same from the server's list; Raft messages carry the cluster's id, so a restored server's old peers cannot reach it; `sax k members` lists the servers and removes one; the 3-node end-to-end test runs three servers and loses one. |
| k4.10 | Backups of persistent volumes: `sax k volume backup CLAIM|pv/NAME FILE` streams a hostPath or local volume's files (a tar, gzipped unless FILE ends in .tar; `-` for stdout) from its node's agent through the API server (the admin only), checked whole before the file is kept; `sax k volume restore ... [--replace]` fills it back, extracted beside the volume first and swapped in only once whole, refused while a pod uses the volume. Owners, modes, times, symbolic and hard links are kept; devices and FIFOs left out. Not yet: pausing the pods during a backup, scheduled backups with rotation. |
| k4.11 | Mac hosts as nodes, through sax machines: `sax k join` on a Mac puts the Linux sax-k (shipped in the Mac's k module) on the sax machine's data disk and joins there; the node agent runs as a machine service, which the machine's init (sax-init) starts at boot and restarts. The machine is behind the Mac's NAT, so it joins `--behind-nat`: it opens WireGuard tunnels to the other nodes (with keepalives), they keep the endpoint its packets come from instead of an address, and its node address is its tunnel's, which the API server reaches (checking the agent's certificate by node name) for logs, exec and port-forward. Not yet: two nodes behind NAT reaching each other's pods, node ports and Ingress on a Mac node from outside, a Mac in the control plane. |

Phases 3 to 5 run in waves of parallel lanes, each lane its own branch
that owns its packages; a wave is one release.

| Wave | Lanes |
|---|---|
| 0 | k5.0, the seams the lanes need (below) |
| 1 | A: k5.1 objects without a Go type, k5.2 CRDs. B: k5.3 RBAC, k5.4 ServiceAccount tokens. C: k5.7 one VM per pod, VM limits, snapshots. D: k6.2 NetworkPolicy. E: k6.1 metrics and HorizontalPodAutoscaler. F: k7.1–k7.4 `sax cmm` to a cluster, MCP tools, monitor alerts, views |
| 2 | A: k5.5 server-side apply. B: k5.6 admission webhooks. Then k5.8: helm charts and Argo CD unchanged, in CI. F: k7.5 the dashboard |
| 3 | The conformance failures, a lane per SIG, until the suite passes |
| 4 | Upgrades between releases, hardening, the conformance results for certification |

| Step | Content |
|---|---|
| k5.0 | The seams for parallel lanes. Requests carry their user (a client certificate's, or an Authenticator's: bearer tokens); every resource request asks the Authorizer, if one is set; every write goes through the Admitters (Mutate, then Validate; deletes Validate), so RBAC, tokens and webhooks plug in without changing the write path. Kinds and controllers register themselves from their own files. ServiceAccounts, and a default one in every namespace. The 3-node test is cluster-up.sh and a file per step (e2e.d, `STEPS=` runs some). The conformance suite (Kubernetes' e2e.test) and a helm and Argo CD smoke test run every night on a 3-node cluster (kube-conformance.yml), reporting the pass rate and the failures by SIG, never blocking. |
| k5.1 | Objects without a Go type: a kind can be served as unstructured objects whose schema (from `k8s.io/apiextensions-apiserver`: structural schema, pruning, defaulting, validation) prunes unknown fields (but under `x-kubernetes-preserve-unknown-fields`), reports them as `fieldValidation` asks, defaults and validates. A strategic merge patch answers 415; JSON and merge patches work; the table is Name and the kind's own columns. |
| k5.2 | CustomResourceDefinitions (apiextensions.k8s.io/v1): validated (names, scope, versions, a structural schema, printer columns, scale paths), NamesAccepted then Established; every server serves the established ones, learning them from the store, with discovery and OpenAPI v3 kept live; objects stored at the storage version (conversion None; webhook conversion answers 501); status and scale subresources, printer columns, selectable fields; deleting a CRD deletes its objects first. The garbage collector follows custom resources as owners and dependents. Not yet: CEL rules, ratcheting, webhook conversion, /openapi/v2, protobuf for custom resources. |
| k5.3 | RBAC (rbac.authorization.k8s.io/v1): the four kinds, an authorizer matching rules as Kubernetes does (verbs, groups, resources and subresources, resource names, non-resource URLs) from a watched cache, escalation prevention (escalate, bind), ClusterRole aggregation, the bootstrap policy reconciled at start (cluster-admin, admin, edit, view, system:discovery, system:node; system:masters bound to cluster-admin), the access reviews (`kubectl auth can-i`, `--list`, `whoami`) and impersonation. Nodes get the role-based system:node, cluster-wide. Not yet: a Node authorizer and NodeRestriction. |
| k5.4 | ServiceAccount tokens: a signing key made at init and given to joining servers, TokenRequest (`kubectl create token`; bound to a pod or secret, with audiences and expiry), a bearer-token authenticator (system:serviceaccount:NS:NAME), admission that defaults a pod's account and mounts its token, the cluster CA and its namespace, a kube-root-ca.crt ConfigMap in every namespace, and the agent filling projected and downwardAPI volumes, renewing tokens. Not yet: legacy secret tokens, TokenReview, OIDC discovery. |
| k5.5 | Server-side apply: `PATCH` with `application/apply-patch+yaml` (or `+cbor`) merges by field ownership through apimachinery's field manager on structured-merge-diff. `fieldManager` is required, `force` takes ownership, a conflict answers 409 naming the managers and fields, and an apply to a missing object creates it; `dryRun` and `fieldValidation` work on apply. Built-in kinds merge by client-go's generated schema, CRDs by their structural schemas, kinds without one by the deduced type. managedFields are kept on every write and capped as Kubernetes caps them; `kubectl apply --server-side` takes over from client-side apply. Not yet: apply to `/scale`, ownership across HPA versions, managedFields for writes admission webhooks make. |
| k5.6 | Admission webhooks (admissionregistration.k8s.io/v1): Mutating- and ValidatingWebhookConfigurations, validated as Kubernetes does, read from a watched cache and called after the built-in admission with AdmissionReview v1: rules, matchPolicy, namespace and object selectors, CEL matchConditions, failurePolicy, timeouts, dryRun with sideEffects, JSONPatch mutations and reinvocation; validating webhooks in parallel. A webhook is reached by URL or through a Service's ready endpoints, checked against caBundle. CRDs with conversion strategy Webhook convert through ConversionReview v1. Not yet: warnings and audit annotations from webhooks, v1beta1 reviews, MutatingAdmissionPolicy. |
| k5.7 | One micro-VM per saxvm pod: the sandbox boots a pod VM through a new engine pod-VM mode, and the pod's containers join it, each with its own root, sharing its network and IPC; volumes over virtiofs; logs, exec, attach and port-forward per container. The VM is sized from the pod's limits (or requests) and the RuntimeClass overhead. Not yet: boot from snapshots, per-container limits inside the VM, a PID namespace per container. |
| k5.8 | The ecosystem on a real cluster: kube-ecosystem.yml (PRs, nightly, by hand) runs `kube/test/ecosystem.sh` on the 3-node harness and writes a pass/fail table: helm create's chart (install, helm test, upgrade, rollback, uninstall), cert-manager issuing a certificate, the redis chart as a StatefulSet keeping its data across pods, and Argo CD (installed, an Application created through its API, the guestbook synced and running). Running them fixed RBAC list/watch by name, the scheduler's spread of pods that ask for nothing, optional ConfigMap keys, emptyDir and local-path permissions, stalled image pulls, upstream DNS on nodes with only a loopback resolver, and the missing /openapi/v2. Not yet: the core v1 Events API, /openapi/v2's type definitions. |
| k5.9 | CEL: CRD `x-kubernetes-validations` (messageExpression, reason, fieldPath, optionalOldSelf, transition rules) compiled at CRD validation with Kubernetes' cost limits, checked on every write and ratcheted on update. ValidatingAdmissionPolicy and its binding: resource rules, selectors, matchConditions, variables, params (ConfigMaps or custom resources, by name or selector), failurePolicy, and Deny, Warn (a Warning header) and Audit. Not yet: typeChecking, matchPolicy Equivalent, auditAnnotations, MutatingAdmissionPolicy. |
| k5.10 | Auth follow-ups: a Node authorizer before RBAC (a node reads only the secrets, ConfigMaps and claims of its own pods, its own lease, its pods' tokens) and NodeRestriction admission (its own Node and pods' status only; no node-created pods; restricted labels); the system:node role narrowed to what nodes need. TokenReview, service-account issuer discovery with a JWKS of every server's key, and legacy service-account token Secrets. Not yet: control-plane servers' own agents still act as the admin; one issuer only. |
| k6.1 | Resource metrics: every agent serves `/metrics/resource` (kubelet's names) from the engine's stats and /proc; the server scrapes the Ready nodes and serves metrics.k8s.io/v1beta1 (`kubectl top`). HorizontalPodAutoscalers (autoscaling/v2, v1 by conversion) with Kubernetes' algorithm: cpu and memory as utilization or average value, tolerance, stabilization windows, behavior policies, conditions; through the target's scale subresource. Not yet: Pods, Object and External metrics, custom resources as targets. |
| k6.2 | NetworkPolicy (networking.k8s.io/v1), validated as Kubernetes does, enforced by every node's agent in iptables (as the service proxy is), one restore per sync: ingress at the destination's node, egress at the source's, by pod IP after the proxy's DNAT; replies, the node's own addresses and the node's cluster DNS always pass; named ports resolve. Not yet: IPv6 ipBlocks, host-network pods, logging drops. |
| k7.1 | `sax cmm up/down/ps/config --k` deploy a compose project to a sax k cluster through `sax k`: services as Deployments, ports as Services (NodePort when published), named volumes as claims, configs and secrets, `x-sax-k.runtime: vm` as saxvm, all labelled by project. Bind mounts are refused. Not yet: Ingress, build and push. |
| k7.2 | MCP tools for agents: k_get, k_apply, k_delete, k_logs, k_exec and k_status (bounded output; problems found: NotReady, CrashLoopBackOff, OOMKilled, pull errors, long Pending, failed Jobs). |
| k7.3 | `sax cm monitor --kubeconfig FILE|auto` alerts on a cluster: a node NotReady and Ready again, CrashLoopBackOff, OOMKilled, a pod Pending too long, a failed Job, through the same cooldown and webhooks. Off by default. |
| k7.4 | `sax kview` (and `sax cmm view --k`) opens a sax session with a tab per pod, each following its logs, or with `--exec` a shell in it. Not yet: closing the tabs of pods that are gone. |
| k7.5 | `sax k dashboard [--listen ADDR]`: a web dashboard of the cluster on localhost, with the kubeconfig's rights, behind a per-run token kept as an HttpOnly SameSite=Strict cookie. Overview (nodes with metrics, pods per node, problems), workloads with scale, restart and delete, pods with followed logs, services, ingresses, claims, CRDs and their objects, and a YAML view; changes pushed to the browser over SSE; plain HTML/CSS/JS under a strict CSP. Not yet: Events (sax k keeps none yet), watches on custom objects, TLS beyond localhost. |
| k8.1 | Events: core/v1 `events` and `events.k8s.io/v1` Event, stored once and readable, writable and watchable through either version with upstream's field mapping, validated as upstream (strict create and immutable fields for v1), with each version's field selectors and kubectl's table. They expire after `--event-ttl` (default 1h): the leader deletes them in batches, each delete conditional on the revision it read. The scheduler, the controllers and the agent (as `kubelet`) record upstream's reasons through client-go's broadcaster and correlator. Not yet: the scheduler and controllers write core/v1 rather than events.k8s.io/v1. |
| k8.2 | The rest of kube-apiserver 1.37's default API surface: core Endpoints, PodTemplates, ReplicationControllers (with a controller), LimitRanges, ResourceQuotas, ComponentStatuses; the storage CSI kinds, VolumeAttachments, VolumeAttributesClasses; PriorityClasses with priority admission; resource.k8s.io/v1 (DRA) kinds; CSRs with approval, ClusterTrustBundles, PodCertificateRequests; FlowSchemas and PriorityLevelConfigurations; IPAddresses, ServiceCIDRs; APIServices (a local one per group version); deletecollection; aggregated discovery v2. A test keeps the gap to upstream explicit. Not yet: quota and limit enforcement, API priority and fairness, DRA allocation, MutatingAdmissionPolicy, StorageVersionMigration, proxying to aggregated API servers. |
| k8.3 | OpenAPI: /openapi/v2 and /openapi/v3 (discovery and a document per group version) as kube-apiserver serves them: each resource's routes built as Kubernetes' installer builds them, the documents made by kube-openapi's builders from Kubernetes' published v1.37.0 definitions (an embedded asset, reproducible with go generate), CRDs' built and merged by apiextensions-apiserver's builder and rebuilt when CRDs change; ETag, gzip and protobuf for v2, hashed immutable URLs for v3. `kubectl explain` (built-in kinds and CRDs) and `apply --validate=strict` work. Not yet: real schemas for metrics.k8s.io. |
| k8.4 | sig-network conformance, 28 → 46 of 47 on a 3-node cluster: the pods, services and nodes proxy subresources; an Endpoints controller and EndpointSlice mirroring, the `kubernetes` Endpoints, upstream's slice manager label; host ports in the node's iptables by address and protocol; hostNetwork pods on the node's network; writes to /status keep labels and annotations; DNS: `dnsPolicy: None` resolv.conf and a subdomain's FQDN in /etc/hosts. Also from wave 2's conformance run: a binding's empty roleRef.apiGroup defaulted (22 tests), the namespaces finalize subresource. Not yet: Service endpoints latency under parallel load (watch delivery lags; needs profiling). |
| k8.5 | sig-node conformance (and sig-storage's ConfigMap, Secret, projected, downward API and emptyDir tests), 105 → 175 of 180 on a 3-node cluster. The agent: a managed /etc/hosts with hostAliases, lifecycle hooks, termination messages, resourceFieldRef, subPathExpr, sysctls, activeDeadlineSeconds, kubelet's condition reasons, volumes updated in place by an atomic writer, one memory tmpfs per pod, fsGroup and supplementalGroups, ephemeral and sidecar containers, 63-character hostnames. The server: sysctl validation, the ephemeralcontainers subresource, logs over a WebSocket, immutable Secrets, a generation on graceful delete; the scheduler filters by RuntimeClass handler. Not yet: in-place resize (pods/resize), image volumes. |
| k9.1 | The store under load: a load test (`storetest`, `SAXK_LOAD=full|heavy`: up to 300 writers, 200 watchers and quorum readers, on one server and a 3-server Raft cluster, failing if the leader changes); group commit (one fsync for every waiting write, each with its own revision and outcome); an in-memory watch cache (8192 events or 64 MiB) falling back to the log; log scans that read keys first; a replica applies a Ready's entries in one commit, and the leader sends before it saves. 3 servers, 300 writers: 53 → 1803 writes/s, write p50 5.6s → 164ms, quorum read p50 4.9s → 168ms. Not yet: apply off the Raft loop, combined ReadIndex calls, paged lists without a log scan. |
| k9.2 | In-place resize and image volumes: the last open sig-node conformance tests, 4 of 4 passing on a 3-node cluster. The server: the `pods/resize` subresource (resources and resize policies only, counting the generation) with upstream's validation and messages; requests defaulted to limits; image volumes' pull policy defaulted. The agent: cgroup limits as kubelet sets them; resizes allocated if the node can hold them (else `PodResizePending`, Infeasible), applied in place through the engine's update or by a restart per `resizePolicy`; `allocatedResources`, `resources` and `PodResizeInProgress` in the status; image volumes pulled by their policy, filled once from the image and mounted read-only. Not yet: pod-level resources on the node, Deferred resizes, resizing micro-VM pods. |
| k9.3 | Control-plane servers' agents act as their node: the agent has its node certificate signed with its kubeconfig's user, then authenticates with that certificate only, so the Node authorizer and NodeRestriction limit server agents as they do workers. Existing servers switch when the agent restarts. The agent logs the API server's SelfSubjectReview answer at start and warns if it isn't its node; step 033 checks all 3 servers' agents. |
| k9.4 | Upgrade test: `kube/test/upgrade.sh` brings up the 3-node harness on the latest release, creates workloads (Deployment and NodePort Service, StatefulSet with a claim, Secret, ConfigMap, CRD, RBAC), upgrades each server and then each agent in turn while probing the API and the Service (max gap 15s), then checks objects and data on all 3 servers, that no pod restarted, and that the new features work. Workflow `kube-upgrade.yml` on PRs to kube/, nightly and by hand. v1.48.0 → wave 4 passed on arm64 with 0s gaps. |
| k10.2 | api-machinery conformance: MutatingAdmissionPolicies and their bindings (admissionregistration.k8s.io/v1, ApplyConfiguration and JSONPatch through k8s.io/apiserver's CEL patchers, matchConditions, variables, params, failurePolicy, IfNeeded reinvocation); webhooks on CONNECT (exec, attach, port-forward), mutated objects defaulted again; `metadata.finalizers` hold deletes and a namespace deletes its pods first; lists' remainingItemCount and an inconsistent continue token once a page's revision is compacted; fieldValidation on custom resources' apply as Kubernetes reports it; StorageVersionMigrations; discovery at /api/ and /apis/; 406 for a review as a Table. 20 of the 21 targeted tests pass on a 3-node cluster. Not yet: the aggregator's proxying to extension API servers. |
| k10.3 | Trust bundles, pod certificates and PV status: the conformance tests for ClusterTrustBundle projection (9), Projected PodCertificate (6), "should mount an API token into pods" and PersistentVolumes CSI Conformance (2), all passing on a 3-node cluster. The agent projects `clusterTrustBundle` sources (by name, or by signer and label selector; a missing bundle keeps the pod waiting unless optional) and `podCertificate` sources (a key and a PodCertificateRequest owned by the pod, the credential written once issued and asked again at refresh time, as kubelet does). The server validates both sources as upstream; nodes may read ClusterTrustBundles and create PodCertificateRequests for themselves; tokens carry the node's UID; CSI PersistentVolumes are stored and validated. Not yet: mounting CSI volumes, upstream's UID checks on PodCertificateRequests. |

## 7. Testing

- Unit tests with -race and 80%+ coverage for each package. The storage, watch and patch code get table tests modeled on Kubernetes' own cases.
- API compatibility: CI runs the pinned real kubectl and helm against a server started in the test. Each row of section 3 has a test.
- End to end: 3 Linux VMs. Locally, three OrbStack machines like the canary. In CI, three VMs or a nested-KVM runner for saxvm pods.
- Conformance (phase 4): Kubernetes' e2e.test, every night (kube-conformance.yml, from k5.0), tracked as a pass count that only goes up.

## 8. Risks

| Risk | Mitigation |
|---|---|
| API surface creep: compatibility is large and subtle (watch, patch, Table output, error shapes) | The kubectl/helm tests in CI define "done"; reuse `k8s.io/apimachinery` for patches, selectors and serialization instead of rewriting them |
| Storage correctness (revisions, watch, compaction), especially with Raft later | Build an etcd-like interface first, with a test suite we can run against both backends |
| Networking across hosts and clouds (MTU, NAT, firewalls) | WireGuard with a fixed MTU; a `sax k status` check of each node pair; document the ports |
| Micro-VMs need KVM; many cloud VMs have no nested virtualization | Advertise `saxvm` only where KVM works; container pods work everywhere |
| Scope: this is a multi-year product | Every milestone ships something usable: the MVP is a real small cluster |

## 9. Open questions

1. Where the MVP's end-to-end CI runs: GitHub-hosted runners (no nested KVM, so container pods only) or a self-hosted runner for saxvm pods.
2. License and notices for reused `k8s.io` code (Apache-2.0, like sax).
