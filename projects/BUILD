load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")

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
    ["home-assistant/application.yaml"],
    visibility = ["//projects/home-assistant/resources:__pkg__"],
)
