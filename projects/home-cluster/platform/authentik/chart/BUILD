load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# runtime/social.py runs inside the Authentik container (runtime/check.sh),
# whose Django is not a Bazel dependency.
# gazelle:exclude runtime/social.py

exports_files(
    ["templates/cnpg-cluster.yaml"],
    visibility = ["//projects/home-cluster/platform/cloudnative-pg/tests:__pkg__"],
)

argocd_app(
    name = "authentik-factory",
    chart = "projects/home-cluster/platform/authentik/chart",
    chart_files = ":chart",
    namespace = "authentik",
    release_name = "authentik",
    tags = [
        "helm",
        "template",
    ],
    target_suffix = "_factory",
    values_files = [
        "values.yaml",
        "values-factory.yaml",
    ],
)

helm_chart(
    name = "chart",
    lint = False,
    visibility = ["//visibility:public"],
)

py_test(
    name = "factory_resources_test",
    srcs = ["factory_resources_test.py"],
    data = [
        ":chart",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "cnpg_backup_test",
    srcs = ["cnpg_backup_test.py"],
    data = [
        ":chart",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Hand-written test target because this directory is gazelle-excluded for Python.
# The `data` glob materializes the factory-blueprints/*.yaml files as runfiles so the
# test can read them during execution. See blueprint_tags_test.py for why this
# test exists: it guards against malformed !Env tags breaking blueprints discovery.
py_test(
    name = "blueprint_tags_test",
    srcs = ["blueprint_tags_test.py"],
    data = glob(["factory-blueprints/*.yaml"]),
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# py_test is the //bazel/tools/pytest:defs.bzl macro (pytest_main = True), so
# pytest collects every test in the file
# (decision: https://factory-plan.jomcgi.dev/factory/issue/HOME-351#comment-3948).
py_test(
    name = "discord_server_groups_test",
    srcs = ["discord_server_groups_test.py"],
    data = glob(["factory-blueprints/*.yaml"]) + [
        "//projects/bosun/deploy:deploy_values",
        "//projects/home-cluster/platform/edge/chart:values.yaml",
    ],
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/bosun/deploy:deploy_values)",
        "EDGE_VALUES": "$(rootpath //projects/home-cluster/platform/edge/chart:values.yaml)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "factory_group_binding_test",
    srcs = ["factory_group_binding_test.py"],
    data = glob(["factory-blueprints/*.yaml"]),
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "sign_in_clients_test",
    srcs = ["sign_in_clients_test.py"],
    data = [
        ":chart",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# The Grimoire blueprints from the hub (HOME-1833): off by default, and
# enabling them adds only their own ConfigMap keys.
py_test(
    name = "grimoire_join_enrollment_test",
    srcs = ["grimoire_join_enrollment_test.py"],
    data = [
        ":chart",
        "@multitool//tools/helm",
    ],
    env = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "grimoire_access_test",
    srcs = ["grimoire_access_test.py"],
    data = glob(["factory-blueprints/**/*.yaml"]),
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "grimoire_refresh_test",
    srcs = ["grimoire_refresh_test.py"],
    data = ["factory-blueprints/grimoire/grimoire-auth.yaml"],
    deps = ["@pip//pyyaml"],
)

# recommender_test finds the container whose request the weekly report covers.
exports_files(
    ["values-factory.yaml"],
    visibility = ["//projects/capacity-forecast/chart:__pkg__"],
)
