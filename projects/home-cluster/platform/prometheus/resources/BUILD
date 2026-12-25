load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# health_exporter.py and cloudflare_exporter.py ship in ConfigMaps, not as
# Bazel binaries. The factory-public chart test checks its copy of
# cloudflare_exporter.py against this one.
# gazelle:exclude health_exporter.py
# gazelle:exclude ate_exporter.py
# gazelle:exclude cloudflare_exporter.py
# gazelle:exclude drive_exporter.py

exports_files(["cloudflare_exporter.py"])

exports_files(
    ["rules/factory/factory-connector.yml"],
    visibility = ["//projects/factory/connector/cmd/connector:__pkg__"],
)

exports_files(
    ["scrape-ingress.yaml"],
    visibility = ["//projects/factory/chart:__pkg__"],
)

# The alert rules' unit tests. rules/ has one rule file for each group, with
# its promtool tests beside it: <group>_test.yml (1 min rule grid) and, for
# some, <group>_30s_test.yml (the production 30 s grid). The globs take a new
# file with no edit here. pr-checks runs the test when any of its inputs
# changes (bazel/tools/ci/affected-targets.sh).
sh_test(
    name = "rules_test",
    srcs = ["rules_test.sh"],
    args = [
        "$(rootpath @promtool_3_15_1_linux_amd64//:binary)",
        package_name() + "/rules",
    ],
    data = glob(["rules/**/*.yml"]) + [
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
    shard_count = 4,
)

py_test(
    name = "health_exporter_test",
    srcs = ["health_exporter_test.py"],
    data = [
        "health_exporter.py",
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
    env = {"PROMTOOL": "$(rootpath @promtool_3_15_1_linux_amd64//:binary)"},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "cloudflare_exporter_test",
    srcs = ["cloudflare_exporter_test.py"],
    data = [
        "cloudflare_exporter.py",
        "@promtool_3_15_1_linux_amd64//:binary",
    ],
    env = {"PROMTOOL": "$(rootpath @promtool_3_15_1_linux_amd64//:binary)"},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "ate_exporter_test",
    srcs = ["ate_exporter_test.py"],
    data = ["ate_exporter.py"],
)

py_test(
    name = "drive_exporter_test",
    srcs = ["drive_exporter_test.py"],
    data = ["drive_exporter.py"],
    deps = ["@pip//pytest"],
)

# The API server proxy rule on 9090 admits node host processes too; it is
# safe only while Prometheus has no write endpoint.
py_test(
    name = "read_only_surface_test",
    srcs = ["read_only_surface_test.py"],
    data = [
        "alertmanager.yaml",
        "ate-exporter.yaml",
        "cloudflare-exporter.yaml",
        "drive-exporter.yaml",
        "health-exporter.yaml",
        "kube-state-metrics.yaml",
        "kustomization.yaml",
        "network-policy.yaml",
        "prometheus.yaml",
        "pushgateway.yaml",
        "scrape-ingress.yaml",
    ],
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "kube_state_metrics_test",
    srcs = ["kube_state_metrics_test.py"],
    data = [
        "kube-state-metrics.yaml",
        "kube-state-metrics-argocd.yaml",
        "rules/home-cluster/certificates.yml",
        "rules/home-cluster/cfgate.yml",
        "rules/home-cluster/onepassword.yml",
    ],
    deps = ["@pip//pyyaml"],
)

filegroup(
    name = "kustomize_base",
    srcs = glob(
        [
            "*.yaml",
            "*.yml",
            "rules/**/*.yml",
            "rules/*/kustomization.yaml",
        ],
        exclude = ["rules/**/*_test.yml"],
    ) + [
        "ate_exporter.py",
        "cloudflare_exporter.py",
        "drive_exporter.py",
        "health_exporter.py",
    ],
    visibility = [
        "//projects/home-cluster/platform/priority:__pkg__",
        "//projects/home-cluster/platform/prometheus/stack:__pkg__",
    ],
)

exports_files(
    ["network-policy.yaml"],
    visibility = [
        "//projects/factory/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

# The runbook page test replays the promtool fixtures.
filegroup(
    name = "rules_and_fixtures",
    srcs = glob(["rules/**/*.yml"]),
    visibility = ["//projects/home-cluster/platform/grafana/resources:__pkg__"],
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

# recommender_test finds the container whose request the weekly report covers.
exports_files(
    [
        "kube-state-metrics.yaml",
        "prometheus.yaml",
    ],
    visibility = ["//projects/capacity-forecast/chart:__pkg__"],
)
