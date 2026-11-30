# The files of the admission guard (not wired since 2026-11-24). ../manifests
# renders them through "../guard".
filegroup(
    name = "kustomize_inputs",
    srcs = glob(["*.yaml"]),
    visibility = [
        "//projects/home-cluster/platform/substrate/egress-scan/gate/manifests:__pkg__",
        "//projects/home-cluster/platform/substrate/resources:__pkg__",
    ],
)
