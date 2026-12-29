load("@bazel_skylib//:bzl_library.bzl", "bzl_library")

exports_files(
    [
        "exunit_shards_check.sh",
        "gen_elixir.sh",
        "mix_deps.sh",
        "mix_release.sh",
        "mix_setup.sh",
        "mix_test.sh",
        "protoc_gen_elixir_mix.exs",
        "release_boot.sh",
    ],
    visibility = ["//visibility:public"],
)

filegroup(
    name = "hex_tarballs",
    srcs = [
        "@hex_bandit//file",
        "@hex_finch//file",
        "@hex_googleapis//file",
        "@hex_grpc//file",
        "@hex_grpc_core//file",
        "@hex_hpax//file",
        "@hex_jason//file",
        "@hex_jose//file",
        "@hex_mime//file",
        "@hex_mint//file",
        "@hex_nimble_options//file",
        "@hex_nimble_pool//file",
        "@hex_plug//file",
        "@hex_plug_crypto//file",
        "@hex_protobuf//file",
        "@hex_telemetry//file",
        "@hex_thousand_island//file",
        "@hex_websock//file",
        "@hex_yamerl//file",
        "@hex_yaml_elixir//file",
    ],
    visibility = ["//visibility:public"],
)

genrule(
    name = "otp_smoke",
    srcs = [
        "@otp_ubuntu2204_amd64//:otp",
        "@otp_ubuntu2204_amd64//:Install",
    ],
    outs = ["otp_smoke.txt"],
    cmd = "$(location otp_smoke.sh) \"$(location @otp_ubuntu2204_amd64//:Install)\" \"$@\"",
    tags = ["verification"],
    tools = ["otp_smoke.sh"],
)

bzl_library(
    name = "repositories",
    srcs = ["repositories.bzl"],
    visibility = ["//visibility:public"],
    deps = ["@bazel_tools//tools/build_defs/repo:http.bzl"],
)
