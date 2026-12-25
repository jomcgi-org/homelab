load("//bazel/tools/pytest:defs.bzl", "py_test")
load("//projects/shared/design-system/kit:blocks.bzl", "kit_block_test")

# The runbook server ships in a ConfigMap, not as a Bazel binary. Keep
# Gazelle from making runbooks/ a package, which would break the labels below.
# gazelle:exclude runbooks

# provision_viewer.py ships in a ConfigMap and runs in the Grafana bootstrap
# container; tests/bootstrap.sh exercises it.
# gazelle:exclude provision_viewer.py

exports_files([
    "kustomization.yaml",
    "runbooks-route.yaml",
    "runbooks/FactoryItsaplanOutage.json",
])

filegroup(
    name = "runbook_pages",
    srcs = glob(["runbooks/*.json"]),
    visibility = ["//projects/home-cluster/platform/prometheus/stack:__pkg__"],
)

py_test(
    name = "runbook_checks_test",
    srcs = ["runbook_checks_test.py"],
    data = glob(["runbooks/*.json"]) + [
        "runbooks/server.py",
        "//projects/home-cluster/platform/prometheus/resources:rules_and_fixtures",
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
    env = {"PROMTOOL": "$(rootpath @promtool_3_15_1_linux_amd64//:binary)"},
    shard_count = 4,
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "oauth_test",
    srcs = ["oauth_test.py"],
    data = [
        "grafana.ini",
        "grafana.yaml",
    ],
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "runbook_actions_test",
    srcs = ["runbook_actions_test.py"],
    data = glob(["runbooks/*.json"]) + [
        "runbooks/server.py",
        "runbooks/style.css",
    ],
)

py_test(
    name = "runbook_page_test",
    srcs = ["runbook_page_test.py"],
    data = glob(["runbooks/*.json"]) + [
        "kustomization.yaml",
        "runbooks/server.py",
        "runbooks/style.css",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# The style of the pages holds a block of the house kit. This test fails when
# the block differs from the sources of the kit.
kit_block_test(
    name = "runbook_style_block_test",
    src = "runbooks/style.css",
)

exports_files(
    ["network-policy.yaml"],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

# The image audit renders this directory with kustomize
# (//projects/home-cluster/platform/image-audit:platform_images_test).
filegroup(
    name = "audit_manifests",
    srcs = glob(
        ["**"],
        exclude = [
            "BUILD",
            "BUILD.bazel",
        ],
    ),
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

py_test(
    name = "substrate_dashboard_test",
    srcs = ["substrate_dashboard_test.py"],
    data = ["dashboards/factory-agents.json"],
)

py_test(
    name = "dashboards_test",
    srcs = ["dashboards_test.py"],
    data = glob(["dashboards/*.json"]) + [
        "datasources.yaml",
        "kustomization.yaml",
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
    env = {"PROMTOOL": "$(rootpath @promtool_3_15_1_linux_amd64//:binary)"},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# recommender_test finds the container whose request the weekly report covers.
exports_files(
    ["grafana.yaml"],
    visibility = ["//projects/capacity-forecast/chart:__pkg__"],
)
