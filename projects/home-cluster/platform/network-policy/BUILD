load("//bazel/tools/pytest:defs.bzl", "py_test")

# The preflight runs directly from a checkout. Exercise that same script in runfiles.
# gazelle:exclude dns_preflight.py

py_test(
    name = "dns_preflight_test",
    srcs = ["dns_preflight_test.py"],
    data = [
        "dns_preflight.py",
        "resources/baseline.yaml",
    ],
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "consumer_dns_test",
    srcs = ["consumer_dns_test.py"],
    args = ["$(rootpath consumer_dns_test.py)"],
    data = [
        "dns_preflight.py",
        "resources/baseline.yaml",
        "//projects/factory-landing/chart",
        "//projects/factory-landing/deploy:application.yaml",
        "//projects/factory-public/chart",
        "//projects/factory-public/deploy:application.yaml",
        "//projects/factory-storyboard/chart",
        "//projects/factory-storyboard/deploy:application.yaml",
        "//projects/hikes/chart",
        "//projects/hikes/deploy:application.yaml",
        "//projects/jomcgi-site/chart",
        "//projects/jomcgi-site/deploy:application.yaml",
        "//projects/jomcgi-site/deploy:application-prod.yaml",
        "//projects/stars-forecast/chart",
        "//projects/stars-forecast/deploy:application.yaml",
        "//projects/trips/chart",
        "//projects/trips/deploy:application.yaml",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

exports_files(
    ["resources/argocd.yaml"],
    visibility = [
        "//projects/home-cluster/platform/external-secrets/chart:__pkg__",
        "//projects/home-cluster/platform/network-policy/tests:__pkg__",
    ],
)

exports_files(
    [
        "resources/kube-system.yaml",
        "resources/onepassword.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/network-policy/tests:__pkg__"],
)

exports_files(
    ["dns_preflight.py"],
    visibility = ["//projects/shared/helm/factory-library:__pkg__"],
)
