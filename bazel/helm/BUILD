# The standalone CRD schema command needs only its existing binary. File mode
# generates main-module binaries without a duplicate package-wide library.
# gazelle:exclude **/*.bzl
# The shell renderer invokes this source directly with python3.
# gazelle:exclude render-applications.py
# CI runs this mirror directly with python3; mirror_chart_test loads it by path.
# gazelle:exclude mirror-chart.py
# push.sh.tpl runs this directly with python3; release_digest_test loads it by path.
# gazelle:exclude release-digest.py
load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":generation_contract_test.bzl", "helm_admissibility_consumers_test")
load(":push.bzl", "helm_package")

exports_files([
    "chart-admissibility-test.sh",
    "mirror-chart.py",
    "mirror-cilium-images.sh",
    "chart-version.sh",
    "helm-template-test.sh",
    "lint.sh",
    "publication-receipt.sh",
    "published-version.sh",
    "push.sh.tpl",
    "release-digest.py",
    "render.sh",
    "render-manifests.sh",
    "verify-published-images.sh",
    "write-back-versions.sh",
])

MANIFEST_SETS = [
    # First-party applications rendered with their deploy values.
    "//projects/home-cluster/platform/prometheus/resources/alert-relay/deploy:manifests/all.yaml",
    "//projects/home-cluster/platform/substrate/egress-scan/deploy:manifests/all.yaml",
    "//projects/home-cluster/platform/substrate/scaleset-bridge/reaper/deploy:manifests/all.yaml",
    "//projects/inference/deploy:manifests/all.yaml",
    "//projects/scotland-connector/deploy:manifests/all.yaml",
    # Platform charts rendered by argocd_app. The plain `manifests` target is
    # the chart's default-values render (the home overlay until #6914 retired
    # it).
    "//projects/home-cluster/platform/argocd/chart:manifests/all.yaml",
    "//projects/home-cluster/platform/cert-manager/chart:manifests/all.yaml",
    "//projects/home-cluster/platform/kargo/chart:manifests/all.yaml",
    "//projects/home-cluster/platform/onepassword/chart:manifests/all.yaml",
    "//projects/home-cluster/platform/otel-collector/chart:manifests/all.yaml",
    "//projects/home-cluster/platform/renovate/chart:manifests/all.yaml",
]

# Documentation-only record of explicit render skips. Entries stay out of
# MANIFEST_SETS only for the stated reason, so a chart cannot disappear from
# the gate without leaving reviewable evidence here. The completeness test
# below enforces the record against the source tree.
SKIPPED_MANIFEST_SETS = {
    "projects/bosun/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy and WorkerPool, whose CRD schemas are not among the pinned inputs. Rendered by //projects/bosun/deploy:template_test and //projects/bosun/chart:chart_test.",
    "projects/bosun/deploy/values.yaml": "The bosun chart's deploy values; see projects/bosun/chart.",
    "projects/capacity-forecast/chart": "Renders CiliumNetworkPolicy, whose schema is outside this gate. //projects/capacity-forecast/chart:lint_test checks the Helm chart.",
    "projects/clinical-calc/chart": "Renders CiliumNetworkPolicy, whose schema is outside this gate. Rendered by //projects/clinical-calc/deploy:template_test and //projects/clinical-calc/chart:clinical_calc_chart_test.",
    "projects/stars-forecast/chart": "Renders CiliumNetworkPolicy. Covered by the Stars chart render test.",
    "projects/factory-landing/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by //projects/factory-landing/deploy:template_test and //projects/factory-landing/chart:landing_test.",
    "projects/factory-public/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by //projects/factory-public/deploy:template_test and //projects/factory-public/chart:public_test.",
    "projects/hikes/chart": "Factory-cluster CiliumNetworkPolicy uses a CRD outside the pinned schemas. //projects/hikes/deploy:template_test checks rendered content and //projects/hikes/chart:jobs_test checks writer configuration.",
    "projects/trips/chart": "Factory-cluster CiliumNetworkPolicy uses a CRD outside the pinned schemas. //projects/trips/deploy:template_test checks rendered content and //projects/trips/chart:trips_test checks the staged defaults.",
    "projects/grimoire/campaign/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs, and its workloads need a built image digest. //projects/grimoire/campaign/chart:campaign_chart_test checks the off and on renders.",
    "projects/grimoire/corpus/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs, and nothing at all with its default values. //projects/grimoire/corpus/chart:corpus_chart_test checks the off and on renders.",
    "projects/factory-storyboard/chart": "Factory-cluster CiliumNetworkPolicy; //projects/factory-storyboard/chart:scheduled_test checks the rendered workload.",
    "projects/jomcgi-site/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by //projects/jomcgi-site/deploy:template_test and //projects/jomcgi-site/chart:site_chart_test.",
    "projects/live-app/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy and WorkerPool, whose CRD schemas are not among the pinned inputs. Rendered by //projects/live-app/deploy:template_test and //projects/live-app/chart:chart_test.",
    "projects/personal-mcp/chart": "Renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs, and its workload needs a built image digest. Rendered by //projects/personal-mcp/deploy:template_test and //projects/personal-mcp/chart:chart_test.",
    "projects/roam/broker/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs, and uses build-time image digest values from //projects/roam/broker/chart:image_values. Rendered by //projects/roam/broker/deploy:template_test and //projects/roam/broker/chart:chart_test.",
    "projects/roam/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs, and uses build-time image digest values from //projects/roam/chart:image_values. Rendered by //projects/roam/deploy:template_test and //projects/roam/chart:chart_test.",
    "projects/session-mesh/deploy/bench/chart": "The benchmark uses Cilium and cert-manager CRDs. //projects/session-mesh/deploy:bench_deploy_test renders the packaged chart.",
    "projects/session-mesh/chart": "Uses build-time image digest values from //projects/session-mesh/chart:image_values and deploy overrides. Rendered by //projects/session-mesh/deploy:template_test and //projects/session-mesh/chart:chart_test.",
    "projects/session-mesh/deploy/onepassword": "Renders only a single OnePasswordItem CRD for the GHCR pull secret; validated by //projects/session-mesh/deploy:deploy_test.",
    "projects/session-mesh/homelab/ate-bridge/chart": "Uses build-time image digest values from //projects/session-mesh/homelab/ate-bridge/chart:image_values and Kubernetes 1.37 clusterTrustBundle projected volumes. Rendered by //projects/session-mesh/homelab/ate-bridge/deploy:template_test and //projects/session-mesh/homelab/ate-bridge/chart:chart_test.",
    "projects/session-mesh/homelab/broker-meter/chart": "Uses build-time image digest values from //projects/session-mesh/homelab/broker-meter/chart:image_values. Rendered by //projects/session-mesh/homelab/broker-meter/deploy:template_test and //projects/session-mesh/homelab/broker-meter/chart:chart_test.",
    "projects/factory": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by :template_test and :chart_test and trialled on the factory cluster.",
    "projects/factory/deploy/values.yaml": "The factory chart's values; see projects/factory.",
    "projects/home-cluster/platform/argocd/healer/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs, and nothing without a built image digest. //projects/home-cluster/platform/argocd/healer/chart:healer_chart_test checks the digest render and the refusal.",
    "projects/home-cluster/platform/authentik/chart": "Rendered with the factory overlay by :authentik-factory and the chart's py_tests.",
    "projects/home-cluster/platform/backup-mirror/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by //projects/home-cluster/platform/backup-mirror:template_test, //projects/home-cluster/platform/backup-mirror/chart:lint_test, and //projects/home-cluster/platform/backup-mirror/chart:backup_mirror_test.",
    "projects/home-cluster/platform/cloudnative-pg/deploy/values.yaml": "Remote chart with no local Chart.yaml or render target.",
    "projects/home-cluster/platform/edge/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by its own :template_test and trialled on the factory cluster.",
    "projects/home-cluster/platform/external-secrets/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by //projects/home-cluster/platform/external-secrets/chart:external_secrets_test and :lint_test; server-side admission checks are documented in its README.",
    "projects/home-cluster/platform/substrate/scaleset-bridge/deploy/onepassword": "Renders only a single OnePasswordItem CRD for ate-ci-runner; validated by //projects/home-cluster/platform/substrate/scaleset-bridge/deploy:deploy_test.",
    "projects/home-cluster/platform/substrate/scaleset-bridge/deploy/values.yaml": "Remote OCI chart (ghcr.io/jomcgi-org/charts/ate-ci-runner) with no local Chart.yaml or render target; validated by //projects/home-cluster/platform/substrate/scaleset-bridge/deploy:deploy_test.",
    "projects/home-cluster/platform/t3-ate/chart": "Factory-cluster chart; it renders CiliumNetworkPolicy, whose CRD schema is not among the pinned inputs. Rendered by //projects/home-cluster/platform/t3-ate/deploy:template_test and //projects/home-cluster/platform/t3-ate/chart:chart_test.",
    "projects/home-cluster/platform/t3-ate/deploy/values.yaml": "The t3-ate chart's deploy values; see projects/home-cluster/platform/t3-ate/chart.",
    "projects/shared/helm/factory-library/admission/testdata/chart": "Render-only fixture for the factory library's admission rules, not deployed. //projects/shared/helm/factory-library/admission:admission_test renders it and applies it to a private Kubernetes API server.",
    "projects/shared/helm/factory-library": "Library chart, which renders nothing on its own. Workload renders and refusals are covered by //projects/shared/helm/factory-library:library_test; the first consumer is covered by //projects/factory-landing/chart:landing_test.",
}

# Most CRD definitions are present in the rendered charts and are converted at
# test time. These operators are installed from remote charts, or omit CRDs
# from their wrapper chart, so their version-pinned definitions are additional
# hermetic inputs.
EXTERNAL_CRD_SOURCES = [
    # Envoy Gateway and Gateway API CRDs from the pinned edge chart.
    "//projects/home-cluster/platform/edge/chart:manifests_crds/all.yaml",
    "@atlasmigration_crd_0_7_28//file",
    "@cloudnative_pg_cluster_crd_1_31_0//file",
    "@cloudnative_pg_database_crd_1_31_0//file",
    "@cloudnative_pg_scheduled_backup_crd_1_31_0//file",
]

py_venv_binary(
    name = "crd_schemas",
    srcs = ["crd-schemas.py"],
    main = "crd-schemas.py",
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],
)

sh_test(
    name = "chart_admissibility_test",
    size = "large",
    timeout = "long",
    srcs = ["chart-admissibility-test.sh"],
    args = [
        "$(rootpath @multitool//tools/helm)",
        "$(rootpath @kubeconform_0_8_0_linux_amd64//:binary)",
        "$(rootpath :crd_schemas)",
        "$(rootpath //bazel/helm/testdata/bad-secretkeyref:Chart.yaml)",
        "$(rootpath @kubernetes_json_schema_1_37_3//:secret-v1.json)",
    ] + ["$(rootpath {})".format(source) for source in EXTERNAL_CRD_SOURCES] + ["--"] + [
        "$(rootpath {})".format(manifest)
        for manifest in MANIFEST_SETS
    ],
    data = [
        ":crd_schemas",
        "//bazel/helm/testdata/bad-secretkeyref:Chart.yaml",
        "//bazel/helm/testdata/bad-secretkeyref:templates/deployment.yaml",
        "@kubeconform_0_8_0_linux_amd64//:binary",
        "@kubernetes_json_schema_1_37_3//:schemas",
        "@kubernetes_json_schema_1_37_3//:secret-v1.json",
        "@multitool//tools/helm",
    ] + EXTERNAL_CRD_SOURCES + MANIFEST_SETS,
)

helm_admissibility_consumers_test(
    name = "admissibility_consumers_test",
    admissibility = ":chart_admissibility_test",
)

sh_test(
    name = "schema_version_test",
    srcs = ["schema-version-test.sh"],
    args = [
        "$(rootpath chart-admissibility-test.sh)",
        "$(rootpath //:MODULE.bazel)",
        "$(rootpath //projects/home-cluster/nodes:install-node.sh)",
    ],
    data = [
        "chart-admissibility-test.sh",
        "//:MODULE.bazel",
        "//projects/home-cluster/nodes:install-node.sh",
    ],
)

sh_test(
    name = "chart_admissibility_completeness_test",
    srcs = ["chart-admissibility-completeness-test.sh"],
    args = ["$(rootpath chart-admissibility-completeness-test.sh)"],
    data = ["BUILD"],
    tags = ["local"],
)

sh_test(
    name = "chart_admissibility_completeness_regression_test",
    srcs = ["chart-admissibility-completeness_test.sh"],
    data = [
        ":chart-admissibility-completeness-test.sh",
        ":testlib.sh",
    ],
)

sh_test(
    name = "standalone_lint_test",
    srcs = ["lint_test.sh"],
    data = [
        ":lint.sh",
        ":testlib.sh",
    ],
)

sh_test(
    name = "lint_inputs_test",
    srcs = ["lint-inputs_test.sh"],
    args = ["$(rootpath @multitool//tools/helm)"],
    data = [
        ":test.bzl",
        ":testlib.sh",
        "//projects/shared/helm/factory-library/chart",
        "@multitool//tools/helm",
    ],
)

sh_test(
    name = "standalone_render_test",
    srcs = ["render_test.sh"],
    data = [
        ":render.sh",
        ":testlib.sh",
    ],
)

sh_test(
    name = "chart_version_test",
    srcs = ["chart-version_test.sh"],
    data = [
        ":chart-version.sh",
        ":published-version.sh",
    ],
)

sh_test(
    name = "write_back_versions_test",
    srcs = ["write-back-versions_test.sh"],
    data = [
        ":publication-receipt.sh",
        ":published-version.sh",
        ":write-back-versions.sh",
    ],
)

sh_test(
    name = "push_test",
    srcs = ["push_test.sh"],
    data = [
        ":chart-version.sh",
        ":publication-receipt.sh",
        ":published-version.sh",
        ":push.sh.tpl",
        ":release-digest.py",
        ":write-back-versions.sh",
    ],
)

sh_test(
    name = "verify_published_images_test",
    srcs = ["verify-published-images_test.sh"],
    args = ["$(rootpath @multitool//tools/yq)"],
    data = [
        ":verify-published-images.sh",
        "@multitool//tools/yq",
    ],
)

# keep: Gazelle's bzl extension mis-resolves @rules_shell//shell:sh_test.bzl
bzl_library(
    name = "defs",
    srcs = [
        "admissibility.bzl",  # keep
        "app.bzl",  # keep
        "chart.bzl",  # keep
        "defs.bzl",  # keep
        "images.bzl",  # keep
        "push.bzl",  # keep
        "test.bzl",  # keep
    ],
    visibility = ["//visibility:public"],
    deps = [
        "//bazel/tools/oci:providers",  # keep
        "@bazel_skylib//lib:paths",  # keep
        "@rules_shell//shell:rules_bzl",  # keep
    ],
)

sh_test(
    name = "ci_diff_manifests_test",
    srcs = ["ci-diff-manifests_test.sh"],
    args = [
        "$(rootpath @multitool//tools/helm)",
        "$(rootpath @multitool//tools/kustomize)",
        "$(rootpath @multitool//tools/yq)",
    ],
    data = [
        "ci-diff-manifests.sh",
        "render-applications.py",
        "@multitool//tools/helm",
        "@multitool//tools/kustomize",
        "@multitool//tools/yq",
    ],
)

# The package of a chart that has a library chart, for release_digest_test.
helm_package(
    name = "library_user",
    testonly = True,
    srcs = ["//projects/inference/chart"],
)

py_test(
    name = "release_digest_test",
    srcs = ["release_digest_test.py"],
    data = [
        "release-digest.py",
        ":library_user",
        "@multitool//tools/helm",
    ],
    env = {
        "CHART_PACKAGE": "$(rootpath :library_user)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = ["@pip//pytest"],
)

py_test(
    name = "mirror_chart_test",
    srcs = ["mirror_chart_test.py"],
    data = ["mirror-chart.py"],
    deps = ["@pip//pytest"],
)
