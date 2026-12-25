# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_library", "js_test")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@roam_npm//:defs.bzl", "npm_link_all_packages")
load("@rules_pkg//pkg:tar.bzl", "pkg_tar")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")

npm_link_all_packages(name = "node_modules")

filegroup(
    name = "plugin_files",
    srcs = glob(["plugins/homelab-edgeauth/**"]),
)

filegroup(
    name = "skill_files",
    srcs = glob(["skills/**"]),
)

filegroup(
    name = "prompt_files",
    srcs = glob(["prompts/**"]),
)

js_library(
    name = "runtime",
    srcs = [
        "admin-pi.json",
        "backup.mjs",
        "mcp.json",
        "models.json",
        "package.json",
        "pi.json",
        "proxy.mjs",
        "roam-agents.md",
        ":plugin_files",
        ":prompt_files",
        ":skill_files",
    ],
    deps = [
        ":node_modules/@earendil-works/pi-roam",
    ],
)

js_binary(
    name = "proxy",
    data = [":runtime"],
    entry_point = "proxy.mjs",
)

js_test(
    name = "proxy_test",
    data = [":runtime"],
    entry_point = "proxy.test.mjs",
)

# Each test below starts the real host, which needs the Node 26 of the image.
[
    js_test(
        name = name + "_test",
        data = [
            "testhost.mjs",
            ":runtime",
        ],
        entry_point = name + ".test.mjs",
        node_toolchain = "@nodejs26_linux_amd64//:toolchain",
        patch_node_fs = False,
        target_compatible_with = [
            "@platforms//cpu:x86_64",
            "@platforms//os:linux",
        ],
    )
    for name in [
        "backup",
        "members",
    ]
]

# Opens widgets of the real host in headless Chromium.
js_test(
    name = "widget_frame_test",
    data = [
        "fixtures/r0-survey-widget.html",
        "testhost.mjs",
        ":runtime",
        "//projects/shared/design-system/check",
    ],
    entry_point = "widget-frame.test.mjs",
    node_toolchain = "@nodejs26_linux_amd64//:toolchain",
    patch_node_fs = False,
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
)

js_image_layer(
    name = "proxy_layer",
    binary = ":proxy",
    root = "/app",
)

# The CronJobs of the chart name backup.mjs relative to the image's work-dir.
py_test(
    name = "image_layer_test",
    srcs = ["image_layer_test.py"],
    data = [
        "apko.yaml",
        ":proxy_layer",
    ],
    env = {"LAYERS": "$(rootpaths :proxy_layer)"},
    deps = ["@pip//pyyaml"],
)

pkg_tar(
    name = "pi_admin_policy_layer",
    srcs = [
        "admin-pi.json",
        "mcp.json",
    ],
    mode = "0644",
    package_dir = "/etc/pi",
    remap_paths = {
        "admin-pi.json": "pi.json",
    },
)

pkg_tar(
    name = "pi_config_layer",
    srcs = [
        "mcp.json",
        "models.json",
        "pi.json",
    ],
    mode = "0644",
    package_dir = "/etc/roam/pi/server/default",
)

pkg_tar(
    name = "pi_agents_layer",
    srcs = [
        "roam-agents.md",
    ],
    mode = "0644",
    package_dir = "/etc/roam/pi",
    remap_paths = {
        "roam-agents.md": "AGENTS.md",
    },
)

pkg_tar(
    name = "pi_skills_layer",
    srcs = [":skill_files"],
    mode = "0644",
    package_dir = "/etc/roam/pi/skills",
    strip_prefix = "skills",
)

pkg_tar(
    name = "pi_prompts_layer",
    srcs = [":prompt_files"],
    mode = "0644",
    package_dir = "/etc/roam/pi/prompts",
    strip_prefix = "prompts",
)

pkg_tar(
    name = "pi_plugin_layer",
    srcs = [":plugin_files"],
    mode = "0644",
    package_dir = "/etc/roam/pi/plugins/homelab-edgeauth",
    strip_prefix = "plugins/homelab-edgeauth",
)

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@roam_lock//:contents",
    tars = [
        ":proxy_layer",
        ":pi_admin_policy_layer",
        ":pi_config_layer",
        ":pi_agents_layer",
        ":pi_skills_layer",
        ":pi_prompts_layer",
        ":pi_plugin_layer",
    ],
)

build_test(
    name = "image_build_test",
    targets = [":image"],
)

# Fails when a token in the guidance or in the proof widget differs from the
# token source, or when one of these files types a colour of its own.
js_test(
    name = "tokens_test",
    data = [
        "roam-agents.md",
        "tokens.mjs",
        ":prompt_files",
        ":skill_files",
        "//projects/shared/design-system:roam_tokens",
    ] + glob(["fixtures/**"]),
    entry_point = "tokens.test.mjs",
)
