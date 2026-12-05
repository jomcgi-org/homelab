load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:python_generation_mode file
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
        "@multitool//tools/kustomize",
    ],
    env = {
        "CILIUM_VALUES": "$(rootpath //projects/home-cluster/platform/cilium:values.yaml)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
        "GATE_DIGEST": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/gate/image:image_digest)",
        "PROVIDER_DIGEST": "$(rootpath //projects/home-cluster/platform/substrate/credential-provider:image_digest)",
        "SCANNER_APPLICATION": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/deploy:application.yaml)",
        "SCANNER_MANIFEST": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/deploy:manifests/all.yaml)",
        "SCANNER_VALUES": "$(rootpath //projects/home-cluster/platform/substrate/egress-scan/chart:image_values)",
    },
    deps = ["@pip//pyyaml"],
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
    visibility = ["//projects/home-cluster/platform/image-audit:__pkg__"],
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

py_test(
    name = "kagent_identity_guard_test",
    srcs = ["kagent_identity_guard_test.py"],
    data = [
        "kagent-identity-guard.yaml",
        "kustomization.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

exports_files(
    ["kagent-identity-guard.yaml"],
    visibility = ["//projects/home-cluster/platform/substrate/resources/admission:__pkg__"],
)
