load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@bazel_skylib//rules:write_file.bzl", "write_file")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "projects",
    srcs = ["__init__.py"],
    visibility = ["//:__subpackages__"],
)

# The names of the directories here. The test of the /homelab page fails when one
# is missing from the page. A glob stops at a package, so the packages come from
# subpackages().
write_file(
    name = "project_directories",
    out = "project-directories.txt",
    content = sorted({
        path.split("/")[0]: None
        for path in glob(
            ["*/**"],
            allow_empty = True,
        ) + subpackages(include = ["**"])
    }) + [""],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

# //bazel/helm/content_rules:coverage_test reads the factory cluster's
# Applications from this kustomization.
filegroup(
    name = "factory_kustomization",
    srcs = ["//projects/home-cluster/platform:kustomization.yaml"],
    visibility = ["//bazel/helm/content_rules:__pkg__"],
)

# The factory deployment test follows the root Applications and platform tree.
filegroup(
    name = "factory_renovate_enrollment_manifests",
    srcs = [
        "//projects/home-cluster:factory-root-application.yaml",
        "//projects/home-cluster:kustomization.yaml",
        "//projects/home-cluster:root/root-application.yaml",
        "//projects/home-cluster/platform:kustomization.yaml",
    ],
    visibility = ["//projects/home-cluster/platform/renovate/chart:__pkg__"],
)

sh_test(
    name = "substrate_ca_rotation_test",
    srcs = ["//projects/home-cluster:rehearse-substrate-ca.sh"],
    args = ["$(rootpath @jq_toolchains//:resolved_toolchain)"],
    data = ["@jq_toolchains//:resolved_toolchain"],
)

py_test(
    name = "child_applications_test",
    srcs = ["child_applications_test.py"],
    data = [
        "//projects/ate-ci-runner-docs/deploy:factory_render_inputs",
        "//projects/bosun/deploy:factory_render_inputs",
        "//projects/capacity-forecast/deploy:factory_render_inputs",
        "//projects/clinical-calc/deploy:factory_render_inputs",
        "//projects/factory:buckets/application.yaml",
        "//projects/factory:buckets/kustomization.yaml",
        "//projects/factory-landing/deploy:factory_render_inputs",
        "//projects/factory-public/deploy:factory_render_inputs",
        "//projects/factory-storyboard/deploy:factory_render_inputs",
        "//projects/factory/db:factory_render_inputs",
        "//projects/factory/deploy:factory_render_inputs",
        "//projects/factory/temporal-db:factory_render_inputs",
        "//projects/grimoire/campaign/deploy:factory_render_inputs",
        "//projects/grimoire/corpus/deploy:factory_render_inputs",
        "//projects/grimoire/data:factory_render_inputs",
        "//projects/hikes/deploy:factory_render_inputs",
        "//projects/hindsight:factory_render_inputs",
        "//projects/hindsight-discord:factory_render_inputs",
        "//projects/home-assistant:application.yaml",
        "//projects/home-assistant:kustomization.yaml",
        "//projects/home-cluster:kustomization.yaml",
        "//projects/home-cluster/platform:apps-project.yaml",
        "//projects/home-cluster/platform:cfgate/application.yaml",
        "//projects/home-cluster/platform:cfgate/kustomization.yaml",
        "//projects/home-cluster/platform:edge-admission/application.yaml",
        "//projects/home-cluster/platform:edge-admission/kustomization.yaml",
        "//projects/home-cluster/platform:edge-tunnel/application.yaml",
        "//projects/home-cluster/platform:edge-tunnel/kustomization.yaml",
        "//projects/home-cluster/platform:factory-edge/application.yaml",
        "//projects/home-cluster/platform:factory-edge/kustomization.yaml",
        "//projects/home-cluster/platform:garage/application.yaml",
        "//projects/home-cluster/platform:garage/kustomization.yaml",
        "//projects/home-cluster/platform:grafana/application.yaml",
        "//projects/home-cluster/platform:grafana/kustomization.yaml",
        "//projects/home-cluster/platform:kube-system-defaults/application.yaml",
        "//projects/home-cluster/platform:kube-system-defaults/kustomization.yaml",
        "//projects/home-cluster/platform:kustomization.yaml",
        "//projects/home-cluster/platform:nativelink/application.yaml",
        "//projects/home-cluster/platform:nativelink/kustomization.yaml",
        "//projects/home-cluster/platform:prometheus/kustomization.yaml",
        "//projects/home-cluster/platform:runtimeclasses/application.yaml",
        "//projects/home-cluster/platform:runtimeclasses/kustomization.yaml",
        "//projects/home-cluster/platform:substrate/kustomization.yaml",
        "//projects/home-cluster/platform:t3/application.yaml",
        "//projects/home-cluster/platform:t3/kustomization.yaml",
        "//projects/home-cluster/platform/argocd:factory_render_inputs",
        "//projects/home-cluster/platform/authentik:application.yaml",
        "//projects/home-cluster/platform/authentik:kustomization.yaml",
        "//projects/home-cluster/platform/backup-mirror:factory_render_inputs",
        "//projects/home-cluster/platform/barman-cloud:factory_render_inputs",
        "//projects/home-cluster/platform/cert-manager:application.yaml",
        "//projects/home-cluster/platform/cert-manager:kustomization.yaml",
        "//projects/home-cluster/platform/cilium:factory_render_inputs",
        "//projects/home-cluster/platform/cloudnative-pg:application.yaml",
        "//projects/home-cluster/platform/cloudnative-pg:kustomization.yaml",
        "//projects/home-cluster/platform/edge:application.yaml",
        "//projects/home-cluster/platform/edge:kustomization.yaml",
        "//projects/home-cluster/platform/external-secrets:factory_render_inputs",
        "//projects/home-cluster/platform/kargo:application.yaml",
        "//projects/home-cluster/platform/kargo:kustomization.yaml",
        "//projects/home-cluster/platform/kube-access:application.yaml",
        "//projects/home-cluster/platform/kube-access:kustomization.yaml",
        "//projects/home-cluster/platform/network-policy:factory_render_inputs",
        "//projects/home-cluster/platform/onepassword:factory_render_inputs",
        "//projects/home-cluster/platform/otel-collector:factory_render_inputs",
        "//projects/home-cluster/platform/pod-host-access:factory_render_inputs",
        "//projects/home-cluster/platform/priority:factory_render_inputs",
        "//projects/home-cluster/platform/prometheus-adapter:factory_render_inputs",
        "//projects/home-cluster/platform/prometheus/resources/alert-relay/deploy:factory_render_inputs",
        "//projects/home-cluster/platform/renovate:factory_render_inputs",
        "//projects/home-cluster/platform/substrate/egress-scan/deploy:factory_render_inputs",
        "//projects/home-cluster/platform/substrate/scaleset-bridge/deploy:factory_render_inputs",
        "//projects/home-cluster/platform/t3-ate/deploy:factory_render_inputs",
        "//projects/home-manager/data:factory_render_inputs",
        "//projects/home-manager/deploy:factory_render_inputs",
        "//projects/inference/deploy:factory_render_inputs",
        "//projects/jomcgi-site/deploy:factory_render_inputs",
        "//projects/live-app/deploy:factory_render_inputs",
        "//projects/personal-mcp/deploy:factory_render_inputs",
        "//projects/roam/broker/deploy:factory_render_inputs",
        "//projects/roam/deploy:factory_render_inputs",
        "//projects/scotland-connector/deploy:factory_render_inputs",
        "//projects/session-mesh/deploy:factory_render_inputs",
        "//projects/stars-forecast/deploy:factory_render_inputs",
        "@multitool//tools/kustomize",
    ],
    env = {"KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)"},
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# The reviewer's arbiter test classifies the real catalogue rows
# (//projects/factory/reviewer/review:review_test).
filegroup(
    name = "invariant_catalogues",
    srcs = [
        "//projects/factory:INVARIANTS.yaml",
        "//projects/home-cluster:INVARIANTS.yaml",
        "//projects/home-cluster/platform:INVARIANTS.yaml",
    ],
    visibility = ["//projects/factory/reviewer/review:__pkg__"],
)

filegroup(
    name = "cnpg_resources",
    srcs = ["//projects/home-cluster/platform/cloudnative-pg/resources:vendored_resources"],
    visibility = ["//projects/home-cluster/platform/priority:__pkg__"],
)

py_test(
    name = "vendored_crds_test",
    srcs = ["vendored_crds_test.py"],
    args = ["$(rootpath vendored_crds_test.py)"],
    data = ["//projects/home-cluster/platform/cloudnative-pg/resources:vendored_resources"] + [
        "cloudnative-pg.inventory",
        "external-secrets.inventory",
        "//projects/home-cluster/platform/external-secrets:vendored_resources",
        "//projects/home-cluster/platform/external-secrets/chart",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
    ],
    env = {
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)
