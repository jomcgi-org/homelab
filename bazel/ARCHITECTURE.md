# Build and CI Architecture

Everything that turns a commit into tested code, images and published charts: the Bazel graph, the vendored developer tools, the BuildBuddy workflow, the local `ci` loop, the formatters and generators, and the Claude and git hooks. Current as of [1681ff66c](https://github.com/jomcgi-org/homelab/commit/1681ff66ccbabfc4fe1bf054ca98e246a9029f59) (2026-12-02).

What happens after publish (chart versions, the write-back commit, Kargo, ArgoCD) is in `projects/home-cluster/platform/ARCHITECTURE.md`.

---

## 1. Developer tools

No Bazel runs on a Mac. `bootstrap.sh` pulls the host's slice of the tools image named in `.tools-version` (`ghcr.io/jomcgi/homelab/bazel/tools/image:tools-v2`, built by `bazel/tools/image/BUILD` as a `rules_oci` index over linux/amd64, linux/arm64 and darwin/arm64) with `crane export` into `~/.cache/homelab-tools-v2`, keyed by manifest digest so a re-run is a no-op until the image moves. That tag is floating: every push carries only the stamped build tag, so main's publish (`bazel/images/push/push-changed.sh`) points `:tools-v2` at the digest it found published on each run, whether it pushed the image or skipped it, after the charts are published and verified (a retag error warns, it never blocks a deploy; the last main run wins, not the newest commit). Without that step the tag froze when the branch-name tag left `remote_tags`, and fresh bootstraps failed the `REQUIRED_TOOLS` check. `.envrc` puts `bazel/tools/ci` and that cache's `usr/bin` on PATH and checks for a newer digest in the background. The image carries pinned per-platform binaries (argocd, bb, buildifier, buildozer, claude, crane, gh, gofumpt, helm, kind, op, ruff, shellcheck, shfmt), node, pnpm, prettier with the Svelte plugin, and a Python 3.13 runtime with its pip dependencies. Bootstrap validates the issue #3915 commands before recording a digest, so a partial extraction is never accepted as current. The image deliberately carries no `gazelle`: the only gazelle the multitool lockfile can supply is aspect-gazelle, a different program from `//:gazelle_binary`, and the correct one links a cgo tree-sitter that the amd64 executors cannot cross-build for darwin.

Factory coders install local CI tools with [projects/factory/toolchain/bootstrap.sh](../projects/factory/toolchain/bootstrap.sh) and source the generated `env.sh` in each shell.

Direct `bazel` on the Mac is blocked by a Claude hook (`bazel/tools/hooks/prefer-bb-remote.sh`). darwin has no executors, so the loop is `ci` (section 5).

(see: `bootstrap.sh`, `.envrc`, `.tools-version`, `bazel/tools/image/BUILD`, `bazel/tools/image/README.md`, `bazel/tools/tools.lock.json`)

**Why.** Building the tool tree through `bazel_env` took about 45 seconds warm and needed a working local Bazel just to render a chart, and every environment (Mac, CI, agent guests) resolved tool versions separately (ADR tooling/001). A symlink subtree was rejected because on macOS the links resolved to the host's `/usr/bin`; the whole filesystem is extracted so Python finds its stdlib at a relative path. One multi-arch image with one lockfile pins the tools for hosts that use the image, at the cost of a daily digest check and a bootstrap that depends on GHCR being reachable.

---

## 2. The Bazel graph

bzlmod only (`MODULE.bazel`, no WORKSPACE). Language rulesets: `rules_go` with Gazelle and a `nogo` set (`bazel/tools/lint`), `aspect_rules_py` over the CPython 3.13 toolchain of `rules_python` (`.bazelrc` selects the python-build-standalone archives without debug symbols, because every Python test and image carries the interpreter), `aspect_rules_js` on pnpm 10 (`rules_ts` and `rules_esbuild` were dropped in #6913 once no target loaded them), `rules_oci` and `rules_apko`, `rules_multitool`, `rules_multirun`, `aspect_rules_lint`, `rules_shell`, and `toolchains_buildbuddy` for the RBE C++ toolchain. Two in-repo rulesets: `bazel/helm` and `bazel/tla` (TLC model checks as `tlc_test`, with a vendored JRE, a spec linter as `tla_spec_lint_test`, a spec-to-code drift check as `tla_drift_test` and reusable modules in `bazel/tla/packs`). Binaries no ruleset provides (goose, egctl, envoy) are vendored by the `multiarch_http_file` and component-specific repo rules in `bazel/tools/http`, sha256-pinned per arch, with the comment on each `MODULE.bazel` entry recording why that pin and that arch set.

Python dependencies are `@pip//<package>` from the pip hub over `//:uv.lock` via `rules_python`'s `pip.parse(uv_lock = "//:uv.lock")`; `requirement()` syntax is wrong here. Runtime packages, `[dependency-groups].dev`, and `[tool.uv].override-dependencies` live in `pyproject.toml`; `bazel/tools/format/update-python-requirements.sh` refreshes `uv.lock` with `@multitool//tools/uv`.

`rules_apko` is patched (`bazel/patches/rules_apko_no_range.patch` under a `single_version_override`) so each apk is fetched whole: upstream's three ranged requests collide with Bazel's own resume `Range` header on a flaky link and abort analysis (#4849; dropping the patch is #5399). Under `--config=ci` every `rctx.download` goes through BuildBuddy's Remote Asset API with local fallback, so a cold queue candidate no longer depends on Wolfi or PyPI being healthy. Opt-in `--config=nativelink` in `bazel/remote.bazelrc` targets the in-cluster NativeLink RBE service (`projects/home-cluster/platform/nativelink/`, [HOME-2495](https://factory-plan.jomcgi.dev/factory/issue/HOME-2495#comment-35641)) using the same `@buildbuddy_toolchain//:platform` and Ubuntu 22.04 worker image without altering CI.

**Closed-world BUILD generation.** `bazel/sync/sync-all.sh` runs before graph analysis in `buildbuddy.yaml`, `local-affected-test.sh`, and `ci`: it seeds generated files (`bazel/generated.MODULE.bazel`, `bazel/generated.go_repo_config.WORKSPACE`, `bazel/images/BUILD`, `bazel/images/digests/BUILD`, `image.toml` and `py.toml` `BUILD` files), invokes the prebuilt pure-Go `homelab-gazelle` binary (or a cached local binary under `bazel/`, which it builds and keeps until an input of `//:gazelle_binary` changes) with `-repo_config` to emit git-ignored pure Go `BUILD` files without `bazel run` overhead, and runs `bazel-sync --post-gazelle` to verify that every remaining `BUILD` file is explicitly listed in `bazel.toml`. `//:gazelle` carries the `argocd` (helm), `bzl`, `go`, and `proto` languages, with `# gazelle:go_naming_convention_external import` so external Go deps resolve to the labels `go_deps` creates. Full formatting (`bazel run //bazel/tools/format:format`) runs in CI's format stage. List a directory of Python files that are data for another package, such as a chart's `files/`, under `[python].exclude_dirs` in `bazel.toml`. If you do not, it becomes a package of its own and the parent's `glob` skips its files.

(see: `MODULE.bazel`, `.bazelrc`, `bazel/remote.bazelrc`, root `BUILD`, `bazel/requirements/README.md`, `bazel/tools/http/`, `bazel/patches/`)

**Why.** bzlmod with pinned rulesets and sha256-pinned binaries is what lets BuildBuddy cache actions across runners; `aspect_rules_py` was chosen over `rules_python`'s rules because its venv-style binaries are what the image layers package, and the `no-rules-python` Semgrep rule was written to hold the line. Running Gazelle locally was rejected after aspect-gazelle rewrote BUILD files by its own defaults in whichever directory you were editing, silently; CI-only generation costs a second commit per BUILD change and buys a single correct generator. The apko patch and the remote downloader trade a vendored patch and a BuildBuddy dependency for queue candidates that stop failing on an upstream mirror.

### Generated sources in clean checkouts

When ordinary tooling needs generated source files, check in only those
outputs and keep their pinned Bazel generator authoritative (#7066).
Its first user, EmberVM's `node.proto` Go stubs and their CI copy and drift
steps, was deleted with the hub (HOME-262).

**Why.** Bazel-only Go protobuf files left a fresh checkout unable to run root
`go build`, `go vet`, or `go mod tidy`. Two tracked copies support those tools
without replacing the build inputs. Serial copy avoids formatter races;
read-only drift verification on the new head prevents a stale copy from
passing through the autoformat author guard.

---

## 3. Images

Application images use apko (`bazel/tools/oci/apko_image.bzl`) over Wolfi packages, non-root uid 65532, from an `apko.yaml` plus a committed `apko.lock.json`. Two other shapes remain: `go_image` with a distroless base and `py3_image` with an Ubuntu or custom base. Every macro emits `{name}.push` (collected into the generated `//bazel/images:push_all` multirun), `{name}.info` (an `OciImageInfo` provider), and for apko a `{name}_lock_test` that fails when the lock's config checksum no longer matches the YAML.

For images listed in a chart's Bazel image mapping, [`helm_images_values`](helm/images.bzl) generates repository, tag and digest values that are [merged into the chart at package time](helm/chart.bzl). Charts can also pin external images directly in checked-in values, as the [factory chart does for kubectl](../projects/factory/chart/values.yaml#L106).

**Image architectures.** `apko_image` defaults `arm64 = True`; all callers pass `False`. Noded's unused arm64 cross-build and index were retired under #7065 (Joe's 2026-10-28 decision). `go_image` and `py3_image` build one image, selecting Linux for the caller's CPU through their existing platform transitions. Linux CI selects amd64. The default distroless base contains only amd64; another CPU requires a matching custom base. The Ubuntu `python_base` retains its existing amd64 and arm64 registrations. Re-adding an apko arch is `arm64 = True` plus `multiarch_tars`; `arm64 = False` needs concrete per-arch `tars`. Combining `arm64 = False` with `multiarch_tars` fails to push a layer blob at push time, so PR CI stays green and main's deploy is what breaks.

**Why.** No caller used the Go or Python multi-platform branches (#7081).
Removing them preserves the single-platform image, load, push and digest
targets. Python's unused `multiarch_tars` argument is removed; concrete layers
belong in `tars`. The build-only per-domain image scaffold was retired under
#7026; shared Python base platform registrations are unchanged.

Digests are reproducible: `.bazelrc` pins `SOURCE_DATE_EPOCH` to a constant so apko stops stamping a wall-clock `created` time, and `--stamp` is applied only by the push job, never by `--config=ci`, because a stamped graph turns every image's digest rule into a cache miss. A layer rule here must give its files a fixed time, owner, mode and order, and leave out files that depend on the download. A cache miss then builds the same digest again. One layer does not do this yet: `next build` writes the CPU count of the executor into `//projects/factory/itsaplan-web:standalone_tar`. On main, `bazel/images/push/push-changed.sh` builds everything, reads each image's content digest from `//bazel/images/digests:manifest`, and pushes only what the registry does not already hold; PR branches `bazel build` the images and push nothing.

Before the first selected image is pushed, the publisher checks every selected
push target's real runfiles with `bazel run --run_under` and the same CI flags.
The read-only wrapper takes the actual image path from the generated push script,
walks index/manifest/config/layer descriptors, and checks readable files and sizes.
It logs digests and broken-link paths without executing the push. Images already
proven present remain skipped. OCI and Claude-runtime changes also exercise this
check on the Claude push target in PR and queue CI.

**Why.** After #7681, main's tests and image builds passed but publication failed
opening a Claude image layer blob. A later runner could read all 17 referenced
blobs; the original failure was not reproduced. Checking the runner's actual push
closure catches this class of failure before registry writes, without changing
cache policy or downloading images that would otherwise be skipped. Successful
publication and verified rollout remain separate requirements.

Lock maintenance: `update-apko-locks.sh` re-resolves a lock (needs Bazel, and pins the host's execution platform so a registered foreign execution platform cannot hand it the wrong apko binary, as the aarch64 OCaml platform once did), `fix-apko-checksum.sh` re-hashes a config-only edit without Bazel, and the Renovate apko-lock CronJob refreshes every lock weekly on its own PR. The lock checksums the whole YAML file, so a comment edit invalidates it.

(see: `bazel/tools/oci/`, `bazel/images/README.md`, `bazel/images/push/push-changed.sh`, `bazel/tools/format/update-apko-locks.sh`, `bazel/tools/format/fix-apko-checksum.sh`, `projects/home-cluster/platform/renovate/chart/`)

**Why.** apko over Dockerfiles gives a package-locked, non-root, reproducible image without a daemon, and the `no-dockerfile` rule exists to keep it that way; the aarch64 half was dropped because nothing could run it and every lock refresh re-baked it anyway. Content-digest pushes replaced `bazel run push_all`, which materialised every image's runfiles on the runner and was the repo's largest single source of BuildBuddy download. The accepted cost is that an identical rebuild pushes nothing, so a chart pinning a build-timestamped tag can name a tag that was never pushed, which is what `check_helm_deps.py` catches.

---

### Private inputs

`//bazel/tools/mandoline` gives the Semgrep mandoline layer and binary from the
private image `ghcr.io/jomcgi/mandoline`, pinned by image digest in
`MODULE.bazel`. The repository rule `private_oci_layer` checks the manifest and
fetches only the pinned layer, with the GHCR login that CI writes before Bazel
runs. It runs curl on the runner, so the remote downloader never sees the
credential or the registry token. A build
without GHCR credentials fails to fetch it. The external repository exports the
blob to `//bazel/tools/mandoline` only, and only `//projects/factory/...` can see
its targets. Only private images may use them. `rules_oci`'s `oci.pull` is not
used here, because its repositories are visible to the whole workspace. Three
images hold the layer: `//projects/factory/harness/codex:image`,
`//projects/factory/harness/claude:image` and
`//projects/factory/reviewer/harness:image`. CI builds and tests them but does
not publish them, because nothing runs them since factory v1 left (HOME-2506).
`check-publishers.sh` fails when an image push depends on the layer.

**Why.** Bazel builds the private INTSEC audit Harness at
`//projects/factory/harness/claude:image` (HOME-234). The
sandbox gets no GHCR token. Copies of the layer and binary in the BuildBuddy
cache, which is private to the org, are accepted
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-234#comment-5555)).

## 4. CI: GitHub Actions PR Checks and BuildBuddy Main Publish

Required pull-request and merge-queue checks (`pr-checks`, GitHub Actions `integration_id: 15368`) run in `.github/workflows/pr-checks.yml` on in-cluster gVisor-forked warm Bazel runners backed by NativeLink RBE (`projects/home-cluster/platform/substrate/scaleset-bridge/ARCHITECTURE.md`). The job fails closed if a runner starts cold without a warm tag, runs fast ratchets, executes the configured Bazel test suite via Skyframe + NativeLink RBE, and verifies all non-Docker parity gates in a single snapshot restore.

One action in `buildbuddy.yaml`, `pr-checks`, handles pushes to `main` and explicit `factory-merge-preview/*` replays. Every run clones full history (`git_fetch_depth: 0`) and uses the same runner and snapshot namespace. A gate requires `GIT_BRANCH` to equal `GIT_REPO_DEFAULT_BRANCH` and `GIT_PR_NUMBER` to be zero before routing into publishing or chart-version write-back. The PR-number condition keeps a pull request from a fork branch named `main` out of that route: PR events set `GIT_BRANCH` to the head ref and `GIT_PR_NUMBER` non-zero, push events never set a PR number, and a fork's push fires the fork's webhooks. Credential isolation is unchanged by the gate: BuildBuddy injects secrets for every trusted event, including same-repo events and collaborator fork PRs, executes the YAML from the pushed branch, and already supplied `GHCR_TOKEN` to `pr-checks`; `ON_MAIN` is a routing guard inside a PR-controlled script.

Tests run before the main-only publish, so a failing suite cannot ship images or charts. PR and merge-queue runs prove the image build and render the manifest diff but never publish. A normal main run calls `push-changed.sh`, writes published chart versions back as the repository owner through the ruleset's existing bypass, then runs formatting and generators read-only. Publishing stays before formatting so a formatter tool failure cannot prevent tested images from shipping, while format drift still makes the action fail. A main head with subject `chore(charts): publish*` retains the existing skip of images, publishing, write-back and formatting, even when the version-only classifier below rejects it. A push whose head is a `style: auto-format` commit publishes normally, because rebase merges routinely land the format bot's commit as the head of a PR that changed a chart. PR and merge-queue runs have a two-hour ceiling, as do main runs, for a wide cold image rebuild.

A main run releases a chart when its content changes. The content is the chart package and each tracked file in the `deploy` directories beside the chart. `release-digest.py` makes one digest of it. The digest leaves out BUILD files, the Markdown files in `deploy`, the versions that the Applications pin, and what differs between two builds of the same content: the chart version, the source commit and the timestamp tag of an image that has a digest. The message of a write-back commit is the receipt of the release. It holds the source commit and the digest, and the next run compares with it.

```mermaid
flowchart TD
  package["package of the commit"] -->|has the digest of main's version| keep["record main's version"]
  package -->|has another digest| push["upload it under the number of the commit"]
  keep -->|is compared again by| back["write-back-versions.sh"]
  push -->|is compared again by| back
  back -->|finds that a newer commit is published, or the same digest| same["main keeps its version"]
  back -->|finds a lower number| new["main names the new version"]
  back -->|finds a higher number of an older commit, publishes again| package
```

Each commit after the source of main's version takes one step. A `feat` subject gives the next minor and a breaking subject gives the next major, or the next minor before 1.0. Each other subject gives the next patch. The number therefore depends on the commit alone, and a later commit has a higher number in whatever order the publish runs end. A run stops if it cannot read the history, the registry or the content, or if the registry has other content under its number.

`refs/published/charts` names the newest commit whose publish is complete. Each run moves it to its own commit at the end. If a version changed, the same atomic push has the write-back commit. The push fails if the ref or `main` moved after the run read them, and the run then compares again. So two runs that overlap always see each other. A run with a new version first waits until the open merge groups have landed or failed, for six minutes at most. To see if the publish of a merge is complete, run `git fetch origin refs/published/charts` and then `git merge-base --is-ancestor <merge> FETCH_HEAD`.

The run publishes again after a revert that lands during the publish of the reverted commit. The run of the revert keeps main's version, and then the slower run writes the reverted content.

A person lowers the pin in `deploy/application.yaml` to deploy an older release. The pin stays until the next release of the chart. A publish that runs at that moment can release the chart and raise the pin again, so look at the pin when the publish is done. To go forward, change a file of the chart or of `deploy`. A comment is enough.

**Why.** Until December 2026 each commit that changed a possible input gave a chart a new version, and an edit of `bazel/helm/BUILD` or `MODULE.bazel` released every chart. On 2026-12-23 until 12:40 UTC, 391 of 483 new versions had the content of the version before. Such a version runs the hook Jobs of `factory` and `jomcgi-site` again. A changed tag or commit alone never needs a rollout, because charts deploy images by digest. An unchanged chart also gets no number in the registry, because a Kargo Warehouse makes Freight from each number there ([HOME-116](https://factory-plan.jomcgi.dev/factory/issue/HOME-116)). A run without a new version pushes nothing to `main`, because each push there makes the merge queue test all waiting groups again. On 2026-12-23 from 14:37 to 15:23 UTC, 7 empty receipt commits threw away 12 minutes of queue runs. A push with a new version waits for the same reason: a publish takes about as long as the checks of a merge group, so without the wait the push came when the groups were almost done.

All runs execute `bazel/sync/sync-all.sh` before graph analysis, generating git-ignored Go, image, Python (`py.toml`), and module files in place without committing generated `BUILD` files back to PR branches. Main retains its tests, publication, then read-only formatting order.

The full format stage still runs `bazel run //bazel/tools/format:format` plus the format-stage guards in section 6 after image validation, then checks tracked drift. Both generation paths share the same PR writeback and main/queue refusal. Drift on a PR branch is committed and pushed as ci-format-bot, and the run exits red so the generated head must pass fresh required checks. Drift on main or a queue candidate fails without committing or pushing.

**Why.** Helm proves that templates render, but it does not enforce the API server's required fields or reject unknown fields. [`//bazel/helm:chart_admissibility_test`](helm/BUILD) checks chart renders with kubeconform in strict mode. The Kubernetes schema pin follows the k3s minor version in [install-node.sh](../projects/home-cluster/nodes/install-node.sh) and uses the newest available standalone-strict patch for that minor. CRD schemas come from pinned charts. The offline schemas and an invalid `secretKeyRef` negative control keep the result reproducible and fail closed without giving CI cluster credentials.

Runner cost is dominated by cold snapshot restores, so the action keeps one shared workspace, removes Bazel's sandbox stash before the runner snapshots the VM, and disables the stash under `--config=ci`. `resource_requests` are part of the snapshot key, so changing them invalidates every snapshot and they change rarely. The Buck2 rules action that was disabled in August went with the `buck2/` tree (#6913). `gh run` sees none of this: PR and queue checks live on BuildBuddy, and a red one is re-triggered from there.

`WRITE_BACK_ONLY` defaults to false. Only an `ON_MAIN` head already recognized by the write-back subject can enable it, after a successful, nonempty `git diff --no-renames --name-only -z HEAD~1 HEAD --`. Every path must be exactly `projects/<project>/chart/Chart.yaml` or `projects/<project>/deploy/application.yaml`. A project can be nested, as in `grimoire/corpus`. Each component has only ASCII letters, digits, underscores or hyphens. Multiple projects may occur. NUL records preserve filenames; disabling rename detection exposes both sides of renames. A missing parent, failed or empty diff, an outside path or an unsupported project name leaves the flag false. Ordinary main commits, PRs (including a head branch named main), queue candidates and formatter-bot heads retain their test and generated-source gates.

Verified version-only heads skip stage 2 and the post-format Go-stub build, Gazelle test and stub comparison. No `bazel test` command runs on that path. The chart-version and source ratchets and `test_source_reachability.py` remain fatal on the head; reachability still queries the Bazel graph. Later checks and the EXIT snapshot-cleanup trap remain active. The snapshot premise is that the publishing run already tested and warmed the same source tree before writing version metadata. The action name and resources stay unchanged. Warm restore on the next PR still needs live evidence.

Stage skipping leaves the workflow invocation in place. The seven-day acceptance target remains about 2 to about 1 total main invocations per merged PR. Measure total invocations separately from full-suite and fast-path runs; unchanged triggers alone cannot establish that target. Repository regression fixtures establish routing behavior. Post-landing BuildBuddy invocations, warm snapshot restore and seven-day counts remain operational acceptance for #7457.

**Why.** Joe's 2026-10-28 decision retired the unused BDD future lane (#7088). Its commented action, CI tag exclusions and macro parameter were removed: no active target carried either excluded tag and no caller supplied the parameter. Ordinary `bdd_test` targets keep the `bdd` tag and run through the standard test selection.

The repository remains rebase-only, the merge queue remains the authoritative pre-merge gate, and a PR is never rebased by hand merely for BEHIND. The details are in `docs/agents/reference.md`, "Delivery mechanics".

(see: `buildbuddy.yaml`, `bazel/remote.bazelrc`, `.bazelrc` under `common:ci`, `bazel/images/push/push-changed.sh`, `bazel/helm/push.sh.tpl`, `bazel/helm/release-digest.py`, `bazel/helm/chart-version.sh`, `bazel/helm/write-back-versions.sh`)

**Why.** BuildBuddy keys runner snapshots by action name, so the former `pr-checks` and `deploy` actions could not share state even with identical resources. A tests-only `pr-checks` seed on main warmed one namespace but duplicated the full test run and still saved a second deployment snapshot. Folding deploy into the required action makes one main test result gate publication and refreshes one snapshot for later runs. Credential isolation is unchanged by the routing gate, not preserved by it. A main publish run restores a VM snapshot last written by a main run or a merge-queue candidate because BuildBuddy keys queue runs under the default-branch key, while the universal fallback can be written by any cold branch run, so re-running tests in that VM does not vouch for its state; the trust boundary is BuildBuddy's trusted-author check plus RBE for everything except apko, and the action split never provided one. Publishing before formatting accepts an unformatted main turning the action red in exchange for never blocking a good image on a missing formatter binary. Full-history clones cost about 150 MB once per cold fetch and let `chart-version.sh` walk the commits since the last publish; a shallow clone computed "no bump" for every chart and took main's deploy down.

---

## 5. The local loop: `ci`

`ci` (`bazel/tools/ci/ci`) runs lint, regen, ratchet, then test. `CI_BASE_REF` selects the base ref (default `origin/main`). Lint and regen select changed files against that base plus working-tree changes. `ci lint` formats only changed files with the PATH tools (buildifier is skipped if absent; CI covers BUILD files). `ci regen` runs `run-generators.sh` only when a generator input changed, syncs the vendored Helm archives when a Chart.yaml, Chart.lock, charts/*.tgz or a file of a library chart (`projects/shared/helm/*/chart/`) changes, and runs the migration-ordering check only when a migration changed. Helm sync requires the bootstrapped `helm` on PATH and fails with a `./bootstrap.sh` hint if it is missing.

`ci test` defaults to `CI_TEST_BACKEND=auto`. On Linux amd64 with `bazel` or `bb`, it uses NativeLink when you set `CI_NATIVELINK_ENDPOINT`, when port 50051 accepts connections on 127.0.0.1, or when `kubectl` and `${KUBECONFIG:-$HOME/.kube/factory-sessions.yaml}` are present. Bazel runs in the checkout after `sync-all.sh` and sends actions to NativeLink with the PR test filters. When no endpoint is open, it starts a temporary Kubernetes port forward to pod `nativelink-session-forward-0`, which relays only to the read-only NativeLink endpoint (`:50051`). Set `CI_TEST_BACKEND=nativelink` to require this path.

Otherwise, auto mode uses BuildBuddy. `CI_TEST_BACKEND=bb` always selects it. BuildBuddy ships the local diff (committed, staged, unstaged and untracked) to one hosted Linux runner with `bb remote`. When GitHub has the branch, `bb remote` gives the runner the head commit without its history, so `ci` first makes the runner fetch the branch down to the merge base. The image, exec properties and registry logins of that run mirror the `container_image`, `resource_requests` and logins of `pr-checks` (`ci_test.sh` asserts the parity). It runs `local-affected-test.sh` there with the PR test flags. `ci test -- //...` is the explicit full-suite escape hatch.

Set `CI_TEST_BACKEND=ate` to run tests in a warm ATE session. `auto` never selects it. `ate-ci-runner exec` sends local commits and worktree changes, including untracked files that Git does not ignore. The session reuses the Bazel server across runs. [The runner](tools/ci/ate-remote-test.sh) uses the same client environment and startup flags as the [seed](../projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh/bazel-warm.sh). It syncs generated files with the installed Gazelle. It queries affected targets from the local merge base unless you supply explicit targets. Both paths use the PR test filters and NativeLink.

[`ci ratchet`](tools/ci/ci) resolves the merge base of `CI_BASE_REF` and `HEAD` and fails if it cannot find one. [`ratchets.sh`](tools/ci/ratchets.sh) runs `chart_version_guard.py` then `source_ratchet.py` against that base and committed `HEAD`. If `projects/home-cluster/nodes` exists, it also runs `factory-node-controls.sh`. `ci ratchet` then runs the two PR guards that pr-checks runs outside `ratchets.sh`: the invariant marker check (`check_invariants.py --records-only --base --target`) and `pr_content_scan.py`, both against the same base. They read commits, so commit before you run it. Bare `ci` runs this step before remote tests, including with `SKIP_REMOTE=1`. A guard failure stops the run. Standalone `ci test` skips this step.

**Judge a run by its summary line, never by exit code.** `bb remote` exits 0 when the remote action fails (#4118), so `ci` requires positive evidence: an `Executed N out of M tests` line with no `FAILED`, or an explicit "no targets affected" line. A missing summary, an `Action failed`, a `Build did NOT complete`, and the apk duplicate-`Range` abort are each named and returned non-zero. `Executed 0` on an affected run gets a note: every affected test was a cache hit, so check that the changed targets are in the affected set (#5538). A run also fails when the runner sees no change and the checkout has some (HOME-2503).

Affected targets (`affected-targets.sh`) map changed files to source labels, probe them with one `set()` query, then take the tests that transitively depend on them over a test-only universe. The query fails closed to `//...` on any error, on an empty partial result, or on a timeout, after which the wedged Bazel server is shut down. A base that Git cannot compare with the head also selects `//...` (HOME-2503). Anything under `bazel/`, any BUILD, lock, `.bzl` or `.apko.yaml`, and any deleted file also fall back to `//...`. The same script runs on PR branches in `pr-checks`.

The pre-push hook runs `ci test` only under `RUN_CI_TEST=1`: every push is tested twice after landing anyway (the PR run, then the queue candidate). Two Claude hooks keep the loop honest: `prefer-bb-remote.sh` blocks direct `bazel` on the Mac, and `check-ci-pipe-mask.sh` blocks piping `ci` or `bb remote` output into `tail`, `grep`, `head` and friends or discarding it, because a truncated read is how a false-green report happens.

(see: `bazel/tools/ci/`, `bazel/tools/git/pre-push-ci-test.sh`, `bazel/tools/hooks/prefer-bb-remote.sh`, `bazel/tools/hooks/check-ci-pipe-mask.sh`)

**Why.** Linux amd64 hosts can use the cluster action cache without sending a diff to a hosted runner. Macs need a Linux runner because the executors do not support Darwin. `bb remote` reuses the Workflows backend, so its action cache is shared with PR CI. Each fail-closed heuristic was added after a false-green run, because `bb remote` cannot tell "the tests passed" from "the runner never ran them" (#4118) and `tests()` cannot see genrule suites (#5538); the accepted cost is the occasional `//...` fallback that could have been a subset.

---

## 6. Formatting, generators and guards

`//bazel/tools/format:format` is a multirun of four commands: `run_generators`, `format_code` (gofumpt, prettier, ruff, shfmt, buildifier through `aspect_rules_lint`), `format_svelte` (the same hermetic prettier with `prettier-plugin-svelte`, since rules_lint has no Svelte dialect), and `//:gazelle`. `run-generators.sh` runs `./bazel/sync/bazel-sync` (which emits git-ignored `bazel/generated.MODULE.bazel`, `bazel/images/BUILD`, and `bazel/images/digests/BUILD` from `bazel.toml` and repo `BUILD` files) and the posts manifest. `sync-helm-deps.sh` and the Atlas checksum update need `helm` and `atlas`, which the CI runner lacks. Local `ci regen` runs `sync-helm-deps.sh` (section 5). The migration pre-commit hook runs `update-atlas-sum.sh`. CI enforces both invariants read-only. BUILD generation through Gazelle stays in CI's Format stage.

**Why.** `format_code` formats no Rust. The removed direct `rules_rust` dependency and Rust 1.75 extension served only `format_code` (#7082). Omitting `rust` from `format_multirun` disables that language; `.bazelignore` alone does not exclude tracked Rust files from the formatter's Git selection. `format_code_test` exercises the generated runner with invalid tracked Rust and checks that the remaining configured formatters accept formatted files and reject drift.

CI guards each have their pure logic pinned by a bazel test. `chart_version_guard.py` runs before tests and rejects a PR that moves a published chart's `Chart.yaml` `version:` or raises the `targetRevision:` the bot writes for it (ADR platform/009: those lines belong to `chart-version-bot` after merge). Its scope mirrors `write-back-versions.sh`, so files the bot never writes stay hand-editable, and lowering a pin stays allowed as the revert lever. `source_ratchet.py` replaces the custom Semgrep rules removed in #4777 as a ratchet: it fails a PR that adds a new hand-pinned digest on a repo-built image, an in-cluster URL in source, sync Session I/O in `async def`, a Session passed to a thread, `session.add` in a loop, a `kubectl` write in a script, `Force=true` on an Argo CD object that is not a hook, or a Job without a deadline, and grandfathers what already exists. A line opts out with a `ratchet-allow: <rule> (<reason>)` comment. The format stage runs `./bazel/sync/bazel-sync --check` (closed-world generated `BUILD` and module files match `bazel.toml`), `bazel/tools/mandoline/check-publishers.sh` (no image push depends on the private mandoline layer), `check-migration-ordering.sh` (linear, non-duplicated Atlas versions), `check-commit-msg-ascii.sh --all` (Wrangler rejects non-ASCII commit titles), `validate-hooks-executable.sh` (every hook in `.claude/settings.json` exists and is executable), `check_readme_structure.py` (root README links resolve and every `projects/*` is mentioned or allowlisted), `check_doc_links.py` (rejects retired ADR references and missing inline repository paths in tracked Markdown), and `check_helm_deps.py` (vendored chart tarballs match their `file://` source and no chart pins a build-timestamped tag).

The posts manifest enumerates `git ls-files`, so `git add` a new post by name before `ci lint` or it will not see it.

(see: `bazel/sync/`, `bazel/tools/format/`, `bazel/tools/mandoline/check-publishers.sh`, `bazel/tools/git/check-commit-msg-ascii.sh`)

**Why.** One generator list run by both paths replaced two lists that drifted into "green locally, red in CI"; auto-committing drift on PR branches replaced a failing check because the fix is mechanical and the bot's commit is usually the head that merges. The two doc manifests left that list because a committed file embedding every doc's full text on one line per doc made any two doc-touching PRs conflict, and the bot's regen commits made branches diverge further (#6446); generating them in the build removes the conflict at the cost of a filegroup per doc-owning package and a coverage check. Guards live in the format stage rather than as bazel tests when they need the full checkout (an RBE sandbox cannot list `projects/*`), with the logic pinned by a test so the shell glue stays thin.

---

## 7. Hooks

Claude PreToolUse hooks (`bazel/tools/hooks/`, wired in `.claude/settings.json`, each with an `sh_test`). Blocking: `prefer-bb-remote.sh`, `check-ci-pipe-mask.sh`, `block-kubectl-mutate.sh` (kubectl write verbs, `--dry-run` and commands with a `KUBECONFIG=~/.kube/factory.yaml` prefix and no context, kubeconfig or server flag aside), and `pretooluse-write-edit.sh` (writes under the retired plans directory are refused; plans live in the HOME tracker). Advisory: `check-em-dash.sh`, `check-constant-change-test-grep.sh` (grep the tests before changing a numeric constant), and `check-adr-architecture-sync.sh` (editing a covered config or build tree reminds you that the domain's `ARCHITECTURE.md` is the source of truth).

Git hooks (`bazel/tools/git/`, installed by pre-commit): `protect-main.sh` refuses commits on main, `check-commit-msg-ascii.sh` is the commit-msg check, `post-rewrite-format.sh` runs selective lint after a rebase, and `pre-push-ci-test.sh` as above. `check-stale-pr.sh` lives in the same directory but is a Claude Bash hook registered in `.claude/settings.json`; it blocks pushes to a branch whose PR is closed or merged.

(see: `bazel/tools/hooks/`, `bazel/tools/git/`, `.claude/settings.json`)

**Why.** Hooks encode the invariants a reviewer would otherwise re-explain every session: `kubectl` is read-only, no local Bazel, no truncated gate output, no plans in the repo. Each blocking hook exists because the failure it prevents was observed and was silent; the advisory ones stay advisory where a false positive would block legitimate work. `validate-hooks-executable.sh` exists because a hook committed as mode 644 exits 126 on every call and nothing else notices. Claude hooks fire only for Claude, so a rule that must hold for every author (human, Codex, the factory's workers) lives in CI or a git hook, and a Claude hook is at most its fast-fail duplicate.

---

## 8. Semgrep

Nothing in this repo runs Semgrep. PR scanning is Semgrep Managed Scans, configured on the Semgrep side, with registry rules only; `.semgrepignore` at the root is the one file it reads from here. Some `# nosemgrep` markers target registry rules; those naming the removed custom rules are inert.

The repo used to carry its own layer: `semgrep_test` / `semgrep_target_test` / `semgrep_manifest_test` Bazel macros with a Gazelle language, about 93 custom rules under the former Semgrep rules directory, digest-pinned OCaml engines and Pro packs refreshed by a weekly workflow, and a Firecracker semgrep guest serving the monolith's semgrep-scan MCP tool and the public `/ember/semgrep` exhibit. All of it was removed in #4777. The `semgrep_scan_perf` and `demo_sg_savings` tables are retained in Postgres with no writer. The in-house OCaml ruleset whose one purpose was building that engine from source (ADR tooling/004) outlived it, running a native arm64 example shard on every PR that gated main's publish; it was removed in #6913 once #4777 had left it purposeless.

**Why.** The Bazel layer was built so scans would be hermetic and cached (ADR security/001), but its wrapper treated an engine that would not start as "wrong platform" and exited 0, so on the Linux runner every target passed without scanning. Repairing it meant republishing engine images, a fail-closed wrapper and triaging 35 targets of real findings, all to duplicate Managed Scans. The guest that also carried the custom rules was unused. Removing both trades rules that never gated anything for a smaller build graph, no weekly digest churn, and no false green.

---

## CI runner history

These measurements were recorded in `buildbuddy.yaml` before the shared-runner
extraction for #7455, at baseline `c7bdbb11bce5d6d10b131e0f948d9c3aa43a2b01`.
They explain earlier decisions; they are not measurements of today's runner.

- In the seven days through 2026-08-09, the separate Format check, Test and Push
  images actions each ran about 747 times, with cold rates of 20%, 56% and 62%.
  The comments attributed 99% of CI_RUNNER downloads to cold snapshot restores.
  Consolidating into `pr-checks` reused one workspace. #4824 recorded that action
  names partition snapshot keys even with identical images and resources; a
  separate deploy action had required a second main test run to seed snapshots.
- Invocation `e687c0c6` executed 75 of 21,988 actions; 68 were local apko actions,
  spanning 04:10:49 to 04:16:13 in an execution phase from 04:10:45 to 04:16:15.
  This supported eight runner CPUs for `no-remote-exec` image builds. Resource
  platform properties also affect snapshot keys. The shared local values and
  warning now live in `bazel/tools/ci/runner-resources.env`; YAML remains static and
  parity-tested, including the emitted local `bb remote` arguments.
- Unlimited history replaced deploy's manual unshallow fetch. Chart versions
  walk the commits since the last version change; a shallow graft can
  make that range empty. The recorded cold-fetch increase was about 152 MB
  (12 MB to 164 MB for 12,000 commits with `blob:none`). This was a historical
  cost estimate, not a current clone-size assertion.
- Main deploy `1e63fee7` reached the former one-hour limit after all 14 image
  push children succeeded, before chart publication and version writeback.
  The recorded wide-rebuild estimate was 10 minutes of tests, 55 minutes of
  image work and 15 minutes of publication/formatting. The shared two-hour
  ceiling avoids splitting stages into separate snapshot namespaces.
- The 120 GB reservation originated at `db9ea2ce0` in July 2026 for earlier
  action shapes. Between-stage `df` samples understate peak use inside builds;
  snapshot transfer cost follows stored contents, not reserved capacity.
  Through 2026-08-28, cold restores accounted for 2.7 TB of 4.5 TB over six
  days (61%), with 161 restores of 15 to 20 GB. A cold VM reported 38 GB used
  before steps. Candidate `76ac21dd` refuted #5397's download-cache hypothesis:
  runner HOME was `/home/buildbuddy/workspace/.home`, its Bazel cache was
  187 MB and `/var/lib/docker` was 4 KB; 19 GB was in the workspace.
- Candidate `9e29fc49` (#5401) measured 15 GB in `output-base/external`, 7.8 GB
  in `execroot/_main`, 6.8 GB in `sandbox/sandbox_stash`, and 30 GB in the
  workspace, unchanged between start and finish. The then-estimated benefit
  of removing the stash was 23% of workspace contents, about 100 GB/day.
  `--noreuse_sandbox_directories` stops new stash accumulation; the EXIT trap
  removes only the old stash, never active sandbox directories. Cleanup errors
  are deliberately non-fatal. `workspace_breakdown` remains diagnostic.
- On 2026-12-02 from 16:26Z to 20:51Z, a GitHub incident delayed webhooks
  ([status](https://stspg.io/1vhl5mtky7g3)). The pr-checks webhook runs of
  #9098 and #9106 started 4 to 44 minutes after their pushes. Semgrep and
  Polylane checks started in the same second, so GitHub sent the
  pull_request events late. GitHub said that it never processed some events.
  From 18:10Z to 18:23Z, runs failed `docker login ghcr.io` with `EOF`
  (`e12f41fc`, `ec74ffd3`, `afaab174`). `bazel/tools/ci/registry-login.sh`
  now retries the login 4 times over 110 seconds. The factory chart's
  `ciKick` CronJob starts pr-checks for a quiet PR head that has no run.
- From 2026-12-19 to 2026-12-23, `ci test` stopped before its first test. The
  Gazelle binary that `sync-all.sh` builds needs glibc 2.34, and `bb remote`
  uses Ubuntu 20.04 when it gets no `--container_image`. `pr-checks` ran on
  Ubuntu 24.04 and passed. BuildBuddy resolves the `ubuntu-24.04` alias for
  workflows only, so `runner-resources.env` holds the image. `ci test` also
  had no registry login, so its `//...` run stopped with HTTP 401 on an image
  of a private GHCR package. It now runs the logins of `pr-checks` (HOME-2500).
- Until 2026-12-23, `ci` passed without a test on a branch that GitHub had. The
  runner had one commit, so `git diff origin/main...HEAD` failed with "no merge
  base", and `affected-targets.sh` read that as no change. The fetch down to the
  merge base takes 0.5 s. It also replaces the fetch of `origin/main`, which
  added 233 MB to a new runner (HOME-2503).

The current shared interfaces preserve caller base resolution. Workflow stage 1
fetches once and freezes a merge-base SHA, then passes it to `ratchets.sh base
head` and `local-affected-test.sh resolved-base`. A positional affected-test base
disables ref fetching. Local `ci ratchet` and `ci test` each resolve the merge
base in the checkout. `ci test` sends it to the runner as a commit, with the same
affected-test script and its BuildBuddy patch cleanup. Explicit targets bypass
selection. Both guards and selectors fail closed. Reachability remains a separate
workflow stage. Hook-versus-CI duplication remains intentional for fast feedback.

## Decision history

The ADR files were removed on 2026-09-06 (#4667); `git log -- docs/decisions/`
has the full text.

| ADR | Decision | Status | Disposition |
|---|---|---|---|
| tooling/001 | Distribute developer tools as a multi-arch OCI image pulled by `crane export`; no local Bazel; all execution remote | Implemented. `bazel/helm/render.sh` and `bazel/helm/lint.sh` remain; the unused per-Application live diff was removed in #7081. `check-application-drift.sh` remains the operational drift check. #3915 (remaining image tools) and #3916 (live diff) completed; #3914 closed not planned because EmberVM guests superseded Claude agent pods from the tools image | deleted |
| tooling/002 | Copier template that scaffolds a new service | Draft, never executed (#3918) | deleted |
| tooling/003 | Generate the `homelab` CLI and Claude skills from the FastAPI OpenAPI spec | Deprecated; the `homelab` CLI was deleted with the hub (HOME-262) | deleted |
| tooling/004 | Scale the in-house OCaml ruleset rather than adopt obazl: ppx first, a locked opam universe, dune translation, per-arch native toolchains | Superseded; the ruleset was removed in #6913 after #4777 left it purposeless | deleted |
| tooling/005 | tOyCaml as the engine-shaped acceptance target | Superseded; removed with the ruleset in #6913 | deleted |
| tooling/006 | Data-driven arch registry; per-arch toolchain registration gated on a verified executor pool | Superseded; the arch registry and its arm64 toolchain went with the ruleset in #6913 | deleted |
| tooling/007 | A Gazelle extension generates first-party OCaml BUILD files | Superseded; nothing to generate once the ruleset was removed in #6913 | deleted |
| tooling/008 | One graph, native execution platforms (cloud arm64, self-hosted darwin) for CLI releases; no cross-compilation, QEMU or wasm | Accepted, partly executed; the native arm64 CI shard was removed with the OCaml ruleset in #6913, and the release work closed not planned (#3926, #3928, #3929) | deleted |
| tooling/009 | Per-package visibility and tags classify monolith packages; lint out central `gazelle:exclude` | Superseded 2026-09-14: the per-package migration and its follow-on ratchet closed not planned (#3930, #3931, #3932); the central-enumeration ratchet from PR #6030 remains the only control and grandfathers existing excludes | deleted |
| tooling/010 | Hermetic Bazel-native visual regression on an apko chromium image | Deprecated; the suite was removed 2026-08-09 | deleted |
| tooling/011 | Two Semgrep scan tiers: a warm single-file `mcp --pro` server for MCP and PR, and a scheduled interfile full scan on main | Superseded; the full-scan tier was removed with fc-invoke on 2026-07-28 and the EmberVM warm tier in #4777 | deleted |
| security/001 | Hermetic Semgrep via Bazel: vendored engines, direct `semgrep-core`, cached tests, Gazelle-generated targets | Superseded; the layer never scanned on the Linux runner and was removed in #4777 | deleted |
| security/002 | RL-finetune a 9B model to write Semgrep rules from CVE descriptions | Deprecated, nothing built | deleted |
