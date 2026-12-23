"""Prebuilt OTP, Elixir, protoc and offline Mix dependencies for Linux amd64.

The Ubuntu 22.04 OTP build links the executor's libssl.so.3. Releases with
include_erts: false need matching OTP application versions at runtime.
"""

load("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive", "http_file")

# Pin the outer tarball SHA-256. Mix uses path dependencies extracted from
# contents.tar.gz, so compilation needs no Hex registry access.
_HEX_DEPS = [
    ("bandit", "1.12.0", "45dac82dc86f45cf4a196dee9cc5a8b791d9c9469d996055f055e6ee36c66e20"),
    ("finch", "0.23.0", "80e58d3f936f57e3fdf404f83a3642897ae6d9fb642934e46da4d8fe761b99d5"),
    ("googleapis", "0.1.0", "1989a7244fd17d3eb5f3de311a022b656c3736b39740db46506157c4604bd212"),
    ("grpc", "1.0.3", "fc80371b72001c56d5dd7bd24859b83d25d8960f1e67680712c98524bf4bb3a8"),
    ("grpc_core", "1.0.3", "8167fa6e06190d229df25b2386173b385add6682f87c27960699439083145f78"),
    ("hpax", "1.0.4", "afc7cb142ebcc2d01ce7816190b98ce5dd49e799111b24249f3443d730f377ca"),
    ("jason", "1.4.5", "b0c823996102bcd0239b3c2444eb00409b72f6a140c1950bc8b457d836b30684"),
    ("jose", "1.11.13", "15d8bd0f01ab29d1771e8da1f60f9c98725b23a17f7312cdd40e8e2757bd98c7"),
    ("mime", "2.0.7", "6171188e399ee16023ffc5b76ce445eb6d9672e2e241d2df6050f3c771e80ccd"),
    ("mint", "1.9.1", "831101bd560b086316fab5f7adb21a4f3455717d8e4bc8368b052e09aa9163e0"),
    ("nimble_options", "1.1.1", "821b2470ca9442c4b6984882fe9bb0389371b8ddec4d45a9504f00a66f650b44"),
    ("nimble_pool", "1.1.0", "af2e4e6b34197db81f7aad230c1118eac993acc0dae6bc83bac0126d4ae0813a"),
    ("plug", "1.20.3", "be266aee1b8536ef6409d58cf39a3121319f0ec47cfa1b24024485aa0e76ad76"),
    ("plug_crypto", "2.1.1", "6470bce6ffe41c8bd497612ffde1a7e4af67f36a15eea5f921af71cf3e11247c"),
    ("protobuf", "0.17.0", "ca6c91f6f63e2c147b47f03eefd10b80538aa6fc55ff4b12b795efb786b0152f"),
    ("telemetry", "1.4.2", "928f6495066506077862c0d1646609eed891a4326bee3126ba54b60af61febb1"),
    ("thousand_island", "1.5.0", "708923d40523e43cf99041ab37a0d4b0ec426ac6438fa3716ab23d919eaeb412"),
    ("websock", "0.5.3", "6105453d7fac22c712ad66fab1d45abdf049868f253cf719b625151460b8b453"),
    ("yamerl", "0.10.0", "346adb2963f1051dc837a2364e4acf6eb7d80097c0f53cbdc3046ec8ec4b4e6e"),
    ("yaml_elixir", "2.13.1", "39744624c4521281e9ede8f5b8f7bf54654f874ec0626606ffe0f86e5c1e72b6"),
]

_OTP_BUILD = """
filegroup(
    name = "otp",
    srcs = glob(["**"], exclude = ["BUILD", "BUILD.bazel", "WORKSPACE", "WORKSPACE.bazel"]),
    visibility = ["//visibility:public"],
)

exports_files(["Install"], visibility = ["//visibility:public"])
"""

_ELIXIR_BUILD = """
filegroup(
    name = "elixir",
    srcs = glob(["**"], exclude = ["BUILD", "BUILD.bazel", "WORKSPACE", "WORKSPACE.bazel"]),
    visibility = ["//visibility:public"],
)

# bin/elixir anchors the Elixir root for staging (its dir's parent is the root).
exports_files(["bin/elixir"], visibility = ["//visibility:public"])
"""

_PROTOC_BUILD = """
filegroup(
    name = "protoc",
    srcs = ["bin/protoc"],
    visibility = ["//visibility:public"],
)

filegroup(
    name = "well_known_protos",
    srcs = glob(["include/**/*.proto"]),
    visibility = ["//visibility:public"],
)

exports_files(["bin/protoc"], visibility = ["//visibility:public"])
"""

def _erlang_impl(_ctx):
    http_archive(
        name = "otp_ubuntu2204_amd64",
        urls = ["https://builds.hex.pm/builds/otp/ubuntu-22.04/OTP-27.3.4.16.tar.gz"],
        sha256 = "16b455351679b5e200594a5f6b742fd0f9f8d42b0dd2b35eebbbcd2288bb44bd",
        strip_prefix = "OTP-27.3.4.16",
        build_file_content = _OTP_BUILD,
    )
    http_archive(
        name = "elixir_1_18_4",
        urls = ["https://github.com/elixir-lang/elixir/releases/download/v1.18.4/elixir-otp-27.zip"],
        sha256 = "5be18f35e329f7c5914a80dd9f323d7bbb144616df1ed16f6f0862a1900b4bb5",
        build_file_content = _ELIXIR_BUILD,
    )
    http_archive(
        name = "protoc_linux_x86_64",
        urls = ["https://github.com/protocolbuffers/protobuf/releases/download/v35.1/protoc-35.1-linux-x86_64.zip"],
        sha256 = "6930ebf62bd4ea607b98fff052596c6ee564b9835b4ce172c75a3f53ae9d91b7",
        build_file_content = _PROTOC_BUILD,
    )
    for name, version, sha in _HEX_DEPS:
        http_file(
            name = "hex_%s" % name,
            urls = ["https://repo.hex.pm/tarballs/%s-%s.tar" % (name, version)],
            sha256 = sha,
            # Keep the <name>-<version>.tar filename: the staging scripts derive
            # the deps/<name>/ directory from it.
            downloaded_file_path = "%s-%s.tar" % (name, version),
        )

    # Mix needs the Hex SCM to parse transitive dependencies even offline.
    http_file(
        name = "hex_archive",
        urls = ["https://builds.hex.pm/installs/1.18.0/hex-2.2.1.ez"],
        sha256 = "a82791e28977f010a6eff5b2a35457448fe823f67e7390025b455f2fff0118a8",
        downloaded_file_path = "hex-2.2.1.ez",
    )

    # Mix uses rebar3 to compile yamerl.
    http_file(
        name = "rebar3",
        urls = ["https://github.com/erlang/rebar3/releases/download/3.24.0/rebar3"],
        sha256 = "d2d31cfb98904b8e4917300a75f870de12cb5167cd6214d1043e973a56668a54",
        downloaded_file_path = "rebar3",
        executable = True,
    )

erlang = module_extension(
    implementation = _erlang_impl,
    doc = "Fetch the prebuilt BEAM toolchain, protoc, and Hex archives.",
)
