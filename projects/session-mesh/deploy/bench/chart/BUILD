# gazelle:ignore
load("//bazel/helm:defs.bzl", "helm_chart")

helm_chart(
    name = "chart",
    images = {
        "image": "//projects/session-mesh/image:image.info",
        "runner": "//projects/session-mesh/benchmarks/image:image.info",
        "wedges.ingress.envoySidecar.dynamicModule.image": "//projects/session-mesh/image/envoy:image.info",
    },
    lint = False,
    publish = True,
    visibility = ["//projects/session-mesh/deploy:__pkg__"],
)

exports_files([
    "baseline.yaml",
    "metrics.exs",
    "overlay.tpl",
])

filegroup(
    name = "package",
    srcs = [":chart.package"],
    visibility = ["//projects/session-mesh/deploy:__pkg__"],
)
