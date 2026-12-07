load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load("@rules_rust//rust:defs.bzl", "rust_binary", "rust_test")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

# fidelity.py runs by hand against a live renderer (README.md), so it has no
# Bazel target. Gazelle would generate a py_venv_binary without main.
# gazelle:exclude fidelity.py

exports_files([
    "Cargo.lock",
    "Cargo.toml",
])

rust_binary(
    name = "factory-discord-render",
    srcs = [
        "src/main.rs",
        "src/table.rs",
    ],
    compile_data = glob(["theme/*.json"]),
    crate_name = "factory_discord_render",
    edition = "2021",
    deps = [
        "@discord_render_crates//:serde_json",
        "@discord_render_crates//:tiny_http",
    ],
)

rust_test(
    name = "input_test",
    crate = ":factory-discord-render",
)

tar(
    name = "executables",
    srcs = [
        ":factory-discord-render",
        "@discord_render_mmdr//:mmdr",
        "@discord_render_vl_convert//:bin/vl-convert",
    ],
    mtree = [
        "./usr/local/bin/factory-discord-render type=file content=$(execpath :factory-discord-render) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/mmdr type=file content=$(execpath @discord_render_mmdr//:mmdr) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/vl-convert type=file content=$(execpath @discord_render_vl_convert//:bin/vl-convert) mode=0755 uid=0 gid=0 time=1672560000",
    ],
)

pkg_tar(
    name = "fonts",
    srcs = ["@discord_render_fonts//:fonts"],
    mode = "0644",
    package_dir = "/usr/share/fonts/truetype/dejavu",
)

pkg_tar(
    name = "inter_fonts",
    srcs = ["@discord_render_inter//:fonts"],
    mode = "0644",
    package_dir = "/usr/share/fonts/truetype/inter",
)

pkg_tar(
    name = "emoji_fonts",
    srcs = ["@discord_render_emoji//file"],
    mode = "0644",
    package_dir = "/usr/share/fonts/truetype/noto",
)

tar(
    name = "licenses",
    srcs = [
        "goldens/LICENSE",
        "@discord_render_emoji_license//file",
        "@discord_render_fonts//:LICENSE",
        "@discord_render_inter//:LICENSE.txt",
        "@discord_render_vl_convert//:bin/LICENSE",
        "@discord_render_vl_convert//:bin/thirdparty_font.md",
        "@discord_render_vl_convert//:bin/thirdparty_javascript.md",
        "@discord_render_vl_convert//:bin/thirdparty_rust.yaml",
    ],
    mtree = [
        "./usr/share/doc/mmdr/LICENSE type=file content=$(execpath goldens/LICENSE) mode=0644 uid=0 gid=0 time=1672560000",
        "./usr/share/doc/dejavu/LICENSE type=file content=$(execpath @discord_render_fonts//:LICENSE) mode=0644 uid=0 gid=0 time=1672560000",
        "./usr/share/doc/inter/LICENSE type=file content=$(execpath @discord_render_inter//:LICENSE.txt) mode=0644 uid=0 gid=0 time=1672560000",
        "./usr/share/doc/noto-emoji/LICENSE type=file content=$(execpath @discord_render_emoji_license//file) mode=0644 uid=0 gid=0 time=1672560000",
    ] + [
        "./usr/share/doc/vl-convert/%s type=file content=$(execpath @discord_render_vl_convert//:bin/%s) mode=0644 uid=0 gid=0 time=1672560000" % (file, file)
        for file in [
            "LICENSE",
            "thirdparty_font.md",
            "thirdparty_javascript.md",
            "thirdparty_rust.yaml",
        ]
    ],
)

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@discord_render_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/discord/render",
    tars = [
        ":executables",
        ":emoji_fonts",
        ":fonts",
        ":inter_fonts",
        ":licenses",
    ],
)
