# gazelle:ignore

load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")
load("@rules_rust//rust:defs.bzl", "rust_binary", "rust_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//projects/factory/intsec-harness:go_sdk.bzl", "go_sdk")
load("//projects/factory/v2/seeds/evaluator:oracle.bzl", "oracle_layer")
load(":audit.bzl", "mutation_audit_test")

exports_files(["layer_test.sh"])

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

rust_binary(
    name = "mutator",
    srcs = ["mutator.rs"],
    edition = "2021",
    visibility = ["//visibility:public"],
    deps = [
        "@mutation_audit_crates//:serde_json",
        "@mutation_audit_crates//:tree-sitter",
        "@mutation_audit_crates//:tree-sitter-go",
        "@mutation_audit_crates//:tree-sitter-rust",
    ],
)

rust_test(
    name = "mutator_test",
    crate = ":mutator",
)

go_library(
    name = "mutation-audit_lib",
    srcs = [
        "contract.go",
        "gate.go",
        "main.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/mutation-audit",
    deps = [
        "//projects/factory/v2/evaluation",
        "@in_gopkg_yaml_v3//:yaml_v3",
    ],
)

go_binary(
    name = "mutation-audit",
    args = ["--mutator=$(rootpath :mutator)"],
    data = [":mutator"],
    embed = [":mutation-audit_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "audit_test",
    srcs = ["audit_test.go"],
    embed = [":mutation-audit_lib"],
)

go_sdk(
    name = "sdk",
    testonly = True,
)

sh_test(
    name = "go_fixture_test",
    size = "medium",
    srcs = ["go_fixture_test.sh"],
    args = [
        "$(rootpath :mutation-audit)",
        "$(rootpath :mutator)",
        "$(rootpath :sdk)",
    ],
    data = [
        ":mutation-audit",
        ":mutator",
        ":sdk",
    ],
    target_compatible_with = LINUX_AMD64,
)

oracle_layer(
    name = "fixture_layer",
    testonly = True,
    core = [],
    directory = "fixture",
    files = {"testdata/gate": "gate"},
    target_compatible_with = LINUX_AMD64,
)

mutation_audit_test(
    name = "rust_fixture_test",
    srcs = ["testdata/less.rs"],
    contract = "testdata/rust.yaml",
    layer = ":fixture_layer",
)
