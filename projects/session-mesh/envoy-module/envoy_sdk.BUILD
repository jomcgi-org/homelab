# BUILD file of @envoy_dynamic_modules_sdk: the Rust SDK of Envoy, with its own
# build.rs. The upstream BUILD needs the whole Envoy workspace.

load("@rules_rust//cargo:defs.bzl", "cargo_build_script")
load("@rules_rust//rust:defs.bzl", "rust_library")

cargo_build_script(
    name = "build_script",
    srcs = ["sdk/rust/build.rs"],
    build_script_env = {
        "LIBCLANG_PATH": "$(location @libclang_linux_amd64//:libclang.so)",
        # build.rs adds the directory of this file with -isystem.
        "ENVOY_SYSROOT_AMD64_ANCHOR": "$(location @@//projects/session-mesh/envoy-module:clang_include/stddef.h)",
    },
    # build.rs reads abi/abi.h below the package directory.
    data = [
        "abi/abi.h",
        "@@//projects/session-mesh/envoy-module:clang_include",
        "@@//projects/session-mesh/envoy-module:clang_include/stddef.h",
        "@libclang_linux_amd64//:libclang.so",
    ],
    edition = "2021",
    deps = ["@mesh_envoy_crates//:bindgen"],
)

rust_library(
    name = "sdk",
    srcs = glob(
        ["sdk/rust/src/**/*.rs"],
        exclude = ["sdk/rust/src/lib_test.rs"],
    ),
    crate_name = "envoy_proxy_dynamic_modules_rust_sdk",
    crate_root = "sdk/rust/src/lib.rs",
    edition = "2021",
    # The SDK denies warnings, and a newer rustc can add one.
    rustc_flags = ["--cap-lints=allow"],
    visibility = ["//visibility:public"],
    deps = [
        ":build_script",
        "@mesh_envoy_crates//:smallvec",
    ],
)
