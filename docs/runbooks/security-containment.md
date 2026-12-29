---
name: security-containment
invoke: explicit
summary: Fast containment and revocation for factory credentials, sandboxes, Authentik and the workstation node
---

> **Runbook (explicit-only).** Open this procedure during a suspected security
> incident or a containment drill. Keep an offline copy in 1Password and on the
> operator workstation outside the cluster.

# Security Containment Runbook

Fast containment steps for the four highest-impact compromise scenarios on the
factory home cluster. Each section states when to act, what evidence to capture
first, how to contain the blast radius and how to verify the action took effect.

```mermaid
flowchart LR
  BG["Break-glass kubectl"] --> PAUSE["Pause ArgoCD selfHeal<br/>top-down"]
  PAUSE --> CUT["Scale target workloads<br/>or sever ingress"]
  CUT --> REVOKE["Revoke upstream keys,<br/>tokens and sessions"]
  REVOKE --> VERIFY["Verify zero replicas<br/>and denied access"]
```

## Prerequisites and break-glass access

`factory-runbooks.jomcgi.dev` sits behind Authentik and the cluster edge. Keep
an offline export of this file in 1Password and on the operator workstation so
it stays readable if Authentik or the tunnel is untrusted.

Use the break-glass admin kubeconfig over Tailscale SSH to the operator
workstation (see [Break-glass](../../projects/home-cluster/README.md#break-glass)):

```bash
export KUBECONFIG=~/.kube/factory.yaml
```

### Pausing ArgoCD self-heal

Every core Application runs with `selfHeal: true` under an app-of-apps chain:
`factory-root` syncs `factory`, and `factory` syncs each child Application.
If you patch only a child Application, `factory` restores its `selfHeal` policy
and scales workloads back up. Pause top-down before running `kubectl scale`:

```bash
for app in factory-root factory <child-app>; do
  kubectl -n argocd patch application "$app" --type=merge \
    -p '{"spec":{"syncPolicy":{"automated":null}}}'
done
```

## Scenario 1: Broker or GitHub App credential leak

**When to use:** Unexpected activity from `jomcgi-factory`,
`jomcgi-factory-review` or the Dependabot GitHub App, unexpected model API
spend, or evidence that a broker secret leaked.

**Check first:** Inspect recent `factory-broker` traces in Honeycomb, GitHub App
audit logs and running pods in `factory` and `factory-review-broker`.

**Contain:**

1. Pause ArgoCD automated sync on `factory-root`, `factory` and
   `software-factory`.
2. Delete the webhook receiver HPA, so that it cannot change the count at the
   same time. Then scale down both brokers, the webhook receiver,
   `factory-push-guard` and all six Factory v2 worker Deployments:

   ```bash
   for app in factory-root factory software-factory; do
     kubectl -n argocd patch application "$app" --type=merge \
       -p '{"spec":{"syncPolicy":{"automated":null}}}'
   done
   kubectl -n factory delete hpa factory-github-receiver --ignore-not-found
   kubectl -n factory scale deploy \
     factory-broker author-runner reviewer-runner intsec-runner \
     author-apply review-apply intsec-apply factory-github-receiver \
     --replicas=0
   kubectl -n factory-r-homelab scale deploy factory-push-guard --replicas=0
   kubectl -n factory-review-broker scale deploy factory-review-broker --replicas=0
   ```

3. If the Dependabot GitHub App token is affected, pause `external-secrets` and
   stop its controller:

   ```bash
   kubectl -n argocd patch application external-secrets --type=merge \
     -p '{"spec":{"syncPolicy":{"automated":null}}}'
   kubectl -n external-secrets scale deploy external-secrets --replicas=0
   ```

4. Revoke or rotate the exposed credentials upstream:
   - Delete the compromised private key in GitHub App settings and generate a
     replacement.
   - Revoke the compromised provider key (Anthropic, Codex or Cloudflare
     Workers AI).
   - Update the matching 1Password item so 1Password Connect cannot sync the old
     credential back into the cluster.

**Verify:**

- `kubectl get deploy` in `factory`, `factory-r-homelab` and
  `factory-review-broker` shows `0/0` ready for every scaled Deployment.
- GitHub App audit logs show no installation tokens minted after the key
  revocation timestamp.

## Scenario 2: Prompt-injected or misbehaving agent sandbox

**When to use:** A worker triggers `egress-scan` or `push-guard` blocks, makes
unexpected network requests, or exhibits prompt-injected behaviour.

**Check first:** Capture pod metadata and logs before deleting the sandbox,
because deleted pods leave no local log file:

```bash
kubectl get workerpools.ate.dev -A
kubectl -n <pool-namespace> get pods -o wide
kubectl -n <pool-namespace> describe pod <pod> > /tmp/suspect-pod-describe.txt
kubectl -n <pool-namespace> logs <pod> --all-containers > /tmp/suspect-pod.log
```

**Contain:**

1. Pause ArgoCD automated sync on `factory-root`, `factory` and `substrate`.
2. Scale down Substrate egress and routing to sever sandbox outbound access:

   ```bash
   for app in factory-root factory substrate; do
     kubectl -n argocd patch application "$app" --type=merge \
       -p '{"spec":{"syncPolicy":{"automated":null}}}'
   done
   kubectl -n ate-system scale deploy atenet-egress atenet-router --replicas=0
   ```

3. If the agent can still queue pushes or trigger runs, pause `software-factory`.
   Then stop the runners, `factory-run`, the apply workers that write to GitHub
   and the tracker, and the push guard:

   ```bash
   kubectl -n argocd patch application software-factory --type=merge \
     -p '{"spec":{"syncPolicy":{"automated":null}}}'
   kubectl -n factory scale deploy \
     author-runner reviewer-runner intsec-runner factory-run \
     author-apply review-apply intsec-apply --replicas=0
   kubectl -n factory-r-homelab scale deploy factory-push-guard --replicas=0
   ```

4. Delete the suspect pod. Keep `--grace-period=1`, because a worker pod can
   otherwise drain its turns for up to an hour. If an HPA keeps scaling its
   `WorkerPool` back up, delete the pool HPA first and scale the `WorkerPool`
   to 0:

   ```bash
   kubectl -n <pool-namespace> delete hpa <pool-name> --ignore-not-found
   kubectl -n <pool-namespace> scale workerpools.ate.dev <pool-name> --replicas=0
   kubectl -n <pool-namespace> delete pod <pod> --grace-period=1
   ```

**Verify:**

- `kubectl -n ate-system get deploy atenet-egress atenet-router` shows `0/0`
  ready.
- `kubectl -n <pool-namespace> get pods` no longer lists `<pod>`.

## Scenario 3: Authentik or edge compromise

**When to use:** Unexpected Authentik sign-in, unauthorized group membership
change, or suspected theft of an edge session or OIDC token.

**Check first:** The public edge returns 403 for the Authentik admin UI. Open it
through a break-glass port-forward and inspect Events, Users, Sessions and
Tokens at `http://localhost:9000/if/admin/`:

```bash
kubectl -n authentik port-forward svc/authentik-server 9000:80
```

**Contain:**

1. Cut public ingress through the Cloudflare tunnel. Pause `factory-root`,
   `factory`, `cfgate` and `factory-edge`, scale `cfgate-controller-manager` to
   0 so the operator does not restore `cloudflared` replicas, then scale the
   `cloudflared` Deployment in `cfgate-system` to 0:

   ```bash
   for app in factory-root factory cfgate factory-edge; do
     kubectl -n argocd patch application "$app" --type=merge \
       -p '{"spec":{"syncPolicy":{"automated":null}}}'
   done
   kubectl -n cfgate-system scale deploy cfgate-controller-manager --replicas=0
   kubectl -n cfgate-system get deploy
   kubectl -n cfgate-system scale deploy <cloudflared-deploy> --replicas=0
   ```

   To unpublish routes while keeping tunnel pods running, delete the
   `edge-tunnel` Application instead (see
   [factory.jomcgi.dev](../../projects/home-cluster/README.md#factoryjomcgidev)).
2. In the Authentik admin UI over the port-forward:
   - Delete active sessions and revoke tokens for affected accounts.
   - Remove unauthorized members from `authentik Admins`, `factory-operators`
     and `factory-kube-viewers`.
   - Reset compromised passwords and re-enrol MFA devices.
3. If `AUTHENTIK_SECRET_KEY` or an OIDC client secret may be exposed, remove it
   from `authentik-secrets` and sync the whole Application. The Job
   `authentik-secret-init` then generates a new value and copies a client secret
   to its client. 1Password does not hold these values:

   ```bash
   kubectl config set-context --current --namespace argocd
   kubectl -n authentik patch secret authentik-secrets --type=json \
     -p '[{"op":"remove","path":"/data/<KEY>"}]'
   argocd app sync authentik --core
   kubectl -n authentik rollout restart deploy/authentik-server
   kubectl -n authentik delete pod -l app.kubernetes.io/component=worker
   ```

   The new worker loads a new client secret into Authentik. Do not use a rolling
   restart for the worker: the old one then still runs, and it can take the
   search for changed blueprints with the old value. To check, read **Last
   applied** in **Customization → Blueprints**. If that time is old, apply the
   blueprint of the client there. Then restart Grafana, or sync
   `software-factory` for itsaplan. Envoy and Argo CD read the new Secret by
   themselves.

   A new `AUTHENTIK_SECRET_KEY` ends every browser session, but no refresh token.
   A refresh token for kubectl lives 7 days and one for Grimoire 30 days, and
   each use renews it. Delete them on the page of each user, in
   **Credentials / Tokens → OAuth Refresh Tokens**.
4. If a GitHub, Google or Discord sign-in key may be exposed, replace it at the
   provider and in its 1Password item. Authentik loads the new key at its next
   hourly blueprint discovery. To load it at once, wait until the Secret in
   `authentik` has the new key, then replace the worker pod:

   ```bash
   kubectl -n authentik delete pod -l app.kubernetes.io/component=worker
   ```

**Verify:**

- `curl -I https://factory.jomcgi.dev/` fails closed while the tunnel is scaled
  to 0.
- After restoring ingress, an existing browser session is redirected to sign in
  again.

## Scenario 4: Compromised operator workstation

**When to use:** Suspected compromise of the workstation node that hosts the T3
relay socket, `factory-session-token` and `~/.kube/factory.yaml`.

**Check first:** Identify which node hosts `t3/t3-relay` and check active
Tailscale machines and recent GitHub CLI sessions:

```bash
kubectl -n t3 get pod -o wide
```

**Contain:**

1. Pause `t3` and `t3-ate` and scale both bridges to 0. `t3-relay` gives a
   browser access to the workstation. `t3-ate-bridge` lets a process on the
   workstation start agent turns and steer factory runs:

   ```bash
   for app in factory-root factory t3 t3-ate; do
     kubectl -n argocd patch application "$app" --type=merge \
       -p '{"spec":{"syncPolicy":{"automated":null}}}'
   done
   kubectl -n t3 scale deploy t3-relay --replicas=0
   kubectl -n t3-ate scale deploy t3-ate-bridge --replicas=0
   ```

2. If you still control the workstation, stop its local socket services:

   ```bash
   sudo systemctl disable --now \
     t3-cluster.socket t3-ate-bridge.socket factory-session-token.socket
   sudo systemctl disable --now t3-pair.socket
   sudo systemctl stop t3-cluster.service t3-ate-bridge.service
   ```

3. Remove the host from Tailscale in the Tailscale admin console, disconnect its
   power or network, and follow
   [Retire a lost factory node](../../projects/home-cluster/README.md#retire-a-lost-factory-node)
   from a healthy server.
4. Rotate credentials stored on the workstation: k3s admin client certificates
   (`~/.kube/factory.yaml`), GitHub CLI tokens in GitHub settings, SSH keys and
   1Password sessions.

**Verify:**

- `kubectl -n t3 get deploy t3-relay` and
  `kubectl -n t3-ate get deploy t3-ate-bridge` show `0/0` ready.
- `kubectl get nodes` no longer shows the fenced host as `Ready`.
- Revoked Tailscale and GitHub sessions fail authentication.

## Recovery and post-incident steps

1. Merge permanent fixes (rotated secret references, revoked grants or lowered
   pins) to `main` before restoring ArgoCD automated sync.
2. If an agent run caused the incident, remove the delegate of its issue in
   itsaplan. A failed run starts again from an issue that still has one. A push
   that waited for `author-apply` goes out when that worker returns, so close
   the PR that it opens.
3. Restore automated sync bottom-up, matching each Application's `prune`
   setting. Restore `prune: true` for standard Applications (`software-factory`,
   `substrate`, `cfgate`, `factory-edge`, `t3`, `t3-ate` and `factory`):

   ```bash
   for app in <child-apps> factory; do
     kubectl -n argocd patch application "$app" --type=merge \
       -p '{"spec":{"syncPolicy":{"automated":{"prune":true,"selfHeal":true}}}}'
   done
   ```

   Keep `prune: false` on `external-secrets` and `factory-root`:

   ```bash
   for app in external-secrets factory-root; do
     kubectl -n argocd patch application "$app" --type=merge \
       -p '{"spec":{"syncPolicy":{"automated":{"prune":false,"selfHeal":true}}}}'
   done
   ```

4. Start the workloads that a sync does not start. Git holds no count for them,
   and an HPA ignores a target that a person set to 0:

   ```bash
   kubectl -n factory scale deploy factory-github-receiver --replicas=2
   kubectl -n <pool-namespace> scale workerpools.ate.dev <pool-name> --replicas=1
   ```

   On a workstation that stays in use, enable the sockets again:

   ```bash
   sudo systemctl enable --now \
     t3-cluster.socket t3-ate-bridge.socket factory-session-token.socket
   sudo systemctl enable --now t3-pair.socket
   ```

5. Verify every Application returns to `Synced` and `Healthy`:

   ```bash
   KUBECONFIG=~/.kube/factory.yaml kubectl config set-context --current --namespace argocd
   KUBECONFIG=~/.kube/factory.yaml argocd app list --core
   ```

6. Record findings and root cause privately per
   [threat-model-maintenance.md](threat-model-maintenance.md), and refresh the
   offline copy of this runbook if any step changed.
