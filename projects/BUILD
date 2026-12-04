load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["home-cluster/README.md"],
    visibility = ["//projects/home-cluster/platform/prometheus/stack:__pkg__"],
)

exports_files(
    ["home-cluster/platform/kube-access/check-session-access.sh"],
    visibility = ["//projects/home-cluster/platform/kube-access/resources:__pkg__"],
)

exports_files(
    [
        "home-cluster/platform/cloudnative-pg/deploy/values.yaml",
        "home-cluster/platform/cloudnative-pg/values.yaml",
        "home-cluster/platform/cloudnative-pg/resources/upstream/crds.yaml",
        "home-cluster/platform/cloudnative-pg/resources/upstream/operator.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__"],
)

# The preflight parser test reads the real catalogues.
exports_files(
    [
        "factory/INVARIANTS.yaml",
        "factory/kagent-postgres/INVARIANTS.yaml",
        "factory/reviewer/INVARIANTS.yaml",
        "home-cluster/INVARIANTS.yaml",
        "home-cluster/platform/INVARIANTS.yaml",
    ],
    visibility = ["//projects/factory/preflight:__pkg__"],
)

py_library(
    name = "projects",
    srcs = ["__init__.py"],
    visibility = ["//:__subpackages__"],
)

# //bazel/helm/content_rules:coverage_test reads the factory cluster's
# Applications from this kustomization.
filegroup(
    name = "factory_kustomization",
    srcs = ["home-cluster/platform/kustomization.yaml"],
    visibility = ["//bazel/helm/content_rules:__pkg__"],
)

# The factory deployment test follows the root Applications and platform tree.
filegroup(
    name = "factory_renovate_enrollment_manifests",
    srcs = [
        "home-cluster/factory-root-application.yaml",
        "home-cluster/kustomization.yaml",
        "home-cluster/platform/kustomization.yaml",
        "home-cluster/root/root-application.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/renovate/chart:__pkg__"],
)

sh_test(
    name = "substrate_ca_rotation_test",
    srcs = ["home-cluster/rehearse-substrate-ca.sh"],
    args = ["$(rootpath @jq_toolchains//:resolved_toolchain)"],
    data = ["@jq_toolchains//:resolved_toolchain"],
)

exports_files(
    [
        "home-cluster/platform/cert-manager/resources/network-policy.yaml",
        "home-cluster/platform/cloudnative-pg/resources/network-policy.yaml",
        "home-cluster/platform/kargo/resources/network-policy.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

exports_files(
    [
        "home-cluster/platform/authentik/application.yaml",
        "home-cluster/platform/cert-manager/application.yaml",
        "home-cluster/platform/edge/application.yaml",
        "home-cluster/platform/kargo/application.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
)

exports_files(
    ["home-cluster/bootstrap-gitops.sh"],
    visibility = ["//projects/home-cluster/platform/cilium:__pkg__"],
)

exports_files(
    ["home-assistant/application.yaml"],
    visibility = ["//projects/home-assistant/resources:__pkg__"],
)

py_test(
    name = "child_applications_test",
    srcs = ["child_applications_test.py"],
    data = [
        "factory/buckets/application.yaml",
        "factory/buckets/kustomization.yaml",
        "factory/kagent-postgres/application.yaml",
        "factory/kagent-postgres/application-kagent.yaml",
        "factory/kagent-postgres/kustomization.yaml",
        "home-assistant/application.yaml",
        "home-assistant/kustomization.yaml",
        "home-cluster/kustomization.yaml",
        "home-cluster/platform/apps-project.yaml",
        "home-cluster/platform/authentik/application.yaml",
        "home-cluster/platform/authentik/kustomization.yaml",
        "home-cluster/platform/cert-manager/application.yaml",
        "home-cluster/platform/cert-manager/kustomization.yaml",
        "home-cluster/platform/cfgate/application.yaml",
        "home-cluster/platform/cfgate/kustomization.yaml",
        "home-cluster/platform/cloudnative-pg/application.yaml",
        "home-cluster/platform/cloudnative-pg/kustomization.yaml",
        "home-cluster/platform/edge-admission/application.yaml",
        "home-cluster/platform/edge-admission/kustomization.yaml",
        "home-cluster/platform/edge-tunnel/application.yaml",
        "home-cluster/platform/edge-tunnel/kustomization.yaml",
        "home-cluster/platform/edge/application.yaml",
        "home-cluster/platform/edge/kustomization.yaml",
        "home-cluster/platform/factory-edge/application.yaml",
        "home-cluster/platform/factory-edge/kustomization.yaml",
        "home-cluster/platform/garage/application.yaml",
        "home-cluster/platform/garage/kustomization.yaml",
        "home-cluster/platform/grafana/application.yaml",
        "home-cluster/platform/grafana/kustomization.yaml",
        "home-cluster/platform/kargo/application.yaml",
        "home-cluster/platform/kargo/kustomization.yaml",
        "home-cluster/platform/kube-access/application.yaml",
        "home-cluster/platform/kube-access/kustomization.yaml",
        "home-cluster/platform/kube-system-defaults/application.yaml",
        "home-cluster/platform/kube-system-defaults/kustomization.yaml",
        "home-cluster/platform/kustomization.yaml",
        "home-cluster/platform/prometheus/kustomization.yaml",
        "home-cluster/platform/runtimeclasses/application.yaml",
        "home-cluster/platform/runtimeclasses/kustomization.yaml",
        "home-cluster/platform/substrate/kustomization.yaml",
        "home-cluster/platform/t3/application.yaml",
        "home-cluster/platform/t3/kustomization.yaml",
        "//projects/capacity-forecast/deploy:factory_render_inputs",
        "//projects/factory-landing/deploy:factory_render_inputs",
        "//projects/factory-public/deploy:factory_render_inputs",
        "//projects/factory-storyboard/deploy:factory_render_inputs",
        "//projects/factory/db:factory_render_inputs",
        "//projects/factory/deploy:factory_render_inputs",
        "//projects/grimoire/data:factory_render_inputs",
        "//projects/hikes/deploy:factory_render_inputs",
        "//projects/hindsight:factory_render_inputs",
        "//projects/hindsight-discord:factory_render_inputs",
        "//projects/home-cluster/platform/argocd:factory_render_inputs",
        "//projects/home-cluster/platform/barman-cloud:factory_render_inputs",
        "//projects/home-cluster/platform/cilium:factory_render_inputs",
        "//projects/home-cluster/platform/external-secrets:factory_render_inputs",
        "//projects/home-cluster/platform/network-policy:factory_render_inputs",
        "//projects/home-cluster/platform/onepassword:factory_render_inputs",
        "//projects/home-cluster/platform/otel-collector:factory_render_inputs",
        "//projects/home-cluster/platform/pod-host-access:factory_render_inputs",
        "//projects/home-cluster/platform/priority:factory_render_inputs",
        "//projects/home-cluster/platform/prometheus-adapter:factory_render_inputs",
        "//projects/home-cluster/platform/prometheus/resources/alert-relay/deploy:factory_render_inputs",
        "//projects/home-cluster/platform/renovate:factory_render_inputs",
        "//projects/home-cluster/platform/substrate/egress-scan/deploy:factory_render_inputs",
        "//projects/jomcgi-site/deploy:factory_render_inputs",
        "//projects/scotland-connector/deploy:factory_render_inputs",
        "//projects/stars-forecast/deploy:factory_render_inputs",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = ["@pip//pyyaml"],
)

# The reviewer's arbiter test classifies the real catalogue rows
# (//projects/factory/reviewer/review:review_test).
filegroup(
    name = "invariant_catalogues",
    srcs = [
        "factory/INVARIANTS.yaml",
        "home-cluster/INVARIANTS.yaml",
        "home-cluster/platform/INVARIANTS.yaml",
    ],
    visibility = ["//projects/factory/reviewer/review:__pkg__"],
)

filegroup(
    name = "cnpg_resources",
    srcs = glob(["home-cluster/platform/cloudnative-pg/resources/**/*.yaml"]),
    visibility = ["//projects/home-cluster/platform/priority:__pkg__"],
)

py_test(
    name = "vendored_crds_test",
    srcs = ["vendored_crds_test.py"],
    args = ["$(rootpath vendored_crds_test.py)"],
    data = glob(["home-cluster/platform/cloudnative-pg/resources/**/*.yaml"]) + [
        "cloudnative-pg.inventory",
        "external-secrets.inventory",
        "//projects/home-cluster/platform/external-secrets:vendored_resources",
        "//projects/home-cluster/platform/external-secrets/chart",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

exports_files(
    ["home-cluster/platform/apps-project.yaml"],
    visibility = ["//bazel/helm/content_rules:__pkg__"],
)
