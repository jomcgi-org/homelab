load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# files/ holds scripts the chart mounts from ConfigMaps; they are not Bazel
# targets, and a BUILD file there would take them out of :chart.
# gazelle:exclude files

helm_chart(
    name = "chart",
    lint = False,
    visibility = ["//visibility:public"],
)

argocd_app(
    name = "edge",
    chart = "projects/home-cluster/platform/edge/chart",
    chart_files = ":chart",
    namespace = "edge",
    release_name = "edge",
    tags = [
        "helm",
        "template",
    ],
    values_files = ["values.yaml"],
)

# CRD schema source for //bazel/helm:chart_admissibility_test, with the
# Gateway API CRDs that k3s installs on the cluster.
argocd_app(
    name = "edge-crds",
    chart = "projects/home-cluster/platform/edge/chart",
    chart_files = ":chart",
    namespace = "edge",
    release_name = "edge",
    tags = [
        "helm",
        "template",
    ],
    target_suffix = "_crds",
    values_files = [
        "values.yaml",
        "values-crds.yaml",
    ],
)

py_test(
    name = "edge_test",
    srcs = ["edge_test.py"],
    args = [
        "$(rootpath edge_test.py)",
        "$(rootpath //projects/home-cluster/platform/edge-admission/resources:route_hostnames_test.py)",
    ],
    data = [
        ":chart",
        "//projects/grimoire/corpus/deploy:application.yaml",
        "//projects/home-cluster/platform/edge:application.yaml",
        "//projects/home-cluster/platform/edge-admission/resources:policies.yaml",
        "//projects/home-cluster/platform/edge-admission/resources:route_hostnames_test.py",
        "//projects/home-cluster/platform/edge-tunnel/resources:route.yaml",
        "//projects/home-cluster/platform/factory-edge/resources:cloudflared-pdb.yaml",
        "//projects/home-cluster/platform/grafana/resources:runbooks-route.yaml",
        "@multitool//tools/helm",
    ],
    env = {
        "CORPUS_APPLICATION": "$(rootpath //projects/grimoire/corpus/deploy:application.yaml)",
        "EDGE_APPLICATION": "$(rootpath //projects/home-cluster/platform/edge:application.yaml)",
        "EDGE_ADMISSION": "$(rootpath //projects/home-cluster/platform/edge-admission/resources:policies.yaml)",
        "CLOUDFLARED_PDB": "$(rootpath //projects/home-cluster/platform/factory-edge/resources:cloudflared-pdb.yaml)",
        "EDGE_TUNNEL": "$(rootpath //projects/home-cluster/platform/edge-tunnel/resources:route.yaml)",
        "RUNBOOKS_ROUTE": "$(rootpath //projects/home-cluster/platform/grafana/resources:runbooks-route.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "factory_auth_trust_sync_test",
    srcs = ["factory_auth_trust_sync_test.py"],
    data = ["files/factory_auth_trust_sync.py"],
    env = {
        "SYNC_SCRIPT": "$(rootpath files/factory_auth_trust_sync.py)",
    },
    deps = ["@pip//pytest"],
)
