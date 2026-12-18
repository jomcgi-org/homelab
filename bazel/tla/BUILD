# Hand-managed Python targets (same convention as bazel/helm/content_rules).
# gazelle:exclude drift.py
# gazelle:exclude drift_test.py
# gazelle:exclude lint_spec.py
# gazelle:exclude lint_spec_test.py
# gazelle:exclude manifest.py
# gazelle:exclude testdata

load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# TLC model checker for the factory TLA+ specs. See repositories.bzl for why a
# prebuilt jar and a vendored JRE are used, and defs.bzl for the test macro.
exports_files(
    [
        "defs.bzl",
        "drift.bzl",
        "everystate.sh",
        "lint.bzl",
        "lint_spec_test.sh",
        "repositories.bzl",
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

bzl_library(
    name = "lint",
    srcs = ["lint.bzl"],
    visibility = ["//visibility:public"],
    deps = [
        ":defs",
        "@rules_shell//shell:rules_bzl",  # keep
    ],
)

# Spec linter (lint_spec.py) and the tla-manifest.toml parser (manifest.py).
# tla_spec_lint_test (lint.bzl) runs the binary. Both files use only the
# standard library.
py_library(
    name = "lint_spec_lib",
    srcs = [
        "lint_spec.py",
        "manifest.py",
    ],
    imports = ["."],
    visibility = ["//visibility:public"],
)

py_venv_binary(
    name = "lint_spec",
    srcs = ["lint_spec.py"],  # keep
    main = "lint_spec.py",
    visibility = ["//visibility:public"],
    deps = [":lint_spec_lib"],  # keep
)

py_test(
    name = "lint_spec_test",
    srcs = ["lint_spec_test.py"],
    data = glob(["testdata/**"]) + [
        "//bazel/tla/packs",
        "//bazel/tla/packs/selftest:lint_inputs",
        "//projects/factory/connector/specs:lint_inputs",
    ],
    deps = [
        ":lint_spec_lib",
        "@pip//pytest",
    ],
)

bzl_library(
    name = "drift_bzl",
    visibility = ["//visibility:public"],
    deps = ["@rules_shell//shell:rules_bzl"],  # keep
)

# Drift check between a manifest's lock and the anchored code (drift.py).
# tla_drift_test (drift.bzl) runs the binary. To write the locks again:
#   bazel run //bazel/tla:drift -- lock
py_library(
    name = "drift_lib",
    srcs = ["drift.py"],
    imports = ["."],
    visibility = ["//visibility:public"],
    deps = [":lint_spec_lib"],
)

py_venv_binary(
    name = "drift",
    srcs = ["drift.py"],  # keep
    main = "drift.py",
    visibility = ["//visibility:public"],
    deps = [":lint_spec_lib"],  # keep
)

py_test(
    name = "drift_test",
    srcs = ["drift_test.py"],
    data = glob(["testdata/**"]),
    deps = [
        ":drift_lib",
        "@pip//pytest",
    ],
)

# The fixture's own lock, checked by the macro in both modes.
tla_drift_test(
    name = "testdata_drift_test",
    srcs = glob(["testdata/anchors/*"]),
    lock = "testdata/tla-manifest.lock.json",
    manifest = "testdata/tla-manifest.toml",
)

tla_drift_test(
    name = "testdata_drift_observe_test",
    srcs = glob(["testdata/anchors/*"]),
    lock = "testdata/tla-manifest.lock.json",
    manifest = "testdata/tla-manifest.toml",
    observe = True,
)
