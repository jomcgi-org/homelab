# rules_helm

Bazel rules and macros for building, testing, publishing, and validating Helm
charts and ArgoCD applications.

These rules back the repo's GitOps pipeline (see the root `AGENTS.md`): charts
are packaged as OCI artifacts in CI, image tags are pinned at build time, and
main releases a chart under a new version when its content changes.
Nothing here installs to a cluster; ArgoCD pulls the published chart and syncs.

## Public API

Everything is loaded from a single facade, `//bazel/helm:defs.bzl`. The other
`.bzl` files are implementation details, do not load them directly.

```python
load("//bazel/helm:defs.bzl", "helm_chart", "argocd_app", "helm_images_values",
     "helm_template_test", "helm_lint_test")
```

| Symbol                 | Kind  | Source       | Use                                                                                     |
| ---------------------- | ----- | ------------ | --------------------------------------------------------------------------------------- |
| `helm_chart`           | macro | `chart.bzl`  | Declare a chart dir: filegroup, lint test, build-time image pinning, OCI package + push |
| `argocd_app`           | macro | `app.bzl`    | Declare a deploy overlay: template test, pre-rendered manifests                         |
| `helm_images_values`   | rule  | `images.bzl` | Generate a values fragment (`repository` + `tag`) from `OciImageInfo` providers         |
| `helm_template_test`   | macro | `test.bzl`   | Assert a chart renders cleanly under a values hierarchy                                 |
| `helm_lint_test`       | macro | `test.bzl`   | `helm lint --strict` a chart                                                            |

## How it fits the pipeline

```mermaid
flowchart TB
    subgraph "projects/<svc>/chart/  (build + publish)"
        HC["helm_chart()"]
        IMG["helm_images_values<br/>(OciImageInfo to values.yaml)"]
        PKG["helm_package (.tgz)"]
        PUSH["helm_push to OCI"]
        HC --> IMG --> PKG --> PUSH
    end
    subgraph "projects/<svc>/deploy/  (validate)"
        AA["argocd_app()"]
        TT["helm_template_test"]
        RM["render_manifests (manual)"]
        AA --> TT
        AA --> RM
    end
    OCI[("ghcr.io/jomcgi/<br/>homelab/charts")]
    PUSH --> OCI
    OCI -->|"targetRevision (chart version)"| ARGO[ArgoCD sync]
```

The two macros mirror the repo's directory split: `helm_chart` lives in
`chart/` and owns building/publishing; `argocd_app` lives in `deploy/` and owns
CI validation. The deployed `application.yaml` sources the chart from OCI by
version, the `argocd_app` target only renders the _local_ chart for tests.

## `helm_chart`

Declares a chart directory. Creates a `chart` filegroup, an optional
`helm lint` test, and (with `publish = True`) `<name>.package` / `<name>.push`
targets that package the chart as a `.tgz` and push it to the OCI registry.

```python
# projects/trips/chart/BUILD
helm_chart(
    name = "chart",
    images = {"image": "//projects/trips/image:image.info"},
    lint = False,
    publish = True,
    visibility = ["//visibility:public"],
)
```

Gazelle gives generated chart filegroups public visibility. Deploy packages,
same-package applications and repository-wide validation can consume them
without scanning Application manifests or depending on a directory layout.
This controls Bazel target access only; it does not publish a chart.

`images` maps a dotted Helm values path to a label exposing `OciImageInfo`
(the `{name}.info` target produced by `go_image` / `apko_image` / `py3_image`).
At build time the resolved `repository` + `tag` are deep-merged into the chart's
`values.yaml` via `yq` inside `helm_package`. This is why you never hand-pin
`@sha256:` digests in values files: the pinning is automatic and rebuild-fresh.

`publish` also injects `org.opencontainers.image.url` into `Chart.yaml` so GHCR
deep-links to the chart's source directory rather than the monorepo root. On
main, the push releases the chart under a new version when its content changed
([architecture](../ARCHITECTURE.md), section 4).

## `argocd_app`

Declares an ArgoCD overlay. Always emits a `template_test`, plus a pre-rendered
`render_manifests` target unless `generate_manifests = False`.

When a package already declares its own `helm_admissibility_render` targets,
set `# gazelle:argocd_generate_manifests false` in its BUILD file. Gazelle
still generates the Application's template test, while the hand-written
renders retain their names, output paths and values-file inputs. Context
Forge uses this for `render_manifests` and `render_manifests_gke`.

```python
# projects/my_app/deploy/BUILD
argocd_app(
    name = "my_app",
    chart = "projects/my_app/chart",
    chart_files = "//projects/my_app/chart:chart",
    namespace = "my_app",
    release_name = "my_app",
    values_files = [
        "//projects/my_app/chart:values.yaml",
        "values.yaml",
    ],
)
```

| Arg                  | Default | Purpose                                           |
| -------------------- | ------- | ------------------------------------------------- |
| `generate_manifests` | `True`  | Emit `render_manifests` genrule (tagged `manual`) |
| `target_suffix`     | `""`    | Suffix for template and manifest targets in the same package |
| `content_rules`      | `False` | Also check the render with the factory-cluster content rules |
| `content_rules_exceptions` | `{}` | `"Kind/namespace/name"` to the reason it may leave the release namespace |

### Content rules

Every application chart on the factory cluster sets `content_rules = True`
(HOME-350). Its `template_test` then pipes the render through
`content_rules/content_rules.py`, which fails on:

- an image without a digest;
- an object outside the release namespace, or a kind outside the namespaced registry, CRDs included;
- `hostNetwork`, `hostPID`, `hostIPC`, a `hostPath` volume or a privileged container;
- a `NodePort` or `LoadBalancer` Service, or `externalIPs`;
- a Role that reads every Secret, creates workloads, writes RBAC, grants `bind`, `escalate` or `impersonate`, or uses a wildcard;
- a container below the factory library defaults.

Library-owned objects pass by shape: a Garage claim ConfigMap with its label,
and an admission policy that matches only the release namespace. Anything
else outside the namespace needs an entry in `content_rules_exceptions`; an
entry that matches nothing fails. `content_rules:coverage_test` fails when
`projects/home-cluster/platform/kustomization.yaml` deploys an application that
is not in its list.

Most `argocd_app` targets are generated by the Gazelle extension below. Hand
write them only when you need attributes Gazelle does not author.

## Gazelle extension (`gazelle/`)

A Go Gazelle language (`argocd`) that auto-generates `argocd_app` targets from
ArgoCD `Application` manifests in `deploy/` directories. Recognized directives:

| Directive                             | Effect                                      |
| ------------------------------------- | ------------------------------------------- |
| `# gazelle:argocd disabled`           | Skip this directory (hand-maintained BUILD) |
| `# gazelle:argocd_enabled`            | Toggle generation                           |
| `# gazelle:argocd_generate_manifests` | Toggle the `render_manifests` genrule       |

## Standalone render and lint

Run `./bootstrap.sh` once, then use `direnv allow` or add
`${XDG_CACHE_HOME:-$HOME/.cache}/homelab-tools-v2/usr/bin` to `PATH`. The extracted
tools image supplies the pinned `helm` binary. These entry points do not need a
local Bazel installation and do not replace the Bazel-backed CI targets.

Render one service by its path below `projects/`, or pass a chart directory:

```bash
./bazel/helm/render.sh trips \
  --release trips \
  --namespace trips
```

The default output is `<chart>/manifests/all.yaml`, an ignored preview file. A
nested service path is also accepted. Use
`--output -` for stdout, or `--output PATH` for another repository-local file.
Run `./bazel/helm/render.sh --help` for all options. A missing chart, values
file, Helm executable, or failed render is an error. A failed render does not
replace a previous output file.

Lint every chart containing a file changed from the merge base with `main`:

```bash
./bazel/helm/lint.sh
./bazel/helm/lint.sh --base origin/main
```

The command includes committed, staged, unstaged, deleted, and untracked paths,
filters out paths outside a chart, and runs `helm lint --strict` once per chart.
Set `CI_BASE_REF` to change the default base. Missing tools, an invalid base,
and Helm lint errors return nonzero.

## Tests

`helm_template_test` and `helm_lint_test` are `sh_test`-backed and cached by
Bazel on input hashes. Run remotely in BuildBuddy CI (see
`docs/agents/reference.md`). Template tests retain the ordered values-file hierarchy;
lint tests run Helm's strict validation.

## Scripts

| Script                                            | Role                                                                          |
| ------------------------------------------------- | ----------------------------------------------------------------------------- |
| `chart-version.sh`                                | Version number of a release, from the commits after the current version       |
| `push.sh.tpl`                                     | Template for the `helm_push` runner (`{{HELM}}`, `{{CHART_TGZ}}`, ...)        |
| `helm-template-test.sh`                           | `helm template` under the full values hierarchy; fails on render errors       |
| `render.sh`                                       | Standalone single-service render using the extracted Helm tool                |
| `lint.sh`                                         | Standalone strict lint for charts changed from a Git base                      |
| `ci-diff-manifests.sh`                            | PR comment: dyff of manifests rendered from the merge base and the PR, including apps of charts published from this repo |
| `render-manifests.sh`                             | Pre-render manifests for inspection                                           |
| `chart-admissibility-completeness-test.sh` | Check deploy values files for admissibility test coverage |
| `chart-admissibility-completeness_test.sh` | Regression tests for chart admissibility completeness |
| `chart-admissibility-test.sh` | Validate rendered resources against Kubernetes and CRD schemas |
| `chart-version_test.sh` | Regression tests for chart version |
| `crd-schemas.py` | Extract kubeconform schemas from CRDs |
| `lint-inputs_test.sh` | Regression tests for lint inputs |
| `lint_test.sh` | Regression tests for lint |
| `mirror-chart.py` | Mirror a pinned upstream chart to `ghcr.io/jomcgi/homelab/upstream-charts` (see below) |
| `mirror_chart_test.py` | Regression tests for the mirror, against a fake registry |
| `publication-receipt.sh` | Summarize verified chart publication records |
| `published-version.sh` | Version, source commit and content digest that main records for a chart |
| `push_test.sh` | Regression tests for a release: push and write-back, in each order of two runs |
| `release-digest.py` | Digest of what a release deploys; main releases a chart when it changes |
| `release_digest_test.py` | Regression tests for the release digest |
| `render_test.sh` | Regression tests for render |
| `testlib.sh` | Shared shell test helpers |
| `verify-published-images.sh` | Verify image pins in published charts |
| `verify-published-images_test.sh` | Regression tests for verify published images |
| `write-back-versions.sh` | Update chart and Application versions after publication |
| `write-back-versions_test.sh` | Regression tests for write back versions |

## Upstream chart mirror

A `chart-mirror.json` lock pins an upstream chart archive by sha256 and names
the OCI manifest digest we publish for it. `mirror-chart.py` builds that
manifest itself, so the digest depends only on the archive (`helm push`
stamps the file's ctime). CI runs it with every lock under `projects/`:

```mermaid
flowchart LR
    PR["PR or queue: check<br/>(--source when a lock changes)"] --> GHCR
    MAIN["main: push<br/>(only when the tag is absent)"] --> GHCR
    UP["upstream .tgz<br/>sha256 in lock"] --> PR
    UP --> MAIN
    GHCR[("ghcr.io/jomcgi/homelab/<br/>upstream-charts/&lt;chart&gt;:&lt;version&gt;")] -->|tag must serve the locked digest| ARGO[Argo CD]
```

To mirror a new version, set `source`, `sha256` and `version`, and keep any
well-formed `digest` (`sha256:` and 64 hex digits). Run
`python3 bazel/helm/mirror-chart.py digest <lock>`: it prints the new digest,
then exits 1 because the lock still holds the old one. Copy the printed digest
into the lock and run it again to get exit 0. A changed upstream archive fails the sha256 check; a GHCR tag
that serves other bytes fails every CI run.

## Conventions

- Load only from `//bazel/helm:defs.bzl`.
- The Helm binary is the vendored `@multitool//tools/helm`; rules never assume a
  system `helm`.
- A PR never touches `Chart.yaml` `version:` or `deploy/application.yaml`
  `targetRevision:`; `main`'s publish computes the next version, pushes the OCI
  chart and writes both lines back as `chart-version-bot`.
