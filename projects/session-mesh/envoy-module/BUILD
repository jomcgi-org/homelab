# gazelle:ignore

load("@rules_go//go:def.bzl", "go_test")
load("@rules_rust//rust:defs.bzl", "rust_library", "rust_static_library", "rust_test")
load(":opt.bzl", "optimized")

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

exports_files([
    "Cargo.lock",
    "Cargo.toml",
    "clang_include/stddef.h",
    "experiment.yaml",
])

filegroup(
    name = "clang_include",
    srcs = glob(["clang_include/*.h"]),
    visibility = ["//visibility:public"],
)

# experiment.yaml gives these files to an experiment. The rest judges it.
MODULE_SRCS = [
    "src/control.rs",
    "src/fast_path.rs",
    "src/grant.rs",
    "src/headers.rs",
    "src/lib.rs",
    "src/protocol.rs",
    "src/state.rs",
]

filegroup(
    name = "module_srcs",
    srcs = MODULE_SRCS,
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
)

filegroup(
    name = "oracle_inputs",
    srcs = [
        "BUILD",
        "Cargo.lock",
        "Cargo.toml",
        "exports.map",
        "opt.bzl",
    ] + glob(
        [
            "*_test.go",
            "src/*.rs",
        ],
        exclude = MODULE_SRCS,
    ),
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
)

CORE_SRCS = [
    "src/control.rs",
    "src/core.rs",
    "src/fast_path.rs",
    "src/grant.rs",
    "src/headers.rs",
    "src/protocol.rs",
    "src/state.rs",
]

CORE_DEPS = [
    "@mesh_envoy_crates//:base64",
    "@mesh_envoy_crates//:ed25519-dalek",
    "@mesh_envoy_crates//:hmac",
    "@mesh_envoy_crates//:libc",
    "@mesh_envoy_crates//:serde",
    "@mesh_envoy_crates//:serde_json",
    "@mesh_envoy_crates//:sha2",
]

# Everything without the Envoy ABI, so a plain test binary links.
rust_library(
    name = "mesh_core",
    srcs = CORE_SRCS,
    crate_root = "src/core.rs",
    edition = "2021",
    target_compatible_with = LINUX_AMD64,
    deps = CORE_DEPS,
)

rust_test(
    name = "core_test",
    size = "small",
    testonly = False,  # evaluator:layer carries its list of tests
    srcs = CORE_SRCS + [
        "src/conformance_test.rs",
        "src/control_test.rs",
        "src/fast_path_test.rs",
        "src/state_test.rs",
        "src/test_util.rs",
    ],
    compile_data = ["//projects/session-mesh/control:test/support/fast_path_conformance.json"],
    crate_root = "src/core.rs",
    edition = "2021",
    # The random histories of state_test.rs are slow without it.
    rustc_flags = ["-Copt-level=2"],
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
    deps = CORE_DEPS,
)

# loom runs each interleaving of the registry instead of a sample of them.
rust_test(
    name = "state_loom_test",
    size = "small",
    testonly = False,  # evaluator:layer carries its list of tests
    srcs = [
        "src/state.rs",
        "src/state_loom_test.rs",
    ],
    crate_root = "src/state.rs",
    edition = "2021",
    rustc_flags = [
        "--cfg=loom",
        "-Copt-level=2",
    ],
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
    deps = ["@mesh_envoy_crates//:loom"],
)

# libmesh_envoy.so, for an image and for the tests.
optimized(
    name = "libmesh_envoy",
    src = ":mesh_envoy",
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/session-mesh:__subpackages__"],
)

# Build as a staticlib and link the final .so with the C driver + -static-libgcc
# so DT_NEEDED contains only glibc libraries shipped in envoyproxy/envoy:distroless
# (no libgcc_s.so.1 or libstdc++.so.6) while preserving panic=unwind for catch_unwind.
rust_static_library(
    name = "mesh_envoy_static",
    srcs = ["src/lib.rs"],
    crate_root = "src/lib.rs",
    edition = "2021",
    target_compatible_with = LINUX_AMD64,
    deps = [
        ":mesh_core",
        "@envoy_dynamic_modules_sdk//:sdk",
        "@mesh_envoy_crates//:serde",
        "@mesh_envoy_crates//:serde_json",
    ],
)

# Envoy resolves the ABI callbacks when it loads the library.
genrule(
    name = "mesh_envoy",
    srcs = [
        ":mesh_envoy_static",
        "exports.map",
    ],
    outs = ["libmesh_envoy.so"],
    cmd = "$(CC) -shared -o $@ " +
          "-Wl,--version-script=$(location exports.map) " +
          "-Wl,--gc-sections " +
          "-Wl,--whole-archive $(location :mesh_envoy_static) -Wl,--no-whole-archive " +
          "-static-libgcc -Wl,--as-needed -lm -lc",
    target_compatible_with = LINUX_AMD64,
    toolchains = ["@bazel_tools//tools/cpp:current_cc_toolchain"],
)

go_test(
    name = "envoy_test",
    size = "medium",
    testonly = False,  # evaluator:layer carries it
    srcs = [
        "bench_test.go",
        "control_test.go",
        "envoy_test.go",
        "fixture_test.go",
    ],
    # The measured numbers are in the log of a passing run too.
    args = ["-test.v"],
    data = [
        ":libmesh_envoy",
        "@envoy_proxy_test_bin//:binary",
    ],
    env = {
        "ENVOY_BINARY": "$(rootpath @envoy_proxy_test_bin//:binary)",
        "MESH_MODULE": "$(rootpath :libmesh_envoy)",
    },
    rundir = ".",
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/session-mesh/envoy-module/evaluator:__pkg__"],
    deps = [
        "@io_nhooyr_websocket//:websocket",
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//credentials/insecure",
        "@org_golang_google_grpc//metadata",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//types/known/wrapperspb",
    ],
)
