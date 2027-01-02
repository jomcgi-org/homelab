load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["files/discovery_candidate.py"],
    visibility = ["//projects/factory/push-guard:__pkg__"],
)

exports_files(
    ["files/push-discovery.json"],
    visibility = ["//projects/home-cluster/platform/substrate/resources:__pkg__"],
)

exports_files(
    ["files/semgrep_sync.py"],
    visibility = ["//projects/factory/chart/specs:__pkg__"],
)

# files/ holds scripts the chart mounts from ConfigMaps; they are not Bazel
# targets, and a BUILD file there would take them out of :chart.
# gazelle:exclude files

py_library(
    name = "render_helper",
    srcs = ["render_helper.py"],
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],
)

filegroup(
    name = "deferred_adapter",
    srcs = [
        "files/itsaplan/client.ts",
        "files/itsaplan/deferred.ts",
        "files/itsaplan/factory.ts",
        "files/itsaplan/reader.ts",
        "files/itsaplan/revoke_keys.sql",
        "files/itsaplan/transaction.ts",
    ],
    visibility = ["//projects/factory:__subpackages__"],
)

py_test(
    name = "deferred_test",
    srcs = ["deferred_test.py"],
    data = [
        "deferred.test.mjs",
        "files/itsaplan/deferred.ts",
        "files/itsaplan/transaction.ts",
        "@nodejs_linux_amd64//:node_bin",
    ],
    env = {"NODE_BIN": "$(rootpath @nodejs_linux_amd64//:node_bin)"},
    deps = ["@pip//pytest"],
)

helm_chart(
    name = "chart",
    homelab_values = "//projects/factory/deploy:deploy_values",
    images = {
        "broker.image": "//projects/factory/broker/image:image.info",
        "factoryRun.image": "//projects/factory/run/image:image.info",
        "githubReceiver.image": "//projects/factory/github-receiver/image:image.info",
        "itsaplan.webImage": "//projects/factory/itsaplan-web:image.info",
        "observe.image": "//projects/factory/connector/image:image.info",
        "v2.artifacts.image": "//projects/factory/v2/artifacts/image:image.info",
        "v2.ciAttester.image": "//projects/factory/v2/ci-attester/image:image.info",
        "v2.seeds.claudeImage": "//projects/factory/v2/seeds/claude:image.info",
        "v2.seeds.codexImage": "//projects/factory/v2/seeds/codex:image.info",
        "v2.seeds.evaluatorImage": "//projects/factory/v2/seeds/evaluator:image.info",
        "v2.seeds.replayEvaluatorImage": "//projects/factory/v2/seeds/replay-evaluator:image.info",
        "v2.temporal.image": "//projects/factory/v2/temporal-server/image:image.info",
        "v2.worker.image": "//projects/factory/v2/worker/image:image.info",
    },
    lint = True,
    publish = True,
    visibility = [
        "//projects/factory:__subpackages__",  # keep
        "//visibility:public",
    ],
)

# Feed the integration test the actual ConfigMap and container settings.
genrule(
    name = "mcp_proxy_manifest",
    testonly = True,
    srcs = [
        ":chart",
        "//projects/factory/deploy:deploy_values",
    ],
    outs = ["mcp-proxy-rendered.yaml"],
    cmd = """
        $(location @multitool//tools/helm) template factory projects/factory/chart -n factory \
            -f $(location //projects/factory/deploy:deploy_values) \
            --set clusterDomain=example.test --set substrate.actorJwtIssuer=https://issuer.example.test \
            --set mcpProxy.enabled=true --set mcpProxy.routeFactoryRun=true \
            --show-only templates/mcp-proxy.yaml > $@
    """,
    tools = ["@multitool//tools/helm"],
    visibility = ["//projects/factory/tests/mcp-proxy:__pkg__"],
)

# The collector's worker log boundary test renders the package. The chart
# sources would add this directory's tests to that pytest run.
alias(
    name = "collector_test_chart",
    testonly = True,
    actual = "//projects/factory/tests/chart_package:test_package",
    visibility = ["//projects/home-cluster/platform/otel-collector/chart:__pkg__"],
)

alias(
    name = "collector_release_chart",
    actual = ":chart.package",
    visibility = ["//projects/home-cluster/platform/otel-collector/chart:__pkg__"],
)

# Kept here, not generated from deploy/application.yaml, because gazelle
# resets chart visibility otherwise.
argocd_app(
    name = "factory",
    chart = "projects/factory/chart",
    chart_files = ":chart",
    generate_manifests = False,
    namespace = "factory",
    release_name = "factory",
    tags = [
        "helm",
        "template",
    ],
    values_files = ["//projects/factory/deploy:deploy_values"],
)

py_test(
    name = "package_test",
    srcs = ["package_test.py"],
    args = ["$(rootpath package_test.py)"],
    data = [
        ":chart",
        "//projects/factory/deploy:application.yaml",
        "//projects/factory/deploy:deploy_values",
        "//projects/factory/tests/chart_package:test_package",
        "@multitool//tools/helm",
    ],
    env = {
        "APPLICATION": "$(rootpath //projects/factory/deploy:application.yaml)",
        "CHART_PACKAGE": "$(rootpath //projects/factory/tests/chart_package:test_package)",
        "CHART_PACKAGE_FIXTURE": "1",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Exercises the same packaged-values and render assertions against the real
# :chart.package archive (with built image digests). Tagged manual so PR
# affected-targets queries never pull factory image builds; executed explicitly
# before the publish on main (buildbuddy.yaml).
py_test(
    name = "release_package_test",
    srcs = ["package_test.py"],
    args = ["$(rootpath package_test.py)"],
    data = [
        ":chart",
        ":chart.package",
        "//projects/factory/deploy:application.yaml",
        "//projects/factory/deploy:deploy_values",
        "@multitool//tools/helm",
    ],
    env = {
        "APPLICATION": "$(rootpath //projects/factory/deploy:application.yaml)",
        "CHART_PACKAGE": "$(rootpath :chart.package)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    tags = ["manual"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "chart_test",
    srcs = ["chart_test.py"],
    data = [
        "Chart.yaml",
        "values.schema.json",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/external-secrets:checks/allowed.yaml",
        "//projects/home-cluster/platform/substrate/resources:atenet-egress-config.yaml",
        "//projects/home-cluster/platform/substrate/resources:network-policy.yaml",
        "@multitool//tools/helm",
    ] + glob([
        "files/**",
        "templates/**",
    ]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "SUBSTRATE_EGRESS_CONFIG": "$(rootpath //projects/home-cluster/platform/substrate/resources:atenet-egress-config.yaml)",
        "SUBSTRATE_NETWORK_POLICY": "$(rootpath //projects/home-cluster/platform/substrate/resources:network-policy.yaml)",
    },
    deps = [
        ":render_helper",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "itsaplan_test",
    srcs = ["itsaplan_test.py"],
    data = [
        "Chart.yaml",
        "values.schema.json",
        "values.yaml",
        "//projects/factory/deploy:application.yaml",
        "//projects/factory/deploy:deploy_values",
        "@multitool//tools/helm",
    ] + glob([
        "files/**",
        "templates/**",
    ]),
    env = {
        "APPLICATION": "$(rootpath //projects/factory/deploy:application.yaml)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        ":render_helper",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "secret_init_test",
    srcs = ["secret_init_test.py"],
    data = ["files/itsaplan/secret_init.py"],
    env = {
        "SECRET_INIT": "$(rootpath files/itsaplan/secret_init.py)",
    },
    deps = ["@pip//pytest"],
)

py_test(
    name = "bootstrap_test",
    srcs = ["bootstrap_test.py"],
    data = ["files/itsaplan/bootstrap.py"],
    env = {
        "BOOTSTRAP": "$(rootpath files/itsaplan/bootstrap.py)",
    },
    deps = ["@pip//pytest"],
)

# No template mounts semgrep_sync.py. The script, its tests and
# //projects/factory/chart/specs are the contract for the v2 port (HOME-2507).
py_library(
    name = "semgrep_sync_world",
    testonly = True,
    srcs = ["semgrep_sync_world.py"],
    data = ["files/semgrep_sync.py"],
)

py_test(
    name = "semgrep_sync_test",
    srcs = ["semgrep_sync_test.py"],
    data = ["files/semgrep_sync.py"],
    env = {"SYNC_SCRIPT": "$(rootpath files/semgrep_sync.py)"},
    deps = [
        ":semgrep_sync_world",
        "@pip//pytest",
    ],
)

py_test(
    name = "semgrep_sync_replay_test",
    srcs = ["semgrep_sync_replay_test.py"],
    data = [
        "files/semgrep_sync.py",
        "//projects/factory/chart/specs:model_inputs",
    ],
    env = {"SYNC_SCRIPT": "$(rootpath files/semgrep_sync.py)"},
    deps = [
        ":semgrep_sync_world",
        "@pip//pytest",
    ],
)

py_test(
    name = "binding_credentials_test",
    srcs = ["binding_credentials_test.py"],
    data = [
        "Chart.yaml",
        "values.schema.json",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
        "@multitool//tools/helm",
    ] + glob([
        "files/**",
        "templates/**",
    ]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        ":render_helper",
        "@pip//pytest",
    ],
)

py_test(
    name = "broker_admission_test",
    srcs = ["broker_admission_test.py"],
    data = [
        "Chart.yaml",
        "values.schema.json",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
        "@multitool//tools/helm",
    ] + glob([
        "files/**",
        "templates/**",
    ]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        ":render_helper",
        "@pip//pytest",
    ],
)

py_test(
    name = "broker_ingress_test",
    srcs = ["broker_ingress_test.py"],
    data = [
        "Chart.yaml",
        "values.schema.json",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/network-policy:policy_resources",
        "//projects/home-cluster/platform/prometheus/stack:kustomize_inputs",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
    ] + glob([
        "files/**",
        "templates/**",
    ]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        ":render_helper",
        "@pip//pytest",
    ],
)

py_test(
    name = "v2_test",
    srcs = ["v2_test.py"],
    data = [
        "Chart.yaml",
        "values.schema.json",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
        "@multitool//tools/helm",
    ] + glob([
        "files/**",
        "templates/**",
    ]),
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        ":render_helper",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
