load("//bazel/tools/oci:apko_image.bzl", "apko_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Factory v2 evaluator seed: turn-agent, everystate and the judges of each area
# that has an experiment.yaml. An evaluator actor reaches only factory-artifacts,
# so it cannot run Bazel, and its judges must not come from the tree of the
# candidate. A new area adds its own layer at /opt.
# gazelle:ignore

CONTRACTS = [
    "//projects/factory/discord/render:experiment.yaml",
    "//projects/factory/v2/worker/review:experiment.yaml",
    "//projects/home-cluster/platform/substrate/egress-scan:experiment.yaml",
    "//projects/session-mesh/envoy-module:experiment.yaml",
]

LAYERS = [
    "//projects/factory/discord/render/evaluator:layer",
    "//projects/factory/harness/codex:model_layer",
    "//projects/factory/v2/worker/review/evaluator:layer",
    "//projects/home-cluster/platform/substrate/egress-scan/evaluator:layer",
    "//projects/session-mesh/envoy-module/evaluator:layer",
    "//projects/factory/v2/turn-agent:layer",
]

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

apko_image(
    name = "image",
    arm64 = False,
    config = "apko.yaml",
    contents = "@evaluator_seed_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/seeds/evaluator",
    tars = LAYERS,
    visibility = [
        "//bazel/images:__pkg__",
        "//projects/factory/v2:__subpackages__",
    ],
)

py_test(
    name = "seed_image_test",
    srcs = ["seed_image_test.py"],
    data = [":image"] + CONTRACTS,
    env = {
        "CONTRACTS": " ".join(["$(rootpath %s)" % contract for contract in CONTRACTS]),
        "IMAGE_LAYOUT": "$(rootpath :image)",
    },
    target_compatible_with = LINUX_AMD64,
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
