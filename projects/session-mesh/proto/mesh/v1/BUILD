# Generate both languages from the same four inputs.
# gazelle:ignore

load("@rules_go//go:def.bzl", "go_library", "go_test")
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
    name = "wire_samples_test",
    size = "small",
    srcs = ["wire_test.sh"],
    args = ["$(rootpath @protoc_linux_x86_64//:protoc)"],
    data = [
        ":protos",
        "@protoc_linux_x86_64//:protoc",
        "@protoc_linux_x86_64//:well_known_protos",
    ],
)

genrule(
    name = "gen_go",
    srcs = [
        ":protos",
        "@protoc_linux_x86_64//:well_known_protos",
    ],
    outs = [
        "common.pb.go",
        "meter.pb.go",
        "meter_grpc.pb.go",
        "provisioner.pb.go",
        "provisioner_grpc.pb.go",
        "runtime.pb.go",
        "runtime_grpc.pb.go",
    ],
    cmd = """
set -euo pipefail
protoc=$(execpath @protoc_linux_x86_64//:protoc)
out=$$(mktemp -d)
trap 'rm -rf "$$out"' EXIT
"$$protoc" \
    --plugin=protoc-gen-go=$(execpath @org_golang_google_protobuf//cmd/protoc-gen-go) \
    --plugin=protoc-gen-go-grpc=$(execpath @org_golang_google_grpc_cmd_protoc_gen_go_grpc//:protoc-gen-go-grpc) \
    --go_out=$$out --go_opt=paths=source_relative \
    --go-grpc_out=$$out --go-grpc_opt=paths=source_relative \
    -I projects/session-mesh/proto -I "$${protoc%/bin/protoc}/include" $(locations :protos)
cp "$$out"/mesh/v1/*.pb.go $(RULEDIR)/
""",
    tools = [
        "@org_golang_google_grpc_cmd_protoc_gen_go_grpc//:protoc-gen-go-grpc",
        "@org_golang_google_protobuf//cmd/protoc-gen-go",
        "@protoc_linux_x86_64//:protoc",
    ],
)

go_library(
    name = "meshv1",
    srcs = [":gen_go"],
    importpath = "github.com/jomcgi-org/ate-mesh/proto/mesh/v1",
    visibility = ["//visibility:public"],
    deps = [
        "@org_golang_google_grpc//:grpc",
        "@org_golang_google_grpc//codes",
        "@org_golang_google_grpc//status",
        "@org_golang_google_protobuf//reflect/protoreflect",
        "@org_golang_google_protobuf//runtime/protoimpl",
        "@org_golang_google_protobuf//types/known/timestamppb",
    ],
)

go_test(
    name = "wire_test",
    size = "small",
    srcs = ["wire_test.go"],
    data = ["http_mappings.yaml"],
    deps = [
        ":meshv1",
        "@in_gopkg_yaml_v3//:yaml_v3",
        "@org_golang_google_protobuf//reflect/protoreflect",
    ],
)
