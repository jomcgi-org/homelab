load("//bazel/tools/pytest:defs.bzl", "py_test")

exports_files(
    ["cloudflared-pdb.yaml"],
    visibility = ["//projects/home-cluster/platform/edge/chart:__pkg__"],
)

exports_files(
    ["kustomization.yaml"],
    visibility = ["//projects/home-cluster/platform/edge-admission/admission:__pkg__"],
)

# The image audit and the edge admission test render this directory with
# kustomize (//projects/home-cluster/platform/image-audit:platform_images_test).
filegroup(
    name = "audit_manifests",
    srcs = glob(
        ["**"],
        exclude = [
            "BUILD",
            "BUILD.bazel",
        ],
    ),
    visibility = [
        "//projects/home-cluster/platform/edge-admission/admission:__pkg__",
        "//projects/home-cluster/platform/image-audit:__pkg__",
    ],
)

py_test(
    name = "factory_edge_test",
    srcs = ["factory_edge_test.py"],
    data = glob(["*.yaml"]),
    deps = ["@pip//pyyaml"],
)
