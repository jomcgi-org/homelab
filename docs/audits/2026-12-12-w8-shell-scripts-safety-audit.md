# Bash safety audit

Reviewed tree `15cab9f2d9594bd45b32e8f6a668b368f22cd896`.

## Findings and verification criteria

1. **P1 · Release the OCI archive before handing off to the runtime.** Appending a suffix to the result of mktemp leaves the allocated file behind. The exit handler interpolates the archive path into shell text, and successful exec skips that handler. Allocate the actual archive, remove it after loading, and retain quoted cleanup for failures. With a fake runtime, require an empty scratch directory after both successful load/run and failed load under a TMPDIR containing spaces. See `bazel/tools/oci/oci_run.bzl:38-54`.
2. **P1 · Track ownership of the push references file.** Both push branches accept an existing REFS_TMP or allocate a file. Tagging expands the file contents without quotes and the final removal runs only on success, including for caller-supplied paths. Define ownership, pass each validated reference as one argument, and test failed push, failed tag, and successful tag with a stub crane. Require internal files to disappear and a caller-owned file to survive. See `bazel/tools/oci/apko_push.sh.tpl:99-117`.
3. **P2 · Clean up interrupted image assembly.** Two packaging actions delete their staging directories only after tar succeeds. Cover both with exit cleanup and inject a failing copy or tar in each. Require nonzero status and an empty scratch parent. See `bazel/tools/image/BUILD:61-73` and `bazel/tools/image/BUILD:92-135`.
4. **P2 · Extend lint coverage to emitted commands.** The lint harness selects tracked .sh files at warning severity. It misses the extensionless frontend, the push template and the generated OCI runner. Render these entry points and lint their executable bodies. Verify that a deliberately unquoted path is detected at info severity in each fixture. See `bazel/tools/ci/shellcheck_test.sh:4-13`, `bazel/tools/ci/ci:1-22`, `bazel/tools/oci/apko_push.sh.tpl:99-117` and `bazel/tools/oci/oci_run.bzl:74-80`.
5. **P3 · Preserve deliberate failure aggregation.** The generator launcher waits for each child and returns the combined failure status. Test one child failing while the other finishes before changing its errexit policy. See `bazel/tools/format/run-generators.sh:22-42`.

## Script inventory

Line numbers in each row refer to its source file. Mode entries show explicit option changes, including fixture bodies. Quoting entries record ShellCheck's word-splitting and array diagnostics at info severity or above. A dash means no such diagnostic. Scratch entries distinguish allocation, trap registration and recursive or forced rm sites. These static observations do not establish signal-path coverage. The repository lint harness uses a narrower severity threshold (`bazel/tools/ci/shellcheck_test.sh:8-13`).

| Source and reviewed lines | Explicit mode (line) | Quoting diagnostics (line) | Scratch and cleanup (lines) |
| --- | --- | --- | --- |
| `bazel/tools/bazel-cache-gc.sh:1-75` | `set -o errexit -o nounset -o pipefail` (13) | — | rm 71 |
| `bazel/tools/ci/affected-targets.sh:1-466` | `set -euo pipefail` (54) | — | mktemp 329; trap 332; rm 332 |
| `bazel/tools/ci/affected_targets_test.sh:1-613` | `set -euo pipefail` (3) | SC2086 (109) | mktemp 32; rm 92, 103, 558, 566, 572, 580 |
| `bazel/tools/ci/check-application-drift.sh:1-208` | `set -euo pipefail` (34) | — | mktemp 42; trap 43; rm 43 |
| `bazel/tools/ci/ci:1-519` | `set -euo pipefail` (31) | — | mktemp 403; trap 404; rm 404 |
| `bazel/tools/ci/ci_test.sh:1-1161` | `set -euo pipefail` (3), `set +e` (838), `set -eu` (841), `set -e` (873), `set +e` (1022), `set -e` (1073) | — | mktemp 279; rm 327 |
| `bazel/tools/ci/factory-node-controls.sh:1-21` | `set -euo pipefail` (2) | — | — |
| `bazel/tools/ci/local-affected-test.sh:1-51` | `set -euo pipefail` (2) | — | mktemp 34; trap 35; rm 26, 35 |
| `bazel/tools/ci/local_affected_test_test.sh:1-150` | `set -euo pipefail` (2) | — | mktemp 30; rm 74, 84, 98, 106, 114, 123, 132, 141 |
| `bazel/tools/ci/merge-preview.sh:1-34` | `set -eu` (4) | — | trap 23 |
| `bazel/tools/ci/merge_preview_test.sh:1-47` | `set -euo pipefail` (2), `set -eu` (28) | — | mktemp 5; trap 7; rm 7 |
| `bazel/tools/ci/ratchets.sh:1-17` | `set -euo pipefail` (3) | — | — |
| `bazel/tools/ci/registry-login.sh:1-36` | `set -euo pipefail` (10) | — | — |
| `bazel/tools/ci/registry_login_test.sh:1-111` | `set -euo pipefail` (4), `set +e` (60), `set -e` (65) | — | mktemp 40; rm 59 |
| `bazel/tools/ci/shared_runners_test.sh:1-276` | `set -euo pipefail` (3), `set -eu` (26), `set -eu` (49), `set -eu` (58), `set -eu` (74), `set -eu` (82) | — | mktemp 7; trap 8; rm 8 |
| `bazel/tools/ci/shellcheck_test.sh:1-13` | `set -euo pipefail` (2) | — | — |
| `bazel/tools/cluster/scripts/argocd-api.sh:1-149` | `set -euo pipefail` (2) | — | mktemp 68; trap 76; rm 74 |
| `bazel/tools/format/check-migration-ordering.sh:1-112` | `set -euo pipefail` (21) | — | — |
| `bazel/tools/format/check-migration-ordering_test.sh:1-59` | `set -uo pipefail` (5) | — | mktemp 14; rm 19 |
| `bazel/tools/format/fix-apko-checksum.sh:1-73` | `set -euo pipefail` (9) | — | — |
| `bazel/tools/format/format-code_test.sh:1-52` | `set -euo pipefail` (3) | — | mktemp 6 |
| `bazel/tools/format/format-svelte.sh:1-54` | `set -euo pipefail` (8) | — | — |
| `bazel/tools/format/run-generators.sh:1-42` | `set -uo pipefail` (25) | — | — |
| `bazel/tools/format/sync-helm-deps.sh:1-45` | `set -euo pipefail` (8) | — | — |
| `bazel/tools/format/update-apko-locks.sh:1-101` | `set -euo pipefail` (5) | — | mktemp 26; trap 27; rm 27 |
| `bazel/tools/format/update-atlas-sum.sh:1-20` | `set -euo pipefail` (4) | — | — |
| `bazel/tools/format/update-python-requirements-if-needed.sh:1-16` | `set -euo pipefail` (3) | — | — |
| `bazel/tools/format/update-python-requirements.sh:1-19` | `set -euo pipefail` (4) | — | — |
| `bazel/tools/format/validate-atlas-sum.sh:1-11` | `set -euo pipefail` (4) | — | — |
| `bazel/tools/git/check-commit-msg-ascii.sh:1-208` | `set -euo pipefail` (19) | — | — |
| `bazel/tools/git/check-stale-pr.sh:1-95` | `set -euo pipefail` (9) | — | — |
| `bazel/tools/git/post-rewrite-format.sh:1-31` | `set -euo pipefail` (4) | — | — |
| `bazel/tools/git/pre-push-ci-test.sh:1-34` | `set -euo pipefail` (14) | — | — |
| `bazel/tools/git/protect-main.sh:1-8` | No local strict options | — | — |
| `bazel/tools/hooks/block-kubectl-mutate.sh:1-20` | `set -euo pipefail` (12) | — | — |
| `bazel/tools/hooks/block-kubectl-mutate_test.sh:1-136` | `set -euo pipefail` (4) | — | — |
| `bazel/tools/hooks/check-adr-architecture-sync.sh:1-57` | `set -euo pipefail` (12) | — | — |
| `bazel/tools/hooks/check-adr-architecture-sync_test.sh:1-132` | `set -euo pipefail` (15), `set +e` (57), `set -e` (60), `set +e` (117), `set -e` (120) | — | — |
| `bazel/tools/hooks/check-ci-pipe-mask.sh:1-75` | `set -euo pipefail` (13) | — | — |
| `bazel/tools/hooks/check-ci-pipe-mask_test.sh:1-191` | `set -euo pipefail` (12) | — | — |
| `bazel/tools/hooks/check-constant-change-test-grep.sh:1-80` | `set -euo pipefail` (13) | — | — |
| `bazel/tools/hooks/check-constant-change-test-grep_test.sh:1-130` | `set -euo pipefail` (13) | — | — |
| `bazel/tools/hooks/check-em-dash.sh:1-55` | `set -euo pipefail` (15) | — | — |
| `bazel/tools/hooks/prefer-bb-remote.sh:1-54` | `set -euo pipefail` (10) | — | — |
| `bazel/tools/hooks/prefer-bb-remote_test.sh:1-115` | `set -euo pipefail` (12) | — | — |
| `bazel/tools/hooks/pretooluse-write-edit.sh:1-42` | `set -euo pipefail` (12) | — | — |
| `bazel/tools/hooks/testlib.sh:1-146` | No local strict options | — | — |
| `bazel/tools/hooks/validate-hooks-executable.sh:1-75` | `set -euo pipefail` (19) | — | — |
| `bazel/tools/hooks/validate-hooks-executable_test.sh:1-191` | `set -euo pipefail` (13) | — | — |
| `bazel/tools/http/test/archive_mode_test.sh:1-8` | `set -euo pipefail` (2) | — | — |
| `bazel/tools/mandoline/mandoline_test.sh:1-10` | `set -euo pipefail` (3) | — | — |
| `bazel/tools/oci/apko_push.sh.tpl:1-117` | `set -o errexit -o nounset -o pipefail` (5) | SC2046 (113) | mktemp 99, 105; rm 116 |
| `bazel/tools/oci/verify-apko-lock.sh:1-27` | `set -euo pipefail` (5) | — | — |
| `bazel/tools/oci/verify-py3-image.sh:1-63` | `set -euo pipefail` (9) | — | — |
| `bazel/tools/workspace_status.sh:1-49` | `set -o errexit -o nounset -o pipefail` (5) | — | — |
| `projects/factory/toolchain/bootstrap.sh:1-164` | `set -euo pipefail` (3), `set -euo pipefail` (62), `set -euo pipefail` (83), `set -e` (107), `set -eu` (130), `set -eu` (137), `set +e` (153), `set -e` (156) | — | mktemp 45, 108; trap 46, 94, 109; rm 46, 92, 109, 152 |
| `projects/factory/toolchain/bootstrap_test.sh:1-135` | `set -euo pipefail` (3), `set -eu` (33), `set -euo pipefail` (40), `set -euo pipefail` (55), `set -euo pipefail` (64) | — | mktemp 5, 110; trap 6; rm 6, 112 |
| `projects/factory/toolchain/browser_test.sh:1-56` | `set -euo pipefail` (3) | — | mktemp 7; trap 8; rm 8 |
| `projects/factory/toolchain/check-reader-grants.sh:1-27` | `set -euo pipefail` (3) | — | mktemp 5; trap 6; rm 6 |
| `projects/factory/toolchain/check_reader_grants_test.sh:1-40` | `set -euo pipefail` (3), `set -eu` (15), `set -eu` (22) | — | mktemp 5; trap 6; rm 6, 35 |
| `projects/factory/toolchain/retain_browser.sh:1-32` | `set -euo pipefail` (2) | — | mktemp 12; trap 13; rm 13 |

## Generated shell and test bindings

- `bazel/tools/ci/BUILD:105,108,109,114,120,121,126,128,135,136,141,143,144,145,172,186,188` — shell target inputs or action declarations.
- `bazel/tools/ci/oci_push_layout_test.py:73,81` — shell generation, invocation or script references.
- `bazel/tools/ci/pr_content_scan_test.py:256` — shell generation, invocation or script references.
- `bazel/tools/ci/regression_probe.py:241,292` — shell generation, invocation or script references.
- `bazel/tools/ci/source_ratchet.py:340,490` — shell generation, invocation or script references.
- `bazel/tools/ci/source_ratchet_test.py:142,143,155,166,177,298` — shell generation, invocation or script references.
- `bazel/tools/ci/test_source_reachability_test.py:140,145` — shell generation, invocation or script references.
- `bazel/tools/cluster/BUILD:14` — shell target inputs or action declarations.
- `bazel/tools/format/BUILD:21,22,65,74,82,97,100` — shell target inputs or action declarations.
- `bazel/tools/format/doc_links/check_doc_links.py:115` — shell generation, invocation or script references.
- `bazel/tools/format/doc_links/check_doc_links_test.py:57,167` — shell generation, invocation or script references.
- `bazel/tools/format/helm_deps/BUILD:20` — shell target inputs or action declarations.
- `bazel/tools/format/helm_deps/check_helm_deps.py:175,190,197` — shell generation, invocation or script references.
- `bazel/tools/format/helm_deps/check_helm_deps_test.py:203` — shell generation, invocation or script references.
- `bazel/tools/format/invariants/check_invariants_test.py:166` — shell generation, invocation or script references.
- `bazel/tools/git/BUILD:3` — shell target inputs or action declarations.
- `bazel/tools/hooks/BUILD:5,9,11,12,18,20,27,29,30,36,38,39,45,46,51,52` — shell target inputs or action declarations.
- `bazel/tools/http/multiarch_http_file.bzl:63,82,225` — shell generation, invocation or script references.
- `bazel/tools/http/test/BUILD:8` — shell target inputs or action declarations.
- `bazel/tools/image/BUILD:61,92,121` — shell target inputs or action declarations.
- `bazel/tools/image/multitool_tar.bzl:77` — shell generation, invocation or script references.
- `bazel/tools/image/node_tar.bzl:37` — shell generation, invocation or script references.
- `bazel/tools/js/node_modules_tar.bzl:27` — shell generation, invocation or script references.
- `bazel/tools/mandoline/BUILD:15,23,41` — shell target inputs or action declarations.
- `bazel/tools/oci/BUILD:7,8` — shell target inputs or action declarations.
- `bazel/tools/oci/apko_image.bzl:270` — shell generation, invocation or script references.
- `bazel/tools/oci/digest_manifest.bzl:62` — shell generation, invocation or script references.
- `bazel/tools/oci/oci_run.bzl:18` — shell generation, invocation or script references.
- `bazel/tools/oci/py3_image.bzl:128` — shell generation, invocation or script references.
- `projects/factory/toolchain/BUILD:16,18,29,30` — shell target inputs or action declarations.
- `projects/factory/toolchain/install.py:57` — shell generation, invocation or script references.

The installed wrapper enables all three strict options and forwards quoted arguments (`projects/factory/toolchain/install.py:54-61`). The packaged Prettier wrapper quotes its computed root and forwards arguments across exec, with no explicit strict options or scratch allocation (`bazel/tools/image/BUILD:121-130`). Node module staging registers exit cleanup and places materialized directories beneath that root (`bazel/tools/js/node_modules_tar.bzl:36-37`, `bazel/tools/js/node_modules_tar.bzl:86`).

## Coverage limits and additional actions

- **P1 · Fail closed on branch lookup errors.** The main-branch hook checks a quoted branch name, but a failed Git query leaves it empty and the conditional returns success. Stub Git to return nonzero and require the hook to refuse the commit. Also test main, a work branch and detached HEAD under the intended policy (`bazel/tools/git/protect-main.sh:1-8`).
- **P2 · Clean up standalone test runs.** Four harnesses use caller-owned TEST_TMPDIR or allocate a fallback without registering cleanup. The formatter test creates its own child directory in either case. Run each with TEST_TMPDIR unset and a dedicated TMPDIR, then inject a failure. Require no owned paths after either exit and preserve a sentinel in a supplied TEST_TMPDIR (`bazel/tools/ci/affected_targets_test.sh:32`, `bazel/tools/ci/ci_test.sh:279`, `bazel/tools/ci/local_affected_test_test.sh:30`, `bazel/tools/ci/registry_login_test.sh:40`, `bazel/tools/format/format-code_test.sh:6-52`).
- **P3 · Make fixture dispatch explicit.** The affected-targets test runs a setup variable in command position and interpolates a case name into a check function. Limit dispatch to known functions and test an unknown case. The migration-ordering override deliberately splits words. Exercise multiple roots and specify how a path containing spaces should be represented (`bazel/tools/ci/affected_targets_test.sh:100-110`, `bazel/tools/format/check-migration-ordering.sh:84-86`).
- The sourced hook helper inherits the caller's option state and quotes each candidate path. Exercise it via the test that sets strict options before sourcing (`bazel/tools/hooks/testlib.sh:1-20`, `bazel/tools/hooks/check-ci-pipe-mask_test.sh:12-28`).
- Bootstrap tests cover failed installation, cache preservation and allocation beneath the exported TMPDIR. The reader-grants test checks exact arguments and propagation of statuses 0 and 17. Add an assertion on owned staging directories after each injected failure (`projects/factory/toolchain/bootstrap_test.sh:86-112`, `projects/factory/toolchain/bootstrap_test.sh:127-135`, `projects/factory/toolchain/check_reader_grants_test.sh:23-39`).
- The OCI layout test verifies metadata inspection without executing the push script. It cannot establish tag argument boundaries or cleanup after a failed push (`bazel/tools/ci/oci_push_layout_test.py:70-84`, `bazel/tools/oci/apko_push.sh.tpl:99-117`).
