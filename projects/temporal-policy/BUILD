load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_rust//rust:defs.bzl", "rust_binary", "rust_test")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

exports_files([
    "Cargo.lock",
    "Cargo.toml",
])

rust_binary(
    name = "temporal-policy",
    srcs = glob(["src/*.rs"]),
    crate_name = "temporal_policy",
    edition = "2021",
    deps = [
        "@temporal_policy_crates//:dogwood-language",
        "@temporal_policy_crates//:envoy-types",
        "@temporal_policy_crates//:serde",
        "@temporal_policy_crates//:serde_json",
        "@temporal_policy_crates//:tokio",
        "@temporal_policy_crates//:tokio-stream",
        "@temporal_policy_crates//:tonic",
        "@temporal_policy_crates//:tonic-health",
    ],
)

rust_test(
    name = "policy_test",
    compile_data = glob(["fixtures/*"]),
    crate = ":temporal-policy",
    deps = [
        "@temporal_policy_crates//:rcgen",
        "@temporal_policy_crates//:tempfile",
    ],
)

tar(
    name = "executable",
    srcs = [":temporal-policy"],
    mtree = [
        "./usr/local/bin/temporal-policy type=file content=$(execpath :temporal-policy) mode=0755 uid=0 gid=0 time=1672560000",
    ],
)

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@temporal_policy_lock//:contents",
    tars = [":executable"],
)
