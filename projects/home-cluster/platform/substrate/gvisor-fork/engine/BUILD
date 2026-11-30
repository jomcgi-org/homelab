# gazelle:ignore
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The image build is not a Bazel build: build.sh runs in the "Substrate fork
# engine image" workflow (apko and Bazel images push on merge, and this image
# must publish only when asked). This test covers what needs no Docker.
py_test(
    name = "engine_test",
    srcs = ["engine_test.py"],
    data = glob(
        ["*"],
        exclude = [
            "BUILD",
            "engine_test.py",
        ],
    ),
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# The sources the Pro engine image (../engine-pro) builds from and tests with:
# the server, the pins and the client scripts are shared, not copied.
filegroup(
    name = "shared_sources",
    srcs = [
        "edge.py",
        "forksrv-net.c",
        "forksrv-shim.c",
        "pins.env",
        "smoke.py",
        "targets.json",
        "uname.c",
    ],
    visibility = ["//projects/home-cluster/platform/substrate/gvisor-fork/engine-pro:__pkg__"],
)
