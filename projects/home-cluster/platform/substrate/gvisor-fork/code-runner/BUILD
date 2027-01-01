# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_library", "js_test")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@npm//:defs.bzl", "npm_link_all_packages")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

exports_files(["template.yaml.in"])

npm_link_all_packages(name = "node_modules")

js_library(
    name = "runtime",
    srcs = [
        "package.json",
        "sandbox.mjs",
        "server.mjs",
        "worker.mjs",
    ],
    deps = [
        ":node_modules/@cloudflare/codemode",
        ":node_modules/@modelcontextprotocol/sdk",
        ":node_modules/quickjs-emscripten",
    ],
)

js_binary(
    name = "server",
    data = [":runtime"],
    entry_point = "server.mjs",
)

js_binary(
    name = "test_run",
    testonly = True,
    data = [":runtime"],
    entry_point = "test_run.mjs",
    visibility = [
        "//projects/factory/run:__pkg__",
        "//projects/factory/tests/mcp-proxy:__pkg__",
    ],
)

js_test(
    name = "runner_test",
    data = [":runtime"],
    entry_point = "runner.test.mjs",
)

js_image_layer(
    name = "runner_layer",
    binary = ":server",
    root = "/app",
)

pkg_tar(
    name = "checkpoint_layer",
    srcs = ["start.sh"],
    package_dir = "/runner",
)

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@code_runner_lock//:contents",
    tars = [
        ":checkpoint_layer",
        ":runner_layer",
    ],
)

# The pushed image's digest, which ../conformance/code-runner-template.yaml and
# code-runner/provision pin and tests check.
filegroup(
    name = "image_digest",
    srcs = [":image.digest"],
    visibility = [
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision:__pkg__",
        "//projects/home-cluster/platform/substrate/resources:__pkg__",
    ],
)

genrule(
    name = "template",
    srcs = [
        "template.yaml.in",
        ":image.digest",
    ],
    outs = ["template.yaml"],
    cmd = """sed "s|IMAGE_REF|ghcr.io/jomcgi/homelab/projects/home-cluster/platform/substrate/gvisor-fork/code-runner@$$(cat $(location :image.digest))|" $(location template.yaml.in) > $@""",
)

build_test(
    name = "template_build_test",
    targets = [":conformance_job"],
)

genrule(
    name = "conformance_job",
    srcs = [
        ":template",
        "conformance.kustomization.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:conformance-job.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:conformance/conformance.py",
    ],
    outs = ["code-runner-conformance.yaml"],
    cmd = """
        d=$$(mktemp -d)
        trap 'rm -rf "$$d"' EXIT
        awk '/^---/{exit} {print}' $(location //projects/home-cluster/platform/substrate/gvisor-fork:conformance-job.yaml) | sed 's/^  name: gvisor-fork-conformance-.*/  name: code-runner-conformance/' > "$$d/job.yaml"
        cp $(location :template) "$$d/template.yaml"
        cp $(location //projects/home-cluster/platform/substrate/gvisor-fork:conformance/conformance.py) "$$d/conformance.py"
        cp $(location conformance.kustomization.yaml) "$$d/kustomization.yaml"
        $(location @multitool//tools/kustomize) build "$$d" > $@
    """,
    tools = ["@multitool//tools/kustomize"],
)
