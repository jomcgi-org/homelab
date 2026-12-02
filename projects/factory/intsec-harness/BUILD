load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":go_sdk.bzl", "go_sdk")

# The INTSEC audit harness (HOME-233), forked from
# anthropics/defending-code-reference-harness. See NOTICE.
# The package BUILD file owns every target, so gazelle skips the subdirectories.
# gazelle:exclude testdata
# gazelle:exclude tests
# gazelle:exclude intsec_harness
# gazelle:ignore

py_library(
    name = "intsec_harness",
    srcs = glob(["intsec_harness/*.py"]),
    imports = ["."],
    visibility = ["//visibility:public"],
)

go_sdk(
    name = "go_sdk",
    testonly = True,
)

py_test(
    name = "pipeline_test",
    size = "medium",
    srcs = ["tests/pipeline_test.py"],
    data = [
        ":go_sdk",
    ] + glob(["testdata/**"]),
    env = {
        "GO_BIN": "$(rootpath :go_sdk)",
    },
    deps = [
        ":intsec_harness",
        "@pip//pytest",
    ],
)

py_test(
    name = "audit_sh_test",
    srcs = ["tests/audit_sh_test.py"],
    data = ["audit.sh"],
    deps = ["@pip//pytest"],
)

py_test(
    name = "weekly_test",
    srcs = ["tests/weekly_test.py"],
    deps = [
        ":intsec_harness",
        "@pip//pytest",
    ],
)
