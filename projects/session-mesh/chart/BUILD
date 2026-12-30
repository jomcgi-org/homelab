# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/helm:defs.bzl", "helm_chart")

helm_chart(
    name = "chart",
    images = {
        "image": "//projects/session-mesh/image:image.info",
        "wedges.ingress.envoySidecar.dynamicModule.image": "//projects/session-mesh/image/envoy:image.info",
    },
    # chart_test runs Helm lint and checks the standalone and staged renders.
    lint = False,  # keep
    # The live Application now consumes oci://ghcr.io/jomcgi-org/charts/ate-mesh.
    # Keep publish = False so main's chart write-back never rewrites application.yaml.
    publish = False,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/session-mesh/deploy:__pkg__"],
)

sh_test(
    name = "chart_test",
    size = "small",
    srcs = ["chart_test.sh"],
    data = glob([
        ".helmignore",
        "Chart.yaml",
        "templates/*",
        "values.yaml",
    ]) + [
        "//projects/session-mesh/deploy:application.yaml",
        "@multitool//tools/helm",
        "@multitool//tools/yq",
    ],
    env = {
        "APPLICATION_YAML": "$(rootpath //projects/session-mesh/deploy:application.yaml)",
        "CHART_YAML": "$(rootpath :Chart.yaml)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "YQ_BIN": "$(rootpath @multitool//tools/yq)",
    },
)
