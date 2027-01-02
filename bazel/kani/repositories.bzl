"""Pinned Kani release and the Rust compiler libraries it links against."""

load("@bazel_tools//tools/build_defs/repo:http.bzl", "http_file")

# On upgrade, update both archives here, BUILD, kani-offline and seed_image_test.py.
def _kani_impl(_ctx):
    http_file(
        name = "kani_linux_amd64",
        urls = ["https://github.com/model-checking/kani/releases/download/kani-0.69.0/kani-0.69.0-x86_64-unknown-linux-gnu.tar.gz"],
        sha256 = "1e1085ea784c153027bc0160b37fc530efbebad31751158f2a8063684de23e35",
        downloaded_file_path = "kani.tar.gz",
    )

    # Match rust-toolchain-version in the Kani archive on every upgrade.
    http_file(
        name = "kani_rustc_linux_amd64",
        urls = ["https://static.rust-lang.org/dist/2026-12-22/rustc-beta-x86_64-unknown-linux-gnu.tar.gz"],
        sha256 = "2aa12333654d9b8845c3b89c2c2e0fb5b511cdae8bb89f7a0d05c4c071812bfa",
        downloaded_file_path = "rustc.tar.gz",
    )

kani = module_extension(
    implementation = _kani_impl,
    doc = "Offline Kani for standalone Rust proofs on Linux x86_64.",
)
