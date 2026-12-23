load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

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

# The Roam chart ships the same backup.sh, and its test runs that with the fake.
exports_files(
    [
        "backup.sh",
        "fake_rclone.sh",
    ],
    visibility = ["//projects/roam/chart:__pkg__"],
)

py_library(
    name = "resources",
    srcs = [
        "install-auth-oidc.py",
        "install-tuya-local.py",
    ],
    visibility = ["//:__subpackages__"],
)

py_test(
    name = "backup_test",
    srcs = ["backup_test.py"],
    data = [
        "backup.sh",
        "backup.yaml",
        "fake_rclone.sh",
        "home-assistant.yaml",
        "kustomization.yaml",
        "zigbee2mqtt.yaml",
        "//projects/home-assistant:application.yaml",
        "//projects/home-cluster/platform/garage/resources:backup_resources",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "configuration_test",
    srcs = ["configuration_test.py"],
    data = [
        "bedroom-dashboard.yaml",
        "bedroom-package.yaml",
        "configuration.yaml",
        "heating-dashboard.yaml",
        "home-assistant.yaml",
        "kustomization.yaml",
        "mosquitto.conf",
        "mosquitto.yaml",
        "zigbee2mqtt.yaml",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "heating_dashboard_test",
    srcs = ["heating_dashboard_test.py"],
    data = ["heating-dashboard.yaml"],
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "tuya_local_test",
    srcs = ["tuya_local_test.py"],
    data = [
        "home-assistant.yaml",
        "install-tuya-local.py",
        "kustomization.yaml",
        "tuya-local-requirements.lock",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_venv_binary(
    name = "install-tuya-local",
    srcs = ["install-tuya-local.py"],
    visibility = ["//:__subpackages__"],
)

# recommender_test finds the container whose request the weekly report covers.
exports_files(
    ["home-assistant.yaml"],
    visibility = ["//projects/capacity-forecast/chart:__pkg__"],
)
