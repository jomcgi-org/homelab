# invariant: PLAT-13
# invariant: LIB-6
# Hand-managed targets (same convention as bazel/tools/format/readme_structure).
# gazelle:exclude content_rules.py
# gazelle:exclude content_rules_test.py
# gazelle:exclude coverage_test.py
# gazelle:exclude apps_scope_test.py

load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The application charts on the factory cluster: each ../<project>/deploy
# entry in projects/home-cluster/platform/kustomization.yaml except the factory.
# Each sets content_rules = True on its argocd_app, which creates the marker.
APPLICATIONS = [
    "ate-ci-runner-docs",
    "capacity-forecast",
    "clinical-calc",
    "factory-landing",
    "factory-public",
    "factory-storyboard",
    "hikes",
    "home-manager",
    "inference",
    "jomcgi-site",
    "personal-mcp",
    "roam",
    "scotland-connector",
    "stars-forecast",
]

APPLICATION_MANIFESTS = ["//projects/{}/deploy:content_rules_opt_in".format(a) for a in APPLICATIONS] + [
    "//projects/grimoire/data:application.yaml",
    "//projects/home-manager/data:application.yaml",
    "//projects/jomcgi-site/deploy:content_rules_opt_in_prod",
    "//projects/roam/broker/deploy:content_rules_opt_in",
    # A registry chart: only the namespace labels are checked here.
    "//projects/session-mesh/deploy:application.yaml",
]

py_library(
    name = "content_rules_lib",
    srcs = ["content_rules.py"],
    data = ["//projects/home-cluster/platform/garage/resources:bucket-owners.json"],
    imports = ["."],
    deps = ["@pip//pyyaml"],
)

py_venv_binary(
    name = "content_rules",
    srcs = ["content_rules.py"],  # keep
    data = ["//projects/home-cluster/platform/garage/resources:bucket-owners.json"],
    main = "content_rules.py",
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],  # keep
)

py_test(
    name = "content_rules_test",
    srcs = ["content_rules_test.py"],
    deps = [
        ":content_rules_lib",
        "@pip//pytest",
    ],
)

py_test(
    name = "coverage_test",
    srcs = ["coverage_test.py"],
    data = [
        "//projects:factory_kustomization",
        "//projects/factory-landing/deploy:namespace.yaml",
    ] + APPLICATION_MANIFESTS,
    env = {
        "APPLICATION_MANIFESTS": " ".join(["$(rootpath {})".format(m) for m in APPLICATION_MANIFESTS]),
        "APPLICATIONS": " ".join(APPLICATIONS),
        "LANDING_NAMESPACE": "$(rootpath //projects/factory-landing/deploy:namespace.yaml)",
        "KUSTOMIZATION": "$(rootpath //projects:factory_kustomization)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "apps_scope_test",
    srcs = ["apps_scope_test.py"],
    data = ["//projects/home-cluster/platform:apps-project.yaml"],
    deps = [
        ":content_rules_lib",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
