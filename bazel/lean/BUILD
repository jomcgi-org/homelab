# gazelle:ignore
load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load(":defs.bzl", "lean_proof_test")

exports_files(
    [
        "Audit.lean",
        "defs.bzl",
        "repositories.bzl",
        "lean_check.sh",
        "lean_check.py",
    ],
    visibility = ["//visibility:public"],
)

bzl_library(
    name = "repositories",
    srcs = ["repositories.bzl"],
    visibility = ["//visibility:public"],
    deps = ["@bazel_tools//tools/build_defs/repo:http.bzl"],
)

bzl_library(
    name = "defs",
    srcs = ["defs.bzl"],
    visibility = ["//visibility:public"],
    deps = [
        "@bazel_skylib//lib:shell",
        "@rules_shell//shell:rules_bzl",
    ],
)

lean_proof_test(
    name = "valid_test",
    srcs = ["Valid.lean"],
    expect = "pass",
    root_module = "Valid",
    theorems = ["identityProof"],
    type_lock = "valid-type.json",
)

lean_proof_test(
    name = "sorry_test",
    srcs = [
        "Sorry.lean",
        "Valid.lean",
    ],
    expect = "fail",
    root_module = "Valid",
    theorems = ["identityProof"],
)

lean_proof_test(
    name = "axiom_test",
    srcs = ["Axiom.lean"],
    expect = "fail",
    root_module = "Axiom",
    theorems = ["unsupported"],
)

lean_proof_test(
    name = "skip_kernel_tc_test",
    srcs = ["SkipKernelTC.lean"],
    expect = "fail",
    root_module = "SkipKernelTC",
    theorems = ["forged"],
)

lean_proof_test(
    name = "shadow_print_axioms_test",
    srcs = ["ShadowPrintAxioms.lean"],
    expect = "fail",
    root_module = "ShadowPrintAxioms",
    theorems = ["shadowed"],
)

lean_proof_test(
    name = "native_decide_test",
    srcs = ["NativeDecide.lean"],
    expect = "fail",
    root_module = "NativeDecide",
    theorems = ["nativeProof"],
)

lean_proof_test(
    name = "missing_theorem_test",
    srcs = ["Valid.lean"],
    expect = "fail",
    root_module = "Valid",
    theorems = ["missing"],
)

lean_proof_test(
    name = "weakened_statement_test",
    srcs = ["Weakened.lean"],
    expect = "fail",
    root_module = "Weakened",
    theorems = ["identityProof"],
    type_lock = "valid-type.json",
)
