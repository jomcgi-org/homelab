# Chart publication on a busy main

Any commit to main can reject a concurrent version write-back, even when the commits touch different files. An unchanged chart can avoid an upload and still require a local package and a registry pull. The priorities below rank correctness and implementation cost. Production conflict rates and time savings remain unmeasured.

```mermaid
flowchart LR
  Main[Main publish] -->|checks registry digests| Images[Image publisher]
  Images -->|finishes image pushes| Charts[push_charts]
  Charts -->|records reused and new versions| Verify[Verify published image pins]
  Verify -->|on success| Writer[Write versions and receipt]
  Writer -->|fast-forward push| MainRef[main ref]
```

The main workflow runs the image and chart publisher before write-back. PR and queue builds exercise push targets without publishing. The write-back shortcut checks the commit subject and changed paths. A separate step handles locked upstream mirrors. [Workflow](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/buildbuddy.yaml#L77-L100), [publish branches](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/buildbuddy.yaml#L320-L356), [publisher order](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/images/push/push-changed.sh#L316-L358).

## High priority: reduce contention at the Git ref

Each run captures its source commit before fetching main. Each attempt starts from the latest fetched tip and checks for a completed receipt for that source. The writer compares numeric versions and protects Git revisions when updating Application pins. Receipt mode can commit even when the version files need no change. [Source and receipt](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/write-back-versions.sh#L65-L128), [pin updates and commit](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/write-back-versions.sh#L130-L211).

A push races every update since the fetch. The writer exits on recognized repository refusals and retries other push failures immediately, up to five attempts by default. Exhaustion leaves published artifacts in the registry. Another upload cannot repair the Git ref. [Attempt limit](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/write-back-versions.sh#L34-L45), [push handling](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/write-back-versions.sh#L213-L249).

Classify non-fast-forward errors separately and add bounded random delay between those attempts. Keep the fresh fetch, monotonic comparison and receipt lookup inside each retry. Delay costs time on an isolated collision. Serializing publishers would also queue unrelated chart work and still allow ordinary merges during write-back.

**Check.** Race two publishers against a temporary bare remote. Advance main between fetch and push with an unrelated commit. Finish the older publication last. Require both source receipts, the higher chart pin and the unrelated commit. Inject a rule refusal and require one attempt. Compare retries per successful receipt and elapsed write-back time with immediate retry.

## Medium priority: reuse registry evidence within one run

The image publisher skips a known digest after a registry match. It also pushes uncovered image targets. It then runs the entire chart group. For an existing version, the chart script checks pinned digests and calls `record_chart` on reuse. A mismatch triggers a broader version calculation. An occupied escalated version stops publication. [Image selection](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/images/push/push-changed.sh#L177-L219), [chart group and verification](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/images/push/push-changed.sh#L333-L358), [version reuse](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/push.sh.tpl#L186-L253), [collision handling](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/push.sh.tpl#L260-L294).

Both checks read remote values through Helm. The reuse check accepts an empty comparable digest set. Keep the verification result independent of that comparison. [Digest comparison](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/check-missed-bump.sh#L56-L101), [verification reads](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/verify-published-images.sh#L35-L64).

Share a downloaded chart between the reuse check and final verifier. Key the local copy by immutable registry digest and verify that the version still resolves to that digest. Keep the final comparison against this run's independent image observations. This saves a repeated transfer on reuse, at the cost of local storage and a digest lookup. A missing entry requires a fresh pull.

**Check.** Count chart pulls, uploads and bytes for an unchanged version before and after reuse. Require one artifact download, zero uploads and the same receipt. Change a mapped image digest and require escalation or failure. Replace the registry version between checks and require the verifier to reject stale evidence.

## Low priority: select packages before building their runfiles

`helm_chart` passes its package target to the push rule. The `HelmPackage` action includes chart sources, optional bundled values and the generated overlay. It copies files, merges values and runs Helm. A new version needs another packaging pass to set the final version and source annotation. A cache hit can still require downloading the output for the chart runner. [Target wiring](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/chart.bzl#L63-L76), [package inputs and action](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/push.bzl#L41-L96), [release packaging](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/push.sh.tpl#L298-L327), [output materialization](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/images/push/push-changed.sh#L339-L348).

Prototype selection in shadow mode. Compare each chart against its last completed publication, including changes from intervening failed runs. Track shared inputs, mapped images, deployment values and build configuration. Use the full chart set when history or dependency coverage is incomplete. The version calculator already queries dependencies and walks commit history. The CI affected-target selector includes deletions and broad configuration changes, but its output targets tests. [Version inputs](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/chart-version.sh#L146-L227), [history ordering](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/helm/chart-version.sh#L227-L246), [CI selection](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/tools/ci/affected-targets.sh#L89-L154), [test fallback](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/tools/ci/affected-targets.sh#L409-L427).

Selection can avoid package downloads across unrelated charts. It adds dependency tracking and requires complete verification records for skipped charts. A directory filter alone misses changes to an image built elsewhere. Keep registry verification for reused artifacts and preserve the existing chart version guard. [Publication records](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/images/push/push-changed.sh#L350-L358), [guard findings](https://github.com/jomcgi-org/homelab/blob/14681b5f9ad110a2b336ced8855bb0da2fb6fa59/bazel/tools/ci/chart_version_guard.py#L87-L125).

**Check.** Replay a docs edit, a shared dependency deletion, an image-only change and a first publication without history. Compare selected versions, unpacked chart contents, image pins and receipt coverage against the full publisher. Require identical results before enabling selection. Count executed `HelmPackage` actions separately from downloaded packages and actual pushes.
