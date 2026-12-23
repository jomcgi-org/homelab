# The prebuilt compiler and Mix plugin generate all four outputs in one action.
# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")

filegroup(
    name = "protos",
    srcs = [
        "common.proto",
        "meter.proto",
        "provisioner.proto",
        "runtime.proto",
    ],
)

genrule(
    name = "gen_elixir",
    srcs = [
        ":protos",
        "//bazel/erlang:protoc_gen_elixir_mix.exs",
        "@elixir_1_18_4//:bin/elixir",
        "@elixir_1_18_4//:elixir",
        "@hex_archive//file",
        "@hex_protobuf//file",
        "@otp_ubuntu2204_amd64//:Install",
        "@otp_ubuntu2204_amd64//:otp",
        "@protoc_linux_x86_64//:protoc",
        "@protoc_linux_x86_64//:well_known_protos",
    ],
    outs = [
        "common.pb.ex",
        "meter.pb.ex",
        "provisioner.pb.ex",
        "runtime.pb.ex",
    ],
    cmd = "$(location //bazel/erlang:gen_elixir.sh) " +
          "$(location @otp_ubuntu2204_amd64//:Install) " +
          "$(location @elixir_1_18_4//:bin/elixir) " +
          "$(location @protoc_linux_x86_64//:protoc) " +
          "$(location //bazel/erlang:protoc_gen_elixir_mix.exs) " +
          "$(location @hex_archive//file) " +
          "$(location @hex_protobuf//file) " +
          "projects/session-mesh/proto $(RULEDIR) " +
          "$(locations :protos)",
    tools = [
        "//bazel/erlang:gen_elixir.sh",
        "//bazel/erlang:mix_setup.sh",
    ],
)

filegroup(
    name = "elixir_srcs",
    srcs = [":gen_elixir"],
    visibility = ["//visibility:public"],
)

sh_test(
    name = "wire_test",
    size = "small",
    srcs = ["wire_test.sh"],
    args = ["$(rootpath @protoc_linux_x86_64//:protoc)"],
    data = [
        ":protos",
        "@protoc_linux_x86_64//:protoc",
        "@protoc_linux_x86_64//:well_known_protos",
    ],
)
