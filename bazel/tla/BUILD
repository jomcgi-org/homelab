load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")

# TLC model checker for the factory TLA+ specs. See repositories.bzl for why a
# prebuilt jar and a vendored JRE are used, and defs.bzl for the test macro.
exports_files(
    [
        "defs.bzl",
        "everystate.sh",
        "tlc.sh",
    ],
    visibility = ["//visibility:public"],
)

bzl_library(
    name = "repositories",
    srcs = ["repositories.bzl"],
    visibility = ["//visibility:public"],
    deps = ["@bazel_tools//tools/build_defs/repo:http.bzl"],
)

# Driver verdict test (#4050): runs tlc.sh against a fake java so a TLC run that
# exits 0 with states left on the queue, or runs out of memory, reads as
# INCOMPLETE, never PASS. No JRE or jar needed.
sh_test(
    name = "tlc_test",
    size = "small",
    srcs = ["tlc_test.sh"],
    args = ["$(rootpath :tlc.sh)"],
    data = [":tlc.sh"],
)

bzl_library(
    name = "defs",
    srcs = ["defs.bzl"],
    visibility = ["//visibility:public"],
    # keep: Gazelle mis-resolves @rules_shell//shell:sh_test.bzl
    deps = ["@rules_shell//shell:rules_bzl"],  # keep
)
