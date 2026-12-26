# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_library", "js_run_binary", "js_test")
load("@rules_oci//oci:defs.bzl", "oci_load")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load("//projects/factory/discord/libs:libs.bzl", "LIBS")

CHECK = "//projects/shared/design-system/check"

EDGE_VALUES = "//projects/home-cluster/platform/edge/chart:values.yaml"

KIT_PAGE = "//projects/shared/design-system/kit:pages/report-text.html"

# The five pages that the tool template gives.
TEMPLATES = "//projects/factory/discord/artifacts:house_3_pages"

LINUX_AMD64 = [
    "@platforms//cpu:x86_64",
    "@platforms//os:linux",
]

# The files that answer https://artifact.jomcgi.dev/_lib/: each file that the
# edge serves, and the two built files of the kit.
FILES = LIBS | {
    name: "//projects/shared/design-system/kit:" + name
    for name in [
        "kit.css",
        "kit.js",
    ]
}

genrule(
    name = "lib",
    srcs = FILES.values(),
    outs = ["lib/" + name for name in FILES],
    cmd = " && ".join([
        "cp -L $(execpath %s) $(RULEDIR)/lib/%s" % (label, name)
        for name, label in FILES.items()
    ]),
)

js_binary(
    name = "print_policy",
    data = [
        CHECK,
        EDGE_VALUES,
    ],
    entry_point = "print-policy.mjs",
    no_copy_to_bin = [EDGE_VALUES],
)

js_run_binary(
    name = "policy",
    stdout = "policy.txt",
    tool = ":print_policy",
    # The edge values stand in the runfiles, and not in the output tree.
    use_execroot_entry_point = False,
)

js_library(
    name = "src",
    srcs = [
        "answer.mjs",
        "child.mjs",
        "gate.mjs",
        "group.mjs",
        "policy.txt",
        "processes.mjs",
        "worker.mjs",
        ":lib",
    ],
    deps = [CHECK],
)

js_binary(
    name = "gate",
    data = [":src"],
    entry_point = "main.mjs",
)

# The parent with a made-up child, so it needs no browser.
js_test(
    name = "child_test",
    size = "medium",
    data = [
        "README.md",
        "fake.mjs",
        "main.mjs",
        ":src",
    ],
    entry_point = "child.test.mjs",
    node_options = [
        "--test",
        "--test-isolation=none",
    ],
    target_compatible_with = LINUX_AMD64,
)

js_test(
    name = "gate_test",
    size = "large",
    data = [
        CHECK,
        EDGE_VALUES,
        KIT_PAGE,
        TEMPLATES,
        "main.mjs",
        ":src",
    ],
    entry_point = "gate.test.mjs",
    no_copy_to_bin = [
        EDGE_VALUES,
        KIT_PAGE,
        TEMPLATES,
    ],
    node_options = [
        "--test",
        "--test-isolation=none",
    ],
    target_compatible_with = LINUX_AMD64,
)

js_image_layer(
    name = "layers",
    binary = ":gate",
    root = "/app",
)

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@discord_gate_lock//:contents",
    tars = [":layers"],
)

oci_load(
    name = "image_load",
    image = ":image",
    repo_tags = ["render-gate-test:local"],
    tags = ["manual"],
)

# Docker on the workflow runner starts the program of the exact image.
py_test(
    name = "image_test",
    size = "large",
    srcs = ["image_test.py"],
    args = ["-s"],
    data = [
        KIT_PAGE,
        ":image",
        ":image_load",
    ],
    env = {
        "GATE_IMAGE": "$(rootpath :image)",
        "GATE_LOADER": "$(rootpath :image_load)",
        "KIT_PAGE": "$(rootpath %s)" % KIT_PAGE,
    },
    tags = [
        "no-remote-exec",
        "no-sandbox",
    ],
    target_compatible_with = LINUX_AMD64,
    deps = ["@pip//pytest"],
)
