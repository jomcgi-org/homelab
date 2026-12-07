load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["INVARIANTS.yaml"],
    visibility = [
        "//projects:__pkg__",
        "//projects/factory/preflight:__pkg__",
    ],
)

exports_files(
    [
        "buckets/application.yaml",
        "buckets/kustomization.yaml",
    ],
    visibility = ["//projects:__pkg__"],
)

exports_files(
    ["ARCHITECTURE.md"],
    visibility = ["//projects/home-cluster/platform/garage/resources:__pkg__"],
)

py_test(
    name = "architecture_links_test",
    srcs = ["architecture_links_test.py"],
    data = [
        "ARCHITECTURE.md",
        "design-findings.md",
        "github-receiver/webhook-delivery.md",
        "//bazel/tools/format/document_bundles:exemptions.txt",
        "//projects/factory-landing:front-page.md",
        "//projects/factory/reviewer:merge-authority.md",
    ],
    deps = ["@pip//pytest"],
)
