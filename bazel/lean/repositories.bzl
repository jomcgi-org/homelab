"""Pinned Lean distribution for the offline linux-amd64 RBE workers."""

load("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")

_BUILD = """
exports_files(["bin/lean", "bin/leanchecker"], visibility = ["//visibility:public"])

filegroup(
    name = "toolchain",
    srcs = ["bin/lean", "bin/leanchecker"] + glob(
        ["lib/lean/*.so"] + [
            "lib/lean/" + module + suffix
            for module in ["Init", "Std", "Lean"]
            for suffix in [".olean*", ".ir*", "/**/*.olean*", "/**/*.ir*"]
        ],
    ),
    visibility = ["//visibility:public"],
)
"""

def _lean_impl(_ctx):
    http_archive(
        name = "lean4_linux_amd64",
        urls = ["https://github.com/leanprover/lean4/releases/download/v4.37.1/lean-4.37.1-linux.zip"],
        sha256 = "989267d989e6fa830df3106dc5fccddc97abf63e3ad9e19e697f47df62e5094c",
        strip_prefix = "lean-4.37.1-linux",
        build_file_content = _BUILD,
    )

lean = module_extension(
    implementation = _lean_impl,
    doc = "Lean 4 compiler and standard library for Linux x86_64.",
)
