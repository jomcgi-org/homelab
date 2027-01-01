load("@aspect_rules_js//js:defs.bzl", "js_library", "js_test")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load("//bazel/tools/oci:py3_image.bzl", "py3_image")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Hand-maintained snapshot contract, fixtures and their conformance test.
# gazelle:ignore

# rules_js copies cross-package sources through their owning js_library.
js_library(
    name = "web_schema",
    srcs = glob(["schema/**"]),
    visibility = [
        "//projects/jomcgi-site/data:__pkg__",
        "//projects/jomcgi-site/web:__pkg__",
    ],
)

js_library(
    name = "web_fixtures",
    srcs = glob(["fixtures/**/*.json"]),
    visibility = [
        "//projects/jomcgi-site/check:__pkg__",
        "//projects/jomcgi-site/web:__pkg__",
    ],
)

filegroup(
    name = "schema",
    srcs = glob(["schema/**"]),
    visibility = ["//projects/factory-storyboard:__subpackages__"],
)

filegroup(
    name = "fixtures",
    srcs = glob(["fixtures/**/*.json"]),
    visibility = ["//projects/factory-storyboard:__subpackages__"],
)

py_test(
    name = "schema_test",
    srcs = ["schema_test.py"],
    data = [
        ":fixtures",
        ":schema",
    ],
    deps = [
        "@pip//jsonschema",
        "@pip//pytest",
    ],
)

js_test(
    name = "rehash_test",
    data = ["fixtures/rehash.mjs"],
    entry_point = "fixtures/rehash.test.mjs",
)

js_test(
    name = "verify_rollout_test",
    data = [
        "verify-rollout.mjs",
        ":web_fixtures",
        ":web_schema",
    ],
    entry_point = "verify-rollout.test.mjs",
)

py_test(
    name = "publisher_test",
    srcs = [
        "github_source.py",
        "public_schema.py",
        "publisher.py",
        "publisher_test.py",
        "t3_usage_source.py",
        "usage_stats.py",
        "withdrawal.py",
    ],
    data = [
        ":fixtures",
        ":schema",
        "//projects/factory-storyboard/publishrule:cases.json",
        "//projects/factory-storyboard/publishrule:rule.json",
        "@gitleaks_linux_amd64//:gitleaks",
    ],
    env = {"GITLEAKS_BIN": "$(rootpath @gitleaks_linux_amd64//:gitleaks)"},
    deps = ["@pip//pytest"],
)

py_test(
    name = "withdrawal_test",
    srcs = [
        "github_source.py",
        "public_schema.py",
        "publisher.py",
        "t3_usage_source.py",
        "usage_stats.py",
        "withdrawal.py",
        "withdrawal_test.py",
    ],
    data = [
        ":fixtures",
        ":schema",
        "//projects/factory-storyboard/publishrule:rule.json",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "public_schema_test",
    srcs = [
        "public_schema.py",
        "public_schema_test.py",
    ],
    data = [
        "check_cases.json",
        ":fixtures",
        ":schema",
    ],
    deps = [
        "@pip//jsonschema",
        "@pip//pytest",
    ],
)

# The reader of the pages gives the same verdicts as public_schema.py.
js_test(
    name = "check_cases_test",
    data = [
        "check_cases.json",
        ":web_fixtures",
        ":web_schema",
    ],
    entry_point = "check-cases.test.mjs",
)

py_test(
    name = "brief_test",
    srcs = [
        "brief.py",
        "brief_test.py",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "delivery_stats_test",
    srcs = [
        "delivery_stats.py",
        "delivery_stats_test.py",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "usage_stats_test",
    srcs = [
        "github_source.py",
        "public_schema.py",
        "publisher.py",
        "t3_usage_source.py",
        "usage_stats.py",
        "usage_stats_test.py",
    ],
    data = [
        ":schema",
        "//projects/factory-storyboard/publishrule:rule.json",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "connector_source_test",
    srcs = [
        "connector_source.py",
        "connector_source_test.py",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "experiments_source_test",
    srcs = [
        "experiments_source.py",
        "experiments_source_test.py",
        "github_source.py",
        "public_schema.py",
        "publisher.py",
    ],
    data = [
        ":schema",
        "//projects/factory-storyboard/publishrule:rule.json",
        "@gitleaks_linux_amd64//:gitleaks",
    ],
    env = {"GITLEAKS_BIN": "$(rootpath @gitleaks_linux_amd64//:gitleaks)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "github_source_test",
    srcs = [
        "github_source.py",
        "github_source_test.py",
    ],
    deps = [
        "@pip//botocore",
        "@pip//pytest",
    ],
)

py_test(
    name = "t3_usage_source_test",
    srcs = [
        "t3_usage_source.py",
        "t3_usage_source_test.py",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "t3_usage_ingest_test",
    srcs = [
        "t3_usage_ingest.py",
        "t3_usage_ingest_test.py",
        "t3_usage_source.py",
    ],
    deps = ["@pip//pytest"],
)

# A person runs upload_t3_usage.py from a checkout with the system Python.
py_test(
    name = "upload_t3_usage_test",
    srcs = [
        "t3_usage_ingest.py",
        "t3_usage_source.py",
        "upload_t3_usage.py",
        "upload_t3_usage_test.py",
    ],
    data = ["//projects/factory-storyboard/chart:values.yaml"],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_venv_binary(
    name = "runtime",
    srcs = [
        "brief.py",
        "connector_source.py",
        "delivery_stats.py",
        "experiments_source.py",
        "github_source.py",
        "narrative.py",
        "public_schema.py",
        "publisher.py",
        "runtime.py",
        "t3_usage_ingest.py",
        "t3_usage_source.py",
        "usage_stats.py",
        "withdrawal.py",
    ],
    data = [
        "schema/v1/experiments.schema.json",
        "schema/v1/snapshot.schema.json",
        "//projects/factory-storyboard/publishrule:rule.json",
    ],
    imports = ["."],
    main = "runtime.py",
    deps = [
        "@pip//boto3",
        "@pip//botocore",
        "@pip//psycopg",
        "@pip//psycopg_binary",
        "@pip//pyyaml",
    ],
)

pkg_tar(
    name = "scanner",
    srcs = ["@gitleaks_linux_amd64//:gitleaks"],
    mode = "0755",
    package_dir = "/usr/local/bin",
)

py3_image(
    name = "image",
    binary = ":runtime",
    env = {
        "PYTHONPATH": "/projects/factory-storyboard/runtime.runfiles/_main/projects/factory-storyboard",
        "PATH": "/usr/local/bin:/usr/bin:/bin",
    },
    tars = [":scanner"],
)

py_test(
    name = "runtime_test",
    srcs = [
        "brief.py",
        "connector_source.py",
        "delivery_stats.py",
        "experiments_source.py",
        "github_source.py",
        "narrative.py",
        "public_schema.py",
        "publisher.py",
        "runtime.py",
        "runtime_test.py",
        "t3_usage_ingest.py",
        "t3_usage_source.py",
        "usage_stats.py",
        "withdrawal.py",
    ],
    data = [
        ":fixtures",
        ":schema",
        "//projects/factory-storyboard/publishrule:rule.json",
    ],
    deps = [
        "@pip//botocore",
        "@pip//jsonschema",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# The preflight parser test compares its reader with PyYAML on this file.
exports_files(
    ["INVARIANTS.yaml"],
    visibility = ["//projects/factory/preflight:__pkg__"],
)
