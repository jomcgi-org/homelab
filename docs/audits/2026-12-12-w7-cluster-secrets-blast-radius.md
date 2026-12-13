# Cluster secret delivery and rotation

Design review of the manifests at `5757f18e79cd3ac2f9bf078a15c660136f42aeb1`. The matrix describes configured boundaries. Live vault grants, deployed policy actions, credential ages and successful rotations are unverified.

## Two reconciliations separate issuance from use

```mermaid
flowchart LR
    V[1Password] -->|synchronizes items| C[Connect]
    C -->|serves item| O[1Password Operator]
    O -->|materializes root| R[Root Secret]
    R -->|authenticates generator| G[ESO generator]
    G -->|mints| T[Temporary Secret]
    T -->|copies named key| S[Consumer Secret]
    S -->|token key via DEPENDABOT_TOKEN| J[Semgrep sync Job]
```

The diagram follows the GitHub App implementation. A regular OnePasswordItem can terminate at the materialized Secret. The wrapper enables Connect and the operator, while the consumer chart declares issuance and copying separately. [Connect configuration][connect] · [Issuer][mint] · [Consumer][copy] · [Job environment][job]

The Job reads the copied token at startup. The reference is optional, so a successful Semgrep sync can conceal a skipped Dependabot sync. Verify an authenticated Dependabot read from a new Job. [Job environment][job]

## Blast-radius matrix

| Boundary | Impact if unavailable or misconfigured | Proposed verification |
| --- | --- | --- |
| Bootstrap to Connect | Bootstrap material is provisioned outside Git. Two Connect replicas tolerate one voluntary disruption, but placement on separate nodes is a preference. The operator runs one replica. A healthy API alone cannot demonstrate fresh delivery. [Bootstrap][boot] · [Replica configuration][connect] | Before installation, confirm both bootstrap inputs exist through the provisioning owner. Check actual placement and reconcile a synthetic item after a voluntary disruption. |
| Item selection to namespace | The parameterized policy checks creates and updates against a namespace inventory. Its binding uses Warn and Audit. Inventory coverage and request rejection are different controls. [Item policy][items] | Compare rendered item declarations against the inventory, review warnings privately and exercise both assigned and unassigned synthetic items before proposing enforcement. |
| Dependabot issuer admission | The issuer requests the Dependabot sync item in the credential namespace. Its inventory lists only the broker GitHub App item. Deny would reject creation and updates of the Dependabot item and prevent rebuilding the issuer root. [Issuer request][request] · [Inventory][inventory] · [Item policy][items] | Before enabling Deny, review and authorize the exact namespace/item pair, reconcile the inventory with the rendered request and verify that pair passes create and update while an unassigned pair fails. |
| Repository write access | A separate generator uses the broker App root to mint repository contents-write access for homelab. Its scoped reader copies the derived credential into the repository binding namespace. Disclosure there permits repository writes for the token lifetime. [Git issuer][gitissuer] · [Git copy][gitcopy] | Verify the reader can get only its named derived Secret and that the read-only pilot cannot receive the write credential. |
| Root to issuer | ESO and the item operator are trusted controllers. Root access has a longer impact horizon than the expiry of any single issued credential. Admission constrains generator placement and shape, while authorization governs who may change grants. [Controller boundary][guards] · [Issuer][mint] | Verify consumer identities cannot change minting configuration or grants. Exercise admission with the chart's positive and negative cases. [Admission suite][suite] |
| Issuer to consumer | A scoped reader and explicit key constrain the copied material. A stale copy can outlive successful issuer reconciliation. The example runs independent mint and copy timers. [Reader][reader] · [Consumer][copy] · [Timing][timing] | Observe both refresh timestamps, then run the intended consumer operation. Confirm a sibling identity cannot read the test credential. |
| Controller to provider | The base egress policy depends on cluster DNS and consumer-owned provider access. A provider outage can stop renewal while existing copies still work. [Network contract][network] · [Timing][timing] | In staging, simulate unavailable issuance and measure time until the consumer loses sufficient remaining lifetime for one job. |
| Deployment and deletion | CRD removal can delete instances. The installation deliberately retains CRDs, policies and the credential namespace. Reverting an Application is insufficient as a revocation procedure. [Lifecycle][lifecycle] · [Controller boundary][guards] | Inventory retained objects by metadata and verify provider-side revocation separately. |

## Installation and control checks

Bootstrap provisions the Connect release before Argo CD adopts it. Match the release name and namespace, then verify item reconciliation before admitting dependent issuers. ESO installs its credential namespace and guards ahead of its deployments. Compare its vendored render with the pinned archive before changing schemas. [Adoption][adopt] · [ESO ordering][order] · [Lifecycle][lifecycle]

The webhook network rule admits API server, host and remote-node traffic on its webhook port to account for k3s host networking. Exercise cross-node admission before narrowing that rule. Preserve the disabled cluster reconcilers, built-in role aggregation and global token creation settings during upgrades. [Network policy][cilium] · [Controller values][values]

The item-policy test detects loss of UPDATE coverage but accepts several validation actions. For the proposed enforcement phase, require Deny in a binding test and verify rejection on create and update with a disposable item. The stronger assertion should fail on the reviewed binding. [Scope test][scope] · [Item policy][items] · [Related access review][review]

## Ranked remediation and verification

Priorities below are proposed engineering order. Provider overlap support and live adoption require independent confirmation.

| Rank | Phase and candidate | Acceptance gate |
| --- | --- | --- |
| 1 | Establish a baseline. Record refresh age at mint and copy, consumer authentication outcome and job duration separately. [Timing][timing] · [Consumer][copy] | A synthetic stale copy must fail the freshness check even while the mint remains healthy. Reserve time for retries as well as execution. |
| 2 | Pilot read-only GitHub installation tokens. Reuse the existing repository and permission selection. Treat write-capable triage as a separate migration. [Issuer][mint] · [Timing][timing] | Demonstrate two successive renewals, an allowed read and a denied write using a test identity. Verify a long-running consumer reloads the file or finishes inside the measured lifetime. |
| 3 | Evaluate temporary R2 credentials for a single bounded storage operation. The platform design identifies a webhook issuer and consumer-specific egress. Treat this as a candidate pending confirmation of provider scope, TTL and client refresh support. [Candidate design][candidates] | Demonstrate access only to the test object scope, expiry of the previous credential and uninterrupted operation after renewal. |
| 4 | Retain out-of-band Connect bootstrap until an independently recoverable replacement exists. Stage enforcement of namespace item assignments separately from credential changes. [Bootstrap][boot] · [Item policy][items] | Rehearse restoration with an empty synthetic namespace and validate warning coverage before a binding change. |

## Rotation runbook

1. **Prepare.** The proposed rotation owner records the affected credential class, issuer, consumer reload method and rollback deadline privately. Confirm independent bootstrap recovery, issuer support for overlap and a working canary. If overlap is unavailable, schedule a maintenance window. [Bootstrap][boot] · [Timing][timing]
2. **Replace one layer.** For bootstrap, provision the replacement out of band and perform a controlled rolling restart of every affected Connect and operator replica. Both Connect containers load OP_SESSION at startup and the operator loads OP_CONNECT_TOKEN at startup. Wait for each affected Deployment rollout to complete and confirm all previous pods have terminated. Then reconcile a fresh synthetic item and verify the expected new revision reached its target before revoking the previous credentials. [Connect containers][envconnect] · [Operator container][envoperator] For an issuer root, provision the replacement at the source and reconcile the issuer before touching any consumer. For a derived token, exercise normal renewal. Preserve the target name, keys and access scope. [Bootstrap][boot] · [Issuer][mint] · [Consumer][copy]
3. **Verify propagation.** Record timestamps and success conditions without Secret bodies. Observe a fresh mint, then a subsequent copy, then an authenticated operation in a newly started consumer. Exercise reload in any long-lived consumer. The example's nominal 60-minute lifetime minus 20-minute mint and 5-minute copy intervals leaves 35 minutes before retries or startup delay. [Timing][timing] · [Consumer][copy]
4. **Abort or revoke.** On failure before revocation, pause cutover, restore the previous valid source if safe, and repeat both reconciliation checks. For bootstrap rollback, restart every affected replica again, wait for completed rollouts and verify a fresh synthetic item using the restored configuration. For suspected compromise or a revoked source, issue a fresh replacement through the independent recovery path. After healthy cutover revoke the predecessor with the issuer, check rejection of the old credential and observe another full renewal. Removing a chart alone cannot establish revocation. [Bootstrap][boot] · [Lifecycle][lifecycle] · [Timing][timing]

[job]: ../../projects/factory/chart/templates/semgrep-sync.yaml#L83-L90
[request]: ../../projects/factory/chart/templates/dependabot-token.yaml#L31-L42
[inventory]: ../../projects/home-cluster/platform/onepassword/admission.yaml#L25-L31
[gitissuer]: ../../projects/factory/chart/templates/homelab-git-token.yaml#L12-L35
[gitcopy]: ../../projects/factory/chart/templates/homelab-git-token.yaml#L115-L150
[envconnect]: ../../projects/home-cluster/platform/onepassword/chart/charts/connect/templates/connect-deployment.yaml#L71-L140
[envoperator]: ../../projects/home-cluster/platform/onepassword/chart/charts/connect/templates/operator-deployment.yaml#L85-L90
[boot]: ../../projects/home-cluster/platform/onepassword/chart/values.yaml#L7-L18
[connect]: ../../projects/home-cluster/platform/onepassword/chart/values.yaml#L26-L71
[items]: ../../projects/home-cluster/platform/onepassword/admission.yaml#L87-L117
[guards]: ../../projects/home-cluster/platform/external-secrets/README.md#L59-L71
[network]: ../../projects/home-cluster/platform/external-secrets/README.md#L73-L76
[lifecycle]: ../../projects/home-cluster/platform/external-secrets/README.md#L12-L28
[candidates]: ../../projects/home-cluster/platform/external-secrets/README.md#L78-L96
[timing]: ../../projects/factory/chart/templates/dependabot-token.yaml#L17-L35
[mint]: ../../projects/factory/chart/templates/dependabot-token.yaml#L36-L80
[reader]: ../../projects/factory/chart/templates/dependabot-token.yaml#L82-L140
[copy]: ../../projects/factory/chart/templates/dependabot-token.yaml#L142-L176
[suite]: ../../projects/home-cluster/platform/external-secrets/admission/admission_test.go#L131-L375

[adopt]: ../../projects/home-cluster/platform/onepassword/application.yaml#L9-L38
[order]: ../../projects/home-cluster/platform/external-secrets/README.md#L3-L17
[cilium]: ../../projects/home-cluster/platform/external-secrets/chart/templates/network-policy.yaml#L28-L48
[values]: ../../projects/home-cluster/platform/external-secrets/values.yaml#L1-L17
[scope]: ../../projects/home-cluster/platform/onepassword/namespace_items_test.py#L20-L57
[review]: 2026-12-12-rbac-secrets-audit.md#L7-L12
