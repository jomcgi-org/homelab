# Bazel CI performance, 12 December 2026

This audit ranks work by graph breadth and position on the PR critical path. Elapsed times and current remote cache hit rates remain unverified. All line references use main at [e9241b4](https://github.com/jomcgi-org/homelab/tree/e9241b4dd23b78086727b710edad26fb042f83a2).

## High: PR image proof loads unrelated projects

After the affected tests finish, a non-main run builds `//bazel/images:push_all`. The aggregate names chart and image commands across projects. Even a PR with no selected tests reaches this stage. A warm cache can satisfy individual actions while the runner still analyzes the aggregate. [buildbuddy.yaml:310-316](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/buildbuddy.yaml#L310-L316), [buildbuddy.yaml:338-354](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/buildbuddy.yaml#L338-L354), [bazel/images/BUILD:21-42](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/images/BUILD#L21-L42)

Start with a PR fast path for a single document proven outside the aggregate's input closure. Keep the full queue build and default to the aggregate on query failure. Compare profiles for a document edit and an image input edit. Check that the latter still builds the consuming image. Compare analysis time and remote executions separately.

## High: path fallbacks widen the test gate

A change to any file under `bazel/` selects `//...`. So does any deletion or a change to `MODULE.bazel`. The module registers separate image locks with `apko.translate_lock`, yet selection stops before dependency analysis. The selector passes the full pattern to `bazel test` through the target pattern file. Selection alone gives no count of cache misses. [MODULE.bazel:751-779](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/MODULE.bazel#L751-L779), [bazel/tools/ci/affected-targets.sh:131-162](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/ci/affected-targets.sh#L131-L162), [bazel/tools/ci/local-affected-test.sh:36-46](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/ci/local-affected-test.sh#L36-L46)

Narrow the tooling prefix first. Allow one known documentation path to reach dependency selection after checking its consumers. Keep the module, deletion and unknown tooling fallbacks. Add paired fixtures to `affected_targets_test.sh` for that document and a tooling BUILD change. Today both select the full suite. Require the document fixture to select only its consumers.

## Medium: selection can delay the full-suite fallback

For changed sources, the selector probes labels before it computes reverse dependencies in the closure of every test. Each query gets its own timeout, 600 seconds by default. If the second query times out, the runner still starts the full test gate. [bazel/tools/ci/affected-targets.sh:327-336](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/ci/affected-targets.sh#L327-L336), [test_query and timeout fallback:402-415](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/ci/affected-targets.sh#L402-L415)

Give both queries a shared deadline. Use a fake Bazel that answers the probe slowly and stalls on the second query. Check total query time against the shared budget and require the output to contain `//...`.

## Medium: stamped actions consume invocation-specific inputs

The main publish script sets `BAZEL_ARGS` to include `--stamp`. Stamp-aware digest helpers can then consume volatile status, including the invocation timestamp, even when their filter only reads an image digest. Two runs can produce equal output under different remote action keys. Ordinary CI already avoids global stamping. The fixed `SOURCE_DATE_EPOCH` also protects apko layer times and image creation times from wall-clock variation. [bazel/images/push/push-changed.sh:14-18](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/images/push/push-changed.sh#L14-L18), [BAZEL_ARGS:47](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/images/push/push-changed.sh#L47), [.bazelrc:45-56](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/.bazelrc#L45-L56), [.bazelrc:70-89](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/.bazelrc#L70-L89)

Scope a proposed fix to the digest helper. Give it an unstamped input path while preserving the stamped publish tag. Build one image twice at the same revision from separate output bases with a shared remote cache. Compare OCI digests and inspect the digest action inputs and remote hits. Keep the tag check in the publish test.

## Low: tag discovery adds checkout state to stable status

`auto_version` uses `git describe` and falls back to `0.0.0`. Two clones of the same tree can emit different `STABLE_MONOREPO_VERSION` values when their matching tags differ. A stamped action reading stable status can then miss the cache. The image tag itself uses the commit date. [bazel/tools/workspace_status.sh:7-14](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/workspace_status.sh#L7-L14), [base_image_tag and emitted keys:34-49](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/bazel/tools/workspace_status.sh#L34-L49)

Check downstream status consumers before removing the version field. Run the status command in two disposable clones at one commit. Add a matching annotated tag in only one clone. After removal, compare the complete outputs and verify that the image tag still matches.

## Low: disk diagnostics walk the runner twice

`workspace_breakdown` runs recursive disk usage scans before classification and again at the end. Both walks add filesystem reads on a successful run, including one with warm action caches. Keep the cheap filesystem summary and run the detailed walk only when free space crosses a threshold. Test both sides with stubbed disk readings and count invocations of `du`. [buildbuddy.yaml:48-56](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/buildbuddy.yaml#L48-L56), [buildbuddy.yaml:436](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/buildbuddy.yaml#L436)
