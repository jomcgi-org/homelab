# Architecture documentation drift, 12 December 2026

The highest priority correction is the factory reviewer's model. A maintainer following the architecture guide would inspect the wrong harness. The next priority is the archive index, which can send a maintainer away from a current service.

## Scope and method

The baseline is main at `0c005e9c7afc6a09b1dfe6981c63d12d9c0e3ad9`. The file-link pass covered all 12 top-level project architecture guides and 64 Markdown files under `docs/`. It resolved inline relative destinations against the containing directory after stripping fragments. It excluded external URLs, root-relative paths and fragment-only links. It checked file existence only. Manual review separated actual links from example syntax and compared selected operational claims with deployment values and templates. Configuration establishes intended behavior. Runtime state was not verified.

## High priority

**Correct the reviewer harness and model.** The [reviewer description](../../projects/factory/ARCHITECTURE.md#L915) specifies Claude Code 2.1.329 and Opus for cross-family review. The [reviewer override](../../projects/factory/deploy/values.yaml#L281) selects `agents.reviewer.model` as `gpt-6.3-astra`. The [broker values](../../projects/factory/deploy/values.yaml#L66) identify the reviewer as a Codex caller. Remove the cross-family guarantee and link the override for the exact model. This costs one click per lookup and prevents routine model changes from invalidating the guide. Check the reviewer paragraph against the reviewer key after applying the homelab values.

Keep the separate [invariant agent table](../../projects/factory/ARCHITECTURE.md#L288). Its Mythos, Fable and Arbiter identifiers match the three [actor allowlists](../../projects/factory/deploy/values.yaml#L75). The [Arbiter defaults](../../projects/factory/chart/values.yaml#L2165) also specify its model and effort. Updating every Claude reference with the reviewer would misdescribe these agents.

## Medium priority

**Distinguish the two inference deployments.** The [archive index](../archive.md#L3) says its projects have left main. Its [inference row](../archive.md#L21) names Voyage API as the successor to the hub service. Main also contains a home-cluster service under the same project name. Its [deployment](../../projects/inference/chart/templates/deployment.yaml#L60) passes the alias `voyage-4-nano` to llama-server. Its [architecture](../../projects/inference/ARCHITECTURE.md#L11) identifies Grimoire as the caller. Qualify the archive row by cluster and consumer and link the current architecture beside the historical record. The extra column text preserves both lookup routes. Follow each from the row and confirm the home service still mounts the [model image](../../projects/inference/chart/templates/deployment.yaml#L100).

**Restore navigation from the invariant inventory.** The [cluster rows](HOME-348-invariant-markers.md#L33) link through `projects/factory-cluster`. The current [node configuration](../../projects/home-cluster/nodes/k3s-config.yaml#L1) still carries the CLUS-1 and CLUS-2 markers. A path rename alone would make a historical coverage claim depend on today's file contents. Pin the inventory's original evidence to the commit named in its [opening paragraph](HOME-348-invariant-markers.md#L3), then link the current catalog separately. Check every historical target with `git cat-file -e <snapshot>:<path>` and confirm the cited marker at its line.

## Low priority

**Connect the inference model choice to its consumer.** The [inference guide](../../projects/inference/ARCHITECTURE.md#L13) specifies the model and 1024-entry result without linking the compatibility constraint. The [Grimoire guide](../../projects/grimoire/ARCHITECTURE.md#L43) identifies the restored vector dimensions, model and endpoint decision. Link that paragraph beside the inference check. A relative link adds a maintenance dependency but keeps the rationale beside the database contract. Follow it and compare the stored model with the deployment alias before replacing the model. The two files establish compatibility requirements. They do not independently verify approval.

**Preserve the date on retired-component evidence.** The [October inventory](2026-10-28-project-inventory.md#L107) describes EmberVM as deployed. Its next row reproduces a relative EmberVM link from another directory, so the link resolves under docs. The [archive rows](../archive.md#L14) identify the retired projects and their successor. Link the inventory to those rows and format the quoted path as code. Readers gain current navigation while the original observation remains attributable to October. Open the archive from the inventory and check that each archived project has its own source entry.
