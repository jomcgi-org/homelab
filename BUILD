"""Targets in the repository root"""

# We prefer BUILD instead of BUILD.bazel
# gazelle:build_file_name BUILD
load("@bazel_skylib//rules:write_file.bzl", "write_file")
load("@gazelle//:def.bzl", "gazelle", "gazelle_binary")
load("@npm//:defs.bzl", "npm_link_all_packages")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
# Python gazelle config moved to //bazel/tools/python to avoid eager-fetching all pip packages during CI analysis

npm_link_all_packages(name = "node_modules")

# gazelle:prefix github.com/jomcgi/homelab
# How gazelle labels deps that live in EXTERNAL Go repos. Under bzlmod the
# go_deps extension generates targets with the "import" convention (the target
# is named for the Go package, so the label is @repo//pkg/authn, and
# @repo//pkg/v1:pkg where the package name differs from the directory). Gazelle
# still defaults this to the legacy "go_default_library", so without this
# directive every `ci regen` rewrites all external Go deps to
# @repo//pkg/authn:go_default_library. Those targets do not exist, and the tree
# then fails ANALYSIS rather than anything obvious: the first Go target that
# depends on one aborts the build before a single test runs. The repo's own Go
# targets already match the default, so only the external convention is set.
# gazelle:go_naming_convention_external import
# bazel_gazelle is brought in under the repo name `gazelle`, and its targets use
# the import convention. Gazelle's resolver does not know either fact about
# itself, so without these it rewrites this repo's gazelle plugin to
# @bazel_gazelle//config:go_default_library and friends, which do not exist.
# gazelle:resolve go github.com/bazelbuild/bazel-gazelle/config @gazelle//config
# gazelle:resolve go github.com/bazelbuild/bazel-gazelle/label @gazelle//label
# gazelle:resolve go github.com/bazelbuild/bazel-gazelle/language @gazelle//language
# gazelle:resolve go github.com/bazelbuild/bazel-gazelle/repo @gazelle//repo
# gazelle:resolve go github.com/bazelbuild/bazel-gazelle/resolve @gazelle//resolve
# gazelle:resolve go github.com/bazelbuild/bazel-gazelle/rule @gazelle//rule
# The mesh protos keep the import path of their public module.
# gazelle:resolve go github.com/jomcgi-org/ate-mesh/proto/mesh/v1 //projects/session-mesh/proto/mesh/v1:meshv1
# gazelle:exclude .claude
# Explicit-only agent procedures + helper scripts (not py packages; imports are
# runtime paths Gazelle cannot resolve).
# gazelle:exclude docs/runbooks
# gazelle:exclude docs/posts/figures
# Standalone kind test scripts and vendored Helm subchart (not Bazel packages).
# gazelle:exclude projects/home-cluster/platform/edge/tests/oidc
# gazelle:exclude projects/home-cluster/platform/onepassword/chart/charts
# Static filegroup subpackage (testdata/BUILD); prevent -r=false gazelle from
# emitting an empty glob(["testdata/**"]) in ephemeral projects/factory/v2/worker/BUILD.
# gazelle:exclude projects/factory/v2/worker/testdata

# Custom gazelle binary with ArgoCD extensions
gazelle_binary(
    name = "gazelle_binary",
    languages = [
        "//bazel/helm/gazelle",
        "@bazel_skylib_gazelle_plugin//bzl",
        "@gazelle//language/go",
        "@gazelle//language/proto",
    ],
    visibility = [
        "//bazel/sync:__pkg__",
        "//bazel/tools/image:__pkg__",
    ],
)

gazelle(
    name = "gazelle",
    env = {
        "ENABLE_LANGUAGES": ",".join([
            "argocd",
            "bzl",
            "proto",
            "go",
        ]),
    },
    gazelle = ":gazelle_binary",
    visibility = ["//bazel/tools/format:__pkg__"],
)

exports_files(
    [
        "pyproject.toml",
        "uv.lock",
    ],
    visibility = ["//:__subpackages__"],
)

exports_files(
    ["buildbuddy.yaml"],
    visibility = ["//bazel/tools/ci:__pkg__"],
)

# preview_test checks that git ignores the local preview's output.
exports_files(
    [".gitignore"],
    visibility = ["//projects/jomcgi-site/preview:__pkg__"],
)

sh_test(
    name = "stpa_validator_test",
    srcs = ["docs/agents/stpa_validator_test.sh"],
    args = [
        "$(rootpath @jq_toolchains//:resolved_toolchain)",
        "$(rootpath docs/agents/stpa.md)",
    ],
    data = [
        "docs/agents/stpa.md",
        "@jq_toolchains//:resolved_toolchain",
    ],
)

sh_test(
    name = "bootstrap_test",
    srcs = ["bootstrap_test.sh"],
    data = [
        ".tools-version",
        "bootstrap.sh",
    ],
)

# The schema and factory harness toolchain guards read MODULE.bazel.
exports_files(
    ["MODULE.bazel"],
    visibility = [
        "//bazel/helm:__pkg__",
        "//projects/factory/harness/claude:__pkg__",
        "//projects/factory/harness/codex:__pkg__",
    ],
)

# Two tests read the download options of CI.
exports_files(
    ["bazel/remote.bazelrc"],
    visibility = [
        "//bazel/tools/ci:__pkg__",
        "//bazel/tools/py_binary:__pkg__",
    ],
)

# The test of the seeds' Go module proxy compares its layers with go.mod, and the
# oracle of egress-scan takes the versions of its compiled packages from it.
exports_files(
    ["go.mod"],
    visibility = [
        "//projects/factory/harness/claude:__pkg__",
        "//projects/home-cluster/platform/substrate/egress-scan/evaluator:__pkg__",
    ],
)

# The guard tests of the Pro engine image workflow read this file (they used to
# skip under Bazel, which had no .github in the runfiles).
exports_files(
    [".github/workflows/substrate-fork-engine-pro.yml"],
    visibility = ["//projects/home-cluster/platform/substrate/gvisor-fork/engine-pro:__pkg__"],
)

# CI, both human gate tests and the CI attester's test read the required PR
# workflow.
exports_files(
    [".github/workflows/pr-checks.yml"],
    visibility = [
        "//bazel/tools/ci:__pkg__",
        "//projects/factory/reviewer/review:__pkg__",
        "//projects/factory/v2/ci-attester/attester:__pkg__",
        "//projects/factory/v2/worker/roles:__pkg__",
    ],
)

# The preflight parser test reads the real catalogues and their template.
exports_files(
    [
        "INVARIANTS.yaml",
        "docs/templates/INVARIANTS.yaml",
    ],
    visibility = ["//projects/factory/preflight:__pkg__"],
)

# The design system test compares the colour tables of the guide with the tokens.
exports_files(
    ["docs/visuals.md"],
    visibility = ["//projects/shared/design-system:__pkg__"],
)

# The paths of the documents. The test of the /homelab page fails when a document
# that the page names as a source is gone.
write_file(
    name = "document_paths",
    out = "document-paths.txt",
    content = glob([
        "*.md",
        "docs/**/*.md",
    ]) + [""],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

exports_files(
    ["renovate.json"],
    visibility = ["//projects/home-cluster/platform/renovate/chart:__pkg__"],
)

# Don't walk into virtualenvs when looking for sources.
# gazelle:exclude **/*.venv

exports_files(
    [
        "docs/templates/ARCHITECTURE.md",
        "docs/templates/bundles.yaml",
    ],
    visibility = [
        "//bazel/tools/ci:__pkg__",
        "//bazel/tools/format/document_bundles:__pkg__",
    ],
)

exports_files(
    ["README.md"],
    visibility = [
        "//bazel/tools/format/readme_structure:__pkg__",
        "//projects/factory/chart:__pkg__",
    ],
)
