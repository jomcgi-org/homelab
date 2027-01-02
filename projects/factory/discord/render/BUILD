load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load("@rules_rust//rust:defs.bzl", "rust_binary", "rust_test")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":opt.bzl", "opt_binary")

# fidelity.py also runs by hand against a live renderer (README.md). Gazelle
# would generate a py_venv_binary without main.
# gazelle:exclude fidelity.py
# gazelle:exclude fidelity_test.py

exports_files([
    "Cargo.lock",
    "Cargo.toml",
    "experiment.yaml",
    "gif/Cargo.lock",
    "gif/Cargo.toml",
])

# The token source generates these files. src/theme.rs embeds them.
HOUSE_THEME = [
    "//projects/shared/design-system:tokens/survey/mermaid.json",
    "//projects/shared/design-system:tokens/survey/tokens.flat.json",
    "//projects/shared/design-system:tokens/survey/vega-lite.json",
]

EDITABLE = [
    "src/chart.rs",
    "src/table.rs",
    "src/theme.rs",
]

filegroup(
    name = "editable",
    srcs = EDITABLE,
    visibility = ["//projects/factory/discord/render/evaluator:__pkg__"],
)

# Keep the paths that include_str! and include_bytes! use in the offline build.
filegroup(
    name = "oracle_sources",
    srcs = [
        "src/figure.rs",
        "src/html.rs",
        "src/main.rs",
        "//projects/factory/discord/render/evaluator:unit_sources",
    ] + glob(["goldens/*.json"]) + HOUSE_THEME,
    visibility = ["//projects/factory/discord/render/evaluator:__pkg__"],
)

filegroup(
    name = "oracle_inputs",
    srcs = [
        "BUILD",
        "Cargo.lock",
        "Cargo.toml",
        "README.md",
        "apko.lock.json",
        "apko.yaml",
        "experiment.yaml",
        "fidelity.py",
        "fidelity_test.py",
        "fonts.conf",
        "gif/Cargo.lock",
        "gif/Cargo.toml",
        "gif/main.rs",
        "opt.bzl",
        ":oracle_sources",
    ] + glob(
        ["goldens/*"],
        exclude = ["goldens/*.json"],
    ),
    visibility = ["//projects/factory/discord/render/evaluator:__pkg__"],
)

rust_binary(
    name = "factory-discord-render",
    srcs = EDITABLE + [
        "src/figure.rs",
        "src/html.rs",
        "src/main.rs",
        "//projects/factory/discord/render/evaluator:unit_sources",
    ],
    compile_data = HOUSE_THEME,
    crate_name = "factory_discord_render",
    edition = "2021",
    deps = [
        "@discord_render_crates//:serde_json",
        "@discord_render_crates//:tiny_http",
    ],
)

rust_test(
    name = "input_test",
    testonly = False,  # The evaluator layer carries the list of tests.
    crate = ":factory-discord-render",
    visibility = ["//projects/factory/discord/render/evaluator:__pkg__"],
)

rust_binary(
    name = "gif",
    srcs = ["gif/main.rs"],
    crate_name = "page_gif",
    edition = "2021",
    deps = [
        "@discord_gif_crates//:color_quant",
        "@discord_gif_crates//:gif",
        "@discord_gif_crates//:takumi",
    ],
)

rust_test(
    name = "gif_test",
    crate = ":gif",
)

# Without optimisation, a GIF takes longer than its deadline.
opt_binary(
    name = "page-gif",
    src = ":gif",
)

tar(
    name = "executables",
    srcs = [
        ":factory-discord-render",
        ":page-gif",
        "@discord_render_mmdr//:mmdr",
        "@discord_render_takumi//:takumi",
        "@discord_render_vl_convert//:bin/vl-convert",
    ],
    mtree = [
        "./usr/local/bin/factory-discord-render type=file content=$(execpath :factory-discord-render) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/mmdr type=file content=$(execpath @discord_render_mmdr//:mmdr) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/page-gif type=file content=$(execpath :page-gif) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/bin/takumi type=file content=$(execpath @discord_render_takumi//:takumi) mode=0755 uid=0 gid=0 time=1672560000",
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
    name = "source_fonts",
    srcs = [
        "@discord_render_source_sans//:fonts",
        "@discord_render_source_serif//:fonts",
    ],
    mode = "0644",
    package_dir = "/usr/share/fonts/truetype/source",
)

pkg_tar(
    name = "emoji_fonts",
    srcs = ["@discord_render_emoji//file"],
    mode = "0644",
    package_dir = "/usr/share/fonts/truetype/noto",
)

pkg_tar(
    name = "font_config",
    srcs = ["fonts.conf"],
    mode = "0644",
    package_dir = "/etc/fonts",
)

# Draws every golden with the server, the engines and the fonts of the image.
py_test(
    name = "fidelity_test",
    srcs = [
        "fidelity.py",
        "fidelity_test.py",
    ],
    data = ["README.md"] + glob([
        "goldens/*",
        "src/*.rs",
    ]) + [":image"] + HOUSE_THEME,
    env = {
        "HOUSE_THEME": " ".join(["$(rootpath %s)" % file for file in HOUSE_THEME]),
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    imports = ["."],
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    deps = ["@pip//pillow"],
)

tar(
    name = "licenses",
    srcs = [
        "goldens/LICENSE",
        "@discord_render_emoji_license//file",
        "@discord_render_fonts//:LICENSE",
        "@discord_render_source_sans_license//file",
        "@discord_render_source_serif//:LICENSE.md",
        "@discord_render_takumi//:LICENSE",
        "@discord_render_vl_convert//:bin/LICENSE",
        "@discord_render_vl_convert//:bin/thirdparty_font.md",
        "@discord_render_vl_convert//:bin/thirdparty_javascript.md",
        "@discord_render_vl_convert//:bin/thirdparty_rust.yaml",
    ],
    mtree = [
        "./usr/share/doc/mmdr/LICENSE type=file content=$(execpath goldens/LICENSE) mode=0644 uid=0 gid=0 time=1672560000",
        "./usr/share/doc/dejavu/LICENSE type=file content=$(execpath @discord_render_fonts//:LICENSE) mode=0644 uid=0 gid=0 time=1672560000",
        "./usr/share/doc/source-sans/LICENSE type=file content=$(execpath @discord_render_source_sans_license//file) mode=0644 uid=0 gid=0 time=1672560000",
        "./usr/share/doc/source-serif/LICENSE type=file content=$(execpath @discord_render_source_serif//:LICENSE.md) mode=0644 uid=0 gid=0 time=1672560000",
        "./usr/share/doc/takumi/LICENSE type=file content=$(execpath @discord_render_takumi//:LICENSE) mode=0644 uid=0 gid=0 time=1672560000",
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
        ":source_fonts",
        ":font_config",
        ":licenses",
    ],
)
