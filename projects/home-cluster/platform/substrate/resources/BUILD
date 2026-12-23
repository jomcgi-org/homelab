load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The Jobs' scripts and pins run in containers, not under Bazel; the test reads
# them through the glob below.
# gazelle:exclude microvm-assets
# gazelle:exclude microvm-actor-spike

exports_files(
    ["network-policy.yaml"],
    visibility = [
        "//projects/factory/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

exports_files(
    ["atenet-egress-config.yaml"],
    visibility = ["//projects/factory/chart:__pkg__"],
)

py_venv_binary(
    name = "render_egress_gateway",
    srcs = ["render_egress_gateway.py"],
    data = [
        "atenet-egress-config.yaml",
        "egress-scan/gateway-patch.yaml",
        "egress-scan/gateway-policy.yaml",
        "egress-scan/gateway-policy-tls.yaml",
    ],
    main = "render_egress_gateway.py",
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "resources_test",
    srcs = ["resources_test.py"],
    data = glob([
        "*.yaml",
        "egress-scan/*.yaml",
        "microvm-actor-spike/*",
        "microvm-assets/*",
        "patches/*.yaml",
        "upstream/**",
    ]) + [
        "//projects/factory/chart:files/push-discovery.json",
        "//projects/home-cluster/platform/cilium:values.yaml",
        "//projects/home-cluster/platform/substrate/credential-provider:image_digest",
        "//projects/home-cluster/platform/substrate/egress-scan/chart:image_values",
        "//projects/home-cluster/platform/substrate/egress-scan/chart:values",
        "//projects/home-cluster/platform/substrate/egress-scan/deploy:application.yaml",
        "//projects/home-cluster/platform/substrate/egress-scan/deploy:manifests/all.yaml",
        "//projects/home-cluster/platform/substrate/egress-scan/gate/guard:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/egress-scan/gate/image:image_digest",
        "//projects/home-cluster/platform/substrate/egress-scan/gate/manifests:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork:kustomize_inputs",
        "//projects/home-cluster/platform/substrate/gvisor-fork/code-runner:image_digest",
        "@multitool//tools/kustomize",
    ],
    env = {
        "CILIUM_VALUES": "$(rootpath //projects/home-cluster/platform/cilium:values.yaml)",
        "CODE_RUNNER_DIGEST": "$(rootpath //projects/home-cluster/platform/substrate/gvisor-fork/code-runner:image_digest)",
        "DISCOVERY_RECEIPT": "$(rootpath //projects/factory/chart:files/push-discovery.json)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
        "GATE_DIGEST": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/gate/image:image_digest)",
        "PROVIDER_DIGEST": "$(rootpath //projects/home-cluster/platform/substrate/credential-provider:image_digest)",
        "SCANNER_APPLICATION": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/deploy:application.yaml)",
        "SCANNER_MANIFEST": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/deploy:manifests/all.yaml)",
        "SCANNER_VALUES": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/chart:image_values)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# The image audit renders this directory with kustomize
# (//projects/home-cluster/platform/image-audit:platform_images_test).
filegroup(
    name = "audit_manifests",
    srcs = glob(
        ["**"],
        exclude = [
            "BUILD",
            "BUILD.bazel",
        ],
    ),
    visibility = [
        "//projects/home-cluster/platform/image-audit:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

py_test(
    name = "worker_egress_test",
    srcs = ["worker_egress_test.py"],
    data = [
        "microvm-spike.yaml",
        "network-policy.yaml",
        "//projects/home-cluster/platform/network-policy:resources/baseline.yaml",
        "//projects/home-cluster/platform/substrate/gvisor-fork:kustomize_inputs",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
