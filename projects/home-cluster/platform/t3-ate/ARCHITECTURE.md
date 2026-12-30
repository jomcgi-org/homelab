# `t3-ate` architecture (v2)

`t3-ate` maps local T3 Code Agent Client Protocol (ACP) threads on the operator workstation node to an authorized registry of direct Agent Substrate (`ate.dev`) and Factory v2 Temporal targets (defaulting to `t3-operator` on scale-to-zero Systrap). T3 Code invokes a local stdio binary (`t3-ate-acp`) that speaks HTTP/SSE over a host-proxied Unix socket to the in-cluster `t3-ate-bridge` pod, which streams live turn SSE from `factory-artifacts`, sends SPIFFE-mTLS Temporal attach/`/steer`/`/decide` RPCs to `temporal-server`, and invokes `ate-api-server` actor controls without exposing cluster ingress or kubeconfig to T3.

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
    subgraph NsT3Ate["Namespace: t3-ate (trusted: projected SA tokens + podidentity)"]
      BRIDGE["t3-ate-bridge pod (replicas=1, Recreate, nonroot 65532, zero ingress CNP)"]
      CM["ConfigMap: t3-ate-bridge (/etc/t3-ate/config.json)"]
    end

    subgraph NsFactory["Namespace: factory"]
      ART["factory-artifacts:8080 (grants + live turn SSE + transcripts)"]
      TMP["temporal-server:7233 (SPIFFE mTLS attach /steer /decide)"]
    end

    subgraph NsAte["Namespace: ate-system"]
      ATE["ate-api-server:443 (Actor + EgressPolicy gRPC)"]
    end

    subgraph NsPool["Scale-to-zero Systrap & KVM pools"]
      ACTOR["t3-operator / coder-v2 / reviewer-v2 gVisor actors"]
    end
  end

  T3 <--> ACP
  ACP <--> CSOCK
  CSOCK <--> PROXY
  PROXY <--> BSOCK
  BSOCK <--> BRIDGE
  CM -.-> BRIDGE
  BRIDGE -->|"Bearer JWT (aud: factory-artifacts)"| ART
  BRIDGE -->|"SPIFFE mTLS (podidentity.podcert.ate.dev)"| TMP
  BRIDGE -->|"TLS (servicedns.podcert.ate.dev) + Bearer JWT (aud: api.ate-system.svc)"| ATE
  ATE --> ACTOR
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `t3-ate-acp` | Local ACP JSON-RPC stdio provider spawned by T3 Code; translates ACP sessions and slash commands (`/ate-*`, `/steer`, `/decide`) to bridge HTTP/SSE calls. | `projects/home-cluster/platform/t3-ate/acp/`, `cmd/t3-ate-acp/` | Built from `main` | Prompts from local user `jomcgi`; streamed output from `t3-ate-bridge`. | None (connects to `/run/t3-ate-client/bridge.sock` owned `0600 jomcgi:jomcgi`). |
| `t3-ate-bridge.socket` / `.service` | Host `systemd-socket-proxyd` relay bridging `/run/t3-ate-client/bridge.sock` to `/run/t3-ate-bridge/bridge.sock`. | `projects/home-cluster/nodes/t3-ate-bridge.{socket,service,conf}`, `install-t3-ate-socket.sh` | Repo units | Byte streams from local user `jomcgi`. | Group `t3-relay` (GID `65532`) access to `/run/t3-ate-bridge`; `IPAddressDeny=any`. |
| `t3-ate-bridge` | In-cluster bridge enforcing the authorized agent registry, streaming live SSE and committed transcripts of its own and Factory v2 turns from `factory-artifacts`, calling Temporal attach/`/steer`/`/decide`, and managing `ate.dev` actors. | `projects/home-cluster/platform/t3-ate/bridge/`, `cmd/t3-ate-bridge/` | Chart `0.12.4` | Local socket requests from the operator node; SSE turn events, prompts and transcripts from `factory-artifacts`. | Projected SA JWTs (`factory-artifacts`, `api.ate-system.svc`); `podidentity.podcert.ate.dev` client cert; `servicedns.podcert.ate.dev` CA bundle; GHCR pull secret. |
| `t3-ate-sync` | Host daemon that mirrors bridge sessions and factory actors as T3 Code threads ([protocol](syncer/specs/README.md)). | `projects/home-cluster/platform/t3-ate/syncer/`, `cmd/t3-ate-sync/` | Built from `main`, installed by hand | Actor states, session names and transcripts from `t3-ate-bridge`; thread lists from T3 Code. | Short-lived T3 Code bearer token, from `t3 auth session issue`. |
| `ate` client | Direct gRPC client for `substrate.ateapi.v1.Control` (`GetActor`, `ListActors`, `SuspendActor`, `RevertActor`, `GetActorEgressPolicy`) with live-reloading podcert CA bundle. | `projects/home-cluster/platform/t3-ate/ate/` | Built with bridge | gRPC responses from `ate-api-server`. | Reads projected SA JWT (`api.ate-system.svc`) per RPC. |
| `protocol` | Shared Go JSON/SSE wire contract between `t3-ate-acp` and `t3-ate-bridge`. | `projects/home-cluster/platform/t3-ate/protocol/` | Built with bridge and ACP | None (types and validation helpers). | None. |

## Trust boundaries and security controls

### Host-to-pod socket isolation

- `t3-ate-bridge` serves its HTTP/SSE API only on `/run/t3-ate-bridge/bridge.sock` (`--api-unix-only=true`).
- The `CiliumNetworkPolicy` (`t3-ate-bridge`) sets `enableDefaultDeny: {ingress: true, egress: true}` and `ingressDeny: [{fromEntities: [all]}]`, denying all cluster and external ingress.
- On the operator node, `t3-ate-bridge.socket` exposes `/run/t3-ate-client/bridge.sock` (`0600 jomcgi:jomcgi` inside `/run/t3-ate-client` `0700`). `t3-ate-bridge.service` runs `systemd-socket-proxyd` with `DynamicUser=yes`, `SupplementaryGroups=t3-relay` (GID `65532`), `RestrictAddressFamilies=AF_UNIX`, and `IPAddressDeny=any`.

### T3 Code tools for an actor

- An actor in `t3Mcp.allowedAtespaces` (empty in the chart, `t3-operator` in the homelab, never `factory-intsec`) can call MCP tools of T3 Code ([flow](README.md#t3-code-tools-in-an-actor)). Its content is not trusted, and the tools act with the rights of `jomcgi` on the operator node.
- `t3-ate-acp` is the policy point, because it runs outside the cluster. Its allowlist (`acp/mcp_relay.go`) has only tools that find tools or read the state of T3 Code. It refuses each other name, also behind `tool_call`. The operator can add names with `--t3-mcp-allow-tools`, but never `request_secret`, `t3_mcp_server_update`, `t3_environment_link`, `t3_environment_unlink` or `device_*`.
- The allowlist still gives the actor read-only host data: other threads, pull requests, issues and CI logs ([detail](README.md#t3-code-tools-in-an-actor)).
- The end of a turn stops the wait for a call, not the call: ACP has no cancel for one MCP request. The host can finish a tool call after a stop.
- `factory-artifacts` takes a call only on a grant whose assignment has `t3_mcp`, and only for listed MCP methods. An actor cannot post an `mcp_request` event itself.

### Admission guards

- `factory-t3-ate-socket` (`edge-admission`) reserves `/`, `/var`, `/run`, `/var/run`, `/run/t3-ate-bridge`, `/run/t3-ate-client`, and `..` paths. Only `replicaset-controller` admitting a pod in `t3-ate` owned by ReplicaSet `t3-ate-bridge-*` with `serviceAccountName: t3-ate-bridge` may mount `/run/t3-ate-bridge` (`type: Directory`).
- `factory-t3-ate-bridge-owners` (`edge-admission`) restricts creating or updating `t3-ate-bridge*` Deployments, ReplicaSets, ConfigMaps, Services, and ServiceAccounts in `t3-ate` to `argocd-application-controller`, `deployment-controller`, and `generic-garbage-collector`.
- `factory-edge-routes` (`edge-admission`) forbids Gateway API routes in namespace `t3-ate`.

### Narrow egress, SPIFFE mTLS, and zero Kubernetes RBAC

- `t3-ate-bridge` holds zero Kubernetes API RBAC and zero `kube-apiserver` egress (replacing legacy CRD discovery and `TokenRequest` delegation).
- Cilium egress is restricted strictly to `kube-system/kube-dns:53`, `factory/temporal-server:7233`, `factory/factory-artifacts:8080`, and `ate-system/ate-api-server:443`.
- The bridge sets the egress policy of each actor that it starts: `factory-artifacts` and `factory-broker`, then `session-mesh` for `sessionMesh.allowedAtespaces` and the [Bazel session server](../substrate/scaleset-bridge/ARCHITECTURE.md#sessions-of-factory-actors) `factory-bazel-remote:8080` for `remoteExec.allowedAtespaces`. The gateway adds an actor JWT for each audience. The chart and the bridge refuse `factory-intsec`, `factory-r-homelab-evaluator` and `factory-r-homelab-replay-evaluator` in `remoteExec.allowedAtespaces`.
- Temporal RPCs authenticate with a `podidentity.podcert.ate.dev` projected `podCertificate` (`spiffe://cluster.local/ns/t3-ate/sa/t3-ate-bridge`) verified by Temporal's SPIFFE `ClaimMapper` and `Authorizer` for namespace `factory`.
- `t3-operator` runs on a scale-to-zero Systrap `WorkerPool` scaled by `factory_worker_pool_workers_wanted` (`minReplicas: 0`, `stabilizationWindowSeconds: 600`).

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Publish `t3-ate` v2 image/chart and reconcile `t3-ate` Application on the home cluster | Slice 5 cutover | `designed` |
| Verify live direct-ATE SSE turn streaming on `t3-operator` (Systrap) and Temporal `/steer` & `/decide` over `podidentity.podcert.ate.dev` mTLS | Slice 5 exit gate | `designed` |
