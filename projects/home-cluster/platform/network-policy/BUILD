load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":consumer_dns_inputs.bzl", "CONSUMER_DNS_INPUTS")

# The preflight runs directly from a checkout. Exercise that same script in runfiles.
# gazelle:exclude dns_preflight.py

# gazelle:exclude consumer_dns_inventory.py
# gazelle:resolve py consumer_dns_inventory //projects/home-cluster/platform/network-policy:consumer_dns_inventory_lib
py_library(
    name = "consumer_dns_inventory_lib",
    srcs = [
        "consumer_dns_inventory.py",
        "dns_preflight.py",
    ],
    imports = ["."],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
    deps = ["@pip//pyyaml"],
)

# CI runs this guard from the checkout. Gazelle does not generate it.
# keep
py_venv_binary(
    name = "consumer_dns_inventory",
    srcs = ["consumer_dns_inventory.py"],
    main = "consumer_dns_inventory.py",
    deps = [
        ":consumer_dns_inventory_lib",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "dns_preflight_test",
    srcs = ["dns_preflight_test.py"],
    data = [
        "dns_preflight.py",
        "resources/baseline.yaml",
    ],
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "consumer_dns_test",
    srcs = ["consumer_dns_test.py"],
    args = ["$(rootpath consumer_dns_test.py)"],
    data = [
        "dns_preflight.py",
        "resources/baseline.yaml",
        "@multitool//tools/helm",
    ] + CONSUMER_DNS_INPUTS,
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "//projects/home-cluster/platform/network-policy:consumer_dns_inventory_lib",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

exports_files(
    ["resources/argocd.yaml"],
    visibility = [
        "//projects/home-cluster/platform/external-secrets/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

exports_files(
    [
        "resources/kube-system.yaml",
        "resources/onepassword.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

exports_files(
    ["dns_preflight.py"],
    visibility = ["//projects/shared/helm/factory-library:__pkg__"],
)

filegroup(
    name = "factory_render_inputs",
    srcs = [
        "application.yaml",
        "kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

exports_files(
    ["resources/baseline.yaml"],
    visibility = ["//projects/home-cluster/platform/substrate/resources:__pkg__"],
)

py_test(
    name = "baseline_policy_test",
    srcs = ["baseline_policy_test.py"],
    data = [
        "application.yaml",
        ":policy_resources",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "policy_resources",
    srcs = glob(["resources/**"]),
    visibility = ["//projects/factory/chart:__pkg__"],
)

bzl_library(
    name = "consumer_dns_inputs",
    srcs = ["consumer_dns_inputs.bzl"],
    visibility = ["//visibility:public"],
)
