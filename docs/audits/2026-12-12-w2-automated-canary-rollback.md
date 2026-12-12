# When should a failed canary open a revert PR?

Start with one application and one reversible chart change. Let a failed canary stop downstream promotion. Open a PR only when the failing revision and the change that deployed it both match. A timeout alone cannot identify either cause.

## What runs on a fresh install

Kargo enables its Argo CD integration. Its defaults disable promotion and Rollouts integration and supply no pipelines. The factory overlay disables controller workloads and cluster role installation. A Stage template alone therefore provides no running canary. [Kargo defaults](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/values.yaml#L9-L34) and [factory overlay](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/values-factory.yaml#L13-L23).

The proposed pilot needs a running controller, a Warehouse, two Stages, and a workload that reports its chart version. Configure the downstream Stage to accept Freight only from the canary Stage. The template otherwise selects direct Warehouse delivery. A soak delays eligibility. Manual Freight approval can supersede that delay. [Stage sources and soak](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L175-L209).

## High priority. Identify the failing revision

Kargo's `argocd-update` selects an Application and matches its source by repository and chart. Its timeout covers the sync operation. Then `argocd-wait` requires health, sync and operation together. It has no desired revision and can briefly accept health from the previous rollout. [Source update](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L232-L250) and [health wait](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L279-L313).

The optional `rollout-version` probe checks the version alone. The `conformance` step checks the version and verdict, and can require named scenarios. One failed cycle keeps polling. Two consecutive failures with a matching current version fail the step. An unreachable endpoint can also exhaust the retry budget. [Conformance expressions](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L348-L374) and [version probe](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L412-L423).

Use a matching repeat failure to nominate a revert. Hold promotion for a missing response, stale version or timeout. This costs another observation cycle and can leave a broken canary running during a telemetry outage. Replay stale Healthy, a connection failure, one failed cycle followed by recovery, and two matching failures. Only the last case should nominate a PR.

## High priority. Respect the writer that owns the revision

Kargo owns the live chart pin when the parent Application respects its ignore rule. Git then supplies the bootstrap pin. Reverting that pin alone can leave the failed Freight running. [Ownership contract](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L152-L163).

For a Git-owned application, propose restoring only the affected source pin to its last observed healthy revision. Require the current pin to match the failed candidate. For a Kargo-owned pin, stop automatic progression and propose promotion of the previously verified Freight through its owning Stage. Require operator review for shared changes, absent history or irreversible migrations. This limits automatic recovery to changes with a known inverse.

Check both ownership modes with two sources. Advance the unrelated source between detection and review. The proposed change must preserve that advance. If the affected pin also advances, retire the proposal. After recovery, verify the running version and functional check. A successful merge alone cannot establish recovery.

## High priority. Keep the revert behind delivery holds

Dispatch's `checkDeliveryReverts` scans merged deliveries through `RevertedMerge` and records the scan boundary and revert time. It observes a later Git action. The existing writer lives elsewhere. In arbiter notices, `deliver` records intent before requesting a revert PR and attempts recovery after an uncertain submission. The designated user must post an unedited `/veto` within 24 hours after the recorded head merges. [Delivery scan](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/factory/connector/dispatch/delivery.go#L4426-L4476), [veto lookup](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/factory/arbiter-notices/reconcile.py#L70-L86) and [notice delivery](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/factory/arbiter-notices/reconcile.py#L184-L209).

Dispatch's `holdLimit` checks unreadable CI, human labels and protected paths, including the old name of a renamed file. It reads checks for the held head and waits for completed review. These checks govern the delivery. A new health event cannot release the hold. [Hold limits](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/factory/connector/dispatch/hold_arbiter.go#L124-L203).

The merge queue has its own guard. `gateOpen` rejects held labels, missing independent review and failed required checks on the current head. [Queue admission](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/factory/connector/dispatch/delivery.go#L3085-L3110).

Record a proposal under the application, failed revision and promotion identity. Recover an existing PR before retrying creation. Send its head through normal review and enqueue checks. Keep the downstream Stage held independently until recovery is verified. This adds review latency and avoids a second writer merging around a human hold. Replay duplicate failure events across a restart, with a held PR and an unreadable check. Expect at most one proposal, no enqueue and no downstream advance.

## Medium priority. Coordinate with same-revision repair

Argo CD's healer joins source revisions in order. Its `stuck` predicate includes running and terminating operations, failed unsynced operations, missing resources and degraded health. In `cycle`, a firing application alert and current stuck state admit repair. The budget allows three attempts per application revision with increasing delays. The healer saves the reservation before calling `heal`. [Revision and budget](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/argocd/healer/main.go#L115-L154) and [repair loop](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/argocd/healer/main.go#L298-L371).

A repair can succeed without changing the deployed version. Treat exhausted repairs as an escalation signal. Before proposing a revert, reread the full revision tuple and check whether a repair still has an observation pending. This delays intervention during a persistent failure and avoids racing recovery. Replay a firing alert followed by successful repair, then replay the same alert after a source changes. Neither sequence should open a revert PR.

## Low priority. Expand beyond the pilot

Limit the pilot to one outstanding recovery per application and one selected chart source. Exclude shared controllers from automatic action. The Stage selects an entire Application for its health check, while the update selects one source within it. A blocked Promotion cannot undo changes already applied to that Application. [Update scope](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L232-L250) and [wait scope](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L293-L313).

A one-application pilot leaves correlated failures elsewhere for operators to handle. Before adding a second application, simulate two failures from one shared dependency. Verify that neither event changes another application's pins or approves Freight downstream. Reverting this report removes documentation only. A future pilot needs an explicit shutdown procedure that reconciles open PRs, held Freight and the live pin.
