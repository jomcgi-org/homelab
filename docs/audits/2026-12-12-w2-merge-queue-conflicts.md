# Where factory PRs contend on main

Rank changes by the work they avoid. First separate edits that share ownership. Then use the connector's existing bounds to contain the remaining conflicts. Queue throughput and production conflict rates remain unmeasured here.

## High priority: sequence edits to the same behavior

In the last 100 first-parent commits at the audited revision, 10 touched `dispatch/delivery.go` and nine touched its test. The factory's Chart.yaml and Application each appeared 16 times. These counts measure changed paths. Two edits need overlapping lines or incompatible behavior to require reconciliation. Reproduce the sample from the repository root:

```sh
git log -100 --first-parent --format= --name-only e9241b4dd23b78086727b710edad26fb042f83a2 |
  sed '/^$/d' | sort | uniq -c | sort -rn | head -20
```

Use the smallest PR that passes its checks independently. For example, land a dispatch change with its replay fixture and a compatible default. Follow with a dependent values change that selects the behavior. Keep a CI diagnostic in parallel if it uses the existing interface. If two changes alter the same gate, review their combined behavior in one PR. This increases review size but avoids validating an intermediate gate that nobody intends to deploy.

The factory values file contains both binding policy and reviewer settings. A file-wide lock would serialize edits to unrelated keys. Inspect the hunks and their consumers before adding a dependency. The connector already reads dependency relations and holds cycles. A dependency costs a wait for completion. Reserve it for shared behavior or a required rollout order. [Binding and reviewer settings](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L786-L852) · [Dependency admission](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/admission.go#L310-L429)

**Check.** Compare both branches with `git diff --unified=0 BASE...HEAD` using each branch's head. Run `git merge-tree --write-tree A B` on their tips. For independent changes, test each tip and the combined tree. For dependent changes, test the first tip with old values and render the combined chart with new values.

## High priority: leave publication fields to the chart writer

`chart_version_guard.py` compares the branch with its merge base. Its `findings` function detects edits to existing published chart versions and increases in corresponding semver pins with equal list lengths. A main-side publication alone therefore creates no author delta. Keep source and deployment settings in the feature PR. Leave the version and chart pin for publication. This adds a post-merge interval before the Application points at the new chart. [Guard and comparison base](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/ci/chart_version_guard.py#L104-L156)

```mermaid
flowchart LR
    P[Published records] -->|supply versions| W[Write-back]
    M[Current main] -->|supplies existing versions| W
    W -->|pushes eligible updates together| M
    W -->|retries after concurrent push| W
```

Two publishers can fetch the same main even when their charts differ. Only one push can advance that ref from the common parent. On retry the writer rebuilds from main. For the same chart, `_max_version` skips an equal or older record. For different charts, the next checkout includes the winner's changes. The writer batches records in one commit and updates an Application only when exactly one semver pin matches. An ambiguous pin can therefore lag the chart even after a successful push. [Retry checkout and version comparison](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/helm/write-back-versions.sh#L114-L151) · [Application update](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/helm/write-back-versions.sh#L153-L185) · [Commit and push](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/helm/write-back-versions.sh#L201-L249)

Keep the existing per-publication batch. Combining unrelated publications would reduce pushes but couple their retries and complicate attribution of completion to a source commit. Publication mode checks for an existing receipt and can record completion with an empty commit. Known ruleset refusals exit immediately. Other push errors consume the bounded retry budget, which defaults to five. [Attempt limit](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/helm/write-back-versions.sh#L40) · [Receipt construction](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/helm/write-back-versions.sh#L83-L87) · [Duplicate receipt check](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/helm/write-back-versions.sh#L119-L128) · [Empty commit and failure handling](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/helm/write-back-versions.sh#L201-L249)

**Check.** Race two publishers against a disposable bare remote. Try different charts, then reverse the completion order for two versions of one chart. Inspect final versions, Application pins and source receipts. Repeat with two semver pins in one Application and verify the warning and unchanged Application.

## Medium priority: preserve separate rebase and review budgets

`conflictEvent` keys a conflict by PR, head and base. Repeated polls of that pair share an event. A moving base creates a new pair even when the head stays fixed. The binding sets both round limits to six. `nonReviewCapOutcome` checks review state and holds before routing a persistent capped conflict to the re-cut or close path. Raising the limit buys another repair attempt at the cost of another run against a possibly newer base. [Event identity and repair instructions](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/delivery.go#L2246-L2264) · [Cap handling](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/delivery.go#L2341-L2358) · [Binding limits](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L803-L814)

Keep infrastructure removals separate when estimating that cost. `queueRemovalClass` distinguishes a merge conflict from failed group CI. `requeueAfterRemoval` waits with exponential backoff, rereads the head's checks and statuses, and calls `gateOpen` before enqueue. A same-head infrastructure retry needs no source edit. [Classification](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/queue_removal.go#L80-L98) · [Requeue gates](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/queue_removal.go#L131-L169)

**Check.** Replay one conflict twice with identical SHAs, then change only the base. Expect one round for the first pair. At the sixth round, test a persistent conflict with and without a hold. Replay an infrastructure removal with a newly failing head check and verify that enqueue stays closed.

## Low priority: evaluate larger queue batches after checking compatibility

Passing separate heads cannot establish that a group composes. For example, one PR can rename a configuration key while another adds a consumer of its old name. Git can merge both files cleanly. The binding requires the review check and identifies the producer of `pr-checks`. The CI merge preview checks the head against the trusted branch and the preview's second parent. Its probe waits for status on that exact preview. This evidence describes one PR against its base. A larger group requires validation of its own combined revision. [Required checks](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/deploy/values.yaml#L812-L822) · [Preview identity and status polling](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/ci/merge-preview.sh#L2-L34)

Trial grouping independent changes offline before changing queue settings. Larger batches can share validation work, but a failed group costs another build to isolate the incompatible pair. Prefer separate PRs for unrelated changes and one atomic PR for a breaking interface and its callers.

**Check.** Replay the same candidate heads singly and in pairs against a fixed base. Include a renamed key with an old consumer as a negative control. Count combined builds, failed groups and reruns to isolate failures. Compare counts before proposing a queue setting.
