# `t3-ate` architecture

`t3-ate` maps local T3 Code Agent Client Protocol (ACP) threads on the operator workstation node to allowlisted in-cluster `kagent` Agents backed by Agent Substrate (`ate.dev`) gVisor sandboxes. T3 Code invokes a local stdio binary (`t3-ate-acp`) that speaks HTTP/SSE over a host-proxied Unix socket to the in-cluster `t3-ate-bridge` pod, which owns `kagent` sessions and `ate.dev` actor lifecycle controls without exposing any cluster ingress or kubeconfig to T3.

```mermaid
flowchart TB
  subgraph OperatorNode["Operator workstation node (trusted: user jomcgi)"]
    T3["T3 Code (uid: jomcgi)"]
    ACP["t3-ate-acp (ACP JSON-RPC over stdio)"]
    CSOCK["/run/t3-ate-client/bridge.sock (0600 jomcgi:jomcgi)"]
    PROXY["systemd-socket-proxyd (DynamicUser, grp t3-relay, AF_UNIX only)"]
    BSOCK["/run/t3-ate-bridge/bridge.sock (0660 65532:65532)"]
  end

  subgraph Cluster["Home cluster (k3s + Cilium)"]
    subgraph NsT3Ate["Namespace: t3-ate (trusted: projected SA tokens)"]
      BRIDGE["t3-ate-bridge pod (replicas=1, Recreate, nonroot 65532, zero ingress CNP)"]
      CM["ConfigMap: t3-ate-bridge (/etc/t3-ate/config.json)"]
    end

    subgraph NsKagent["Namespace: kagent"]
      KAGENT["kagent-controller:8083 (A2A HTTP/SSE + SessionService gRPC)"]
    end

    subgraph NsAte["Namespace: ate-system"]
      ATE["ate-api-server:443 (Actor + EgressPolicy gRPC)"]
    end

    subgraph NsAgent["Agent atespace namespace(s) (untrusted: model/tool execution)"]
      ACTOR["gVisor sandbox actor (session-<id>)"]
    end
  end

  T3 <--> ACP
  ACP <--> CSOCK
  CSOCK <--> PROXY
  PROXY <--> BSOCK
  BSOCK <--> BRIDGE
  CM -.-> BRIDGE
  BRIDGE -->|"Bearer JWT (aud: kagent-invocation)"| KAGENT
  BRIDGE -->|"TLS (ClusterTrustBundle) + Bearer JWT (aud: api.ate-system.svc)"| ATE
  KAGENT --> ACTOR
  ATE --> ACTOR
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `t3-ate-acp` | Local ACP JSON-RPC stdio provider spawned by T3 Code; translates ACP sessions and slash commands to bridge HTTP/SSE calls. | `projects/home-cluster/platform/t3-ate/acp/`, `cmd/t3-ate-acp/` | Built from `main` | Prompts from local user `jomcgi`; streamed output from `t3-ate-bridge`. | None (connects to `/run/t3-ate-client/bridge.sock` owned `0600 jomcgi:jomcgi`). |
| `t3-ate-bridge.socket` / `.service` | Host `systemd-socket-proxyd` relay bridging `/run/t3-ate-client/bridge.sock` to `/run/t3-ate-bridge/bridge.sock`. | `projects/home-cluster/nodes/t3-ate-bridge.{socket,service,conf}`, `install-t3-ate-socket.sh` | Repo units | Byte streams from local user `jomcgi`. | Group `t3-relay` (GID `65532`) access to `/run/t3-ate-bridge`; `IPAddressDeny=any`. |
| `t3-ate-bridge` | In-cluster bridge enforcing the agent allowlist, managing `kagent` sessions/turns, and querying `ate-api-server` actor status and egress policy. | `projects/home-cluster/platform/t3-ate/bridge/`, `cmd/t3-ate-bridge/` | Chart `0.1.0` | Local socket requests from the operator node; A2A event streams from `kagent` actors. | Projected SA JWTs (`kagent-invocation`, `api.ate-system.svc`); GHCR image pull secret `ghcr-imagepull-secret`. |
| `ate` client | Direct gRPC client for `substrate.ateapi.v1.Control` (`GetActor`, `SuspendActor`, `RevertActor`, `GetActorEgressPolicy`) with live-reloading podcert CA bundle. | `projects/home-cluster/platform/t3-ate/ate/` | Built with bridge | gRPC responses from `ate-api-server`. | Reads projected SA JWT (`api.ate-system.svc`) per RPC. |
| `protocol` | Shared Go JSON/SSE wire contract between `t3-ate-acp` and `t3-ate-bridge`. | `projects/home-cluster/platform/t3-ate/protocol/` | Built with bridge and ACP | None (types and validation helpers). | None. |

## Trust boundaries and security controls

### Host-to-pod socket isolation (designed)

- `t3-ate-bridge` serves its HTTP/SSE API only on `/run/t3-ate-bridge/bridge.sock` (`--api-unix-only=true`). TCP `:8080` serves only `/healthz` and `/readyz` for kubelet probes.
- The `CiliumNetworkPolicy` (`t3-ate-bridge`) sets `enableDefaultDeny: {ingress: true, egress: true}` and `ingressDeny: [{fromEntities: [all]}]`, denying all cluster and external ingress.
- On the operator node, `t3-ate-bridge.socket` exposes `/run/t3-ate-client/bridge.sock` (`0600 jomcgi:jomcgi` inside `/run/t3-ate-client` `0700`). `t3-ate-bridge.service` runs `systemd-socket-proxyd` with `DynamicUser=yes`, `SupplementaryGroups=t3-relay` (GID `65532`), `RestrictAddressFamilies=AF_UNIX`, and `IPAddressDeny=any`. User `jomcgi` is never a member of `t3-relay`.

### Admission guards (designed)

- `factory-t3-ate-socket` (`edge-admission`) reserves `/`, `/var`, `/run`, `/var/run`, `/run/t3-ate-bridge`, `/run/t3-ate-client`, and `..` paths. Only `replicaset-controller` admitting a pod in `t3-ate` owned by ReplicaSet `t3-ate-bridge-*` with `serviceAccountName: t3-ate-bridge` may mount `/run/t3-ate-bridge` (`type: Directory`).
- `factory-t3-ate-bridge-owners` (`edge-admission`) restricts creating or updating `t3-ate-bridge*` Deployments, ReplicaSets, ConfigMaps, Services, and ServiceAccounts in `t3-ate` to `argocd-application-controller`, `deployment-controller`, and `generic-garbage-collector`.
- `factory-edge-routes` (`edge-admission`) forbids Gateway API routes in namespace `t3-ate`.
- `pod-security.yaml` and `pod-host-access` exempt `t3-ate` strictly for its `/run/t3-ate-bridge` `hostPath` while the container enforces `runAsNonRoot: true`, UID/GID `65532`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, and `RuntimeDefault` seccomp.

### Narrow egress, private image pull, and pinned identity (designed)

- `t3-ate-bridge` egress is limited by Cilium to `kube-system/kube-dns:53`, `kagent/kagent-controller:8083` (admitted by `networkPolicy.t3AteBridge.enabled: true` in `projects/factory/deploy/values.yaml`), `ate-system/ate-api-server:443` (admitted via namespace label `ate.dev/api-access: "true"`), and `kube-apiserver` when `discoverAllAgents` (read-only `ClusterRole` on `api.kagent.dev/agents`) or `delegatedIdentities` (namespaced `resourceNames`-scoped `serviceaccounts/token` `TokenRequest`) is enabled.
- `OnePasswordItem/ghcr-imagepull-secret` mirrors the `ghcr-read-permissions` item from the `k8s-homelab` 1Password vault (allowlisted for `t3-ate` in `projects/home-cluster/platform/onepassword/admission.yaml`) and is referenced by `imagePullSecrets`.
- `ServiceAccount/t3-ate-bridge` disables default token automount and carries `Prune=false,Delete=false` and `helm.sh/resource-policy: keep` so its UID (which `kagent` binds to session ownership) is preserved across upgrades.
- Deployment uses `replicas: 1` pinned to the operator workstation node (via `factory.jomcgi.dev/agents` `DoesNotExist` node affinity) with `strategy.type: Recreate` so an exiting pod unlinks `bridge.sock` before its replacement binds it.

**Why.** A host-proxied Unix socket mirrors `projects/home-cluster/platform/t3`, avoids exposing any cluster ingress or giving T3 Code kubeconfig credentials, and requires zero patches to T3 Code by speaking standard ACP over stdio.

## Protocol and request flow

1. **Discovery (`GET /v1/agents`)**: `t3-ate-bridge` loads `/etc/t3-ate/config.json` from its ConfigMap and, when `discoverAllAgents: true`, dynamically lists `api.kagent.dev/v1alpha3` `Agent` resources across the cluster (merging optional static display/repo metadata overrides and applying any `excludeNamespaces`/`excludeAgents` filters).
2. **Lazy thread creation (`POST /v1/threads`, `GET /v1/threads/{id}`)**: `t3-ate-acp` defers `kagent` session creation until the first non-slash prompt so passive probes create zero actors and users can switch agents before sending. Thread titles carry a `[t3:<acpSessionID>]` prefix for stateless `session/load` and `session/resume` across restarts.
3. **Turn streaming (`POST /v1/threads/{id}/turns`)**: `t3-ate-bridge` streams `kagent` A2A events as SSE (`phase`, `started`, `text`, `thought`, `tool_call`, `tool_result`, `usage`, `done`), auto-reverts crashed sessions, and retries transient actor placement waits. `t3-ate-acp` translates SSE events into ACP `session/update` notifications.
4. **Actor controls (`POST /v1/threads/{id}/{suspend,revert,cancel}`, `DELETE /v1/threads/{id}`)**: Slash commands (`/ate-status`, `/ate-egress`, `/ate-suspend`, `/ate-revert`, `/ate-delete`, `/ate-agents`) call bridge endpoints backed by `ate-api-server` and `kagent` `SessionService`.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Publish `t3-ate` image/chart and reconcile `t3-ate` Application on the home cluster | PR rollout | `designed` |
| Install and activate `t3-ate-bridge.socket` and `pod-security.yaml` on the operator node | Operator setup | `designed` |
| Bind `system:serviceaccount:t3-ate:t3-ate-bridge` in allowlisted `ate` atespaces | Operator setup | `designed` |
