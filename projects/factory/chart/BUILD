load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/helm:defs.bzl", "argocd_app", "helm_chart")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":render_values.bzl", "profile_env", "render_values")

_VALUE_OVERRIDES = glob([
    "testdata/value-overrides/*.yaml",
    "testdata/value-overrides/*.args",
])

exports_files(
    ["files/discovery_candidate.py"],
    visibility = ["//projects/factory/push-guard:__pkg__"],
)

exports_files(
    ["files/push-discovery.json"],
    visibility = ["//projects/home-cluster/platform/substrate/resources:__pkg__"],
)

# files/ holds scripts the chart mounts from ConfigMaps; they are not Bazel
# targets, and a BUILD file there would take them out of :chart.
# gazelle:exclude files
# gazelle:python_library_naming_convention render_helper
# gazelle:resolve py projects.factory.chart.fixtures.bundle //projects/factory/chart/fixtures:bundle

py_library(
    name = "render_helper",
    srcs = [
        "prepare_autoscaling_values.py",
        "render_helper.py",
    ],
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],
)

filegroup(
    name = "deferred_adapter",
    srcs = [
        "files/itsaplan/client.ts",
        "files/itsaplan/deferred.ts",
        "files/itsaplan/factory.ts",
        "files/itsaplan/reader.ts",
        "files/itsaplan/transaction.ts",
    ],
    visibility = ["//projects/factory:__subpackages__"],
)

py_test(
    name = "deferred_test",
    srcs = ["deferred_test.py"],
    data = [
        "deferred.test.mjs",
        "files/itsaplan/deferred.ts",
        "files/itsaplan/transaction.ts",
        "@nodejs_linux_amd64//:node_bin",
    ],
    env = {"NODE_BIN": "$(rootpath @nodejs_linux_amd64//:node_bin)"},
    deps = ["@pip//pytest"],
)

# helm_chart's glob includes values-homelab.yaml as an optional values file.
# package_test checks it matches deploy/values.yaml until the Application
# switches to bundled values after a compatible release has published.
helm_chart(
    name = "chart",
    images = {
        "broker.image": "//projects/factory/broker/image:image.info",
        "codexTrial.image": "//projects/factory/codex-code-mode:image.info",
        "connector.image": "//projects/factory/connector/image:image.info",
        "discord.hermesImage": "//projects/factory/harness/hermes:image.info",
        "discordRender.image": "//projects/factory/discord/render:image.info",
        "factoryRun.image": "//projects/factory/run/image:image.info",
        "githubReceiver.image": "//projects/factory/github-receiver/image:image.info",
        "itsaplan.webImage": "//projects/factory/itsaplan-web:image.info",
        "reviewer.image": "//projects/factory/reviewer/image:image.info",
    },
    # The vendored kagent subcharts are linted by their own repository.
    lint = False,
    publish = True,
    visibility = [
        "//projects/factory:__subpackages__",  # keep
        "//visibility:public",
    ],
)

# The collector's worker log boundary test renders the package. The chart
# sources would add this directory's tests to that pytest run.
alias(
    name = "collector_test_chart",
    actual = ":chart.package",
    visibility = ["//projects/home-cluster/platform/otel-collector/chart:__pkg__"],
)

# Kept here, not generated from deploy/application.yaml, because gazelle
# resets chart visibility otherwise.
argocd_app(
    name = "factory",
    chart = "projects/factory/chart",
    chart_files = ":chart",
    generate_manifests = False,
    namespace = "kagent",
    release_name = "factory",
    tags = [
        "helm",
        "template",
    ],
    values_files = ["//projects/factory/deploy:deploy_values"],
)

py_test(
    name = "package_test",
    srcs = ["package_test.py"],
    args = ["$(rootpath package_test.py)"],
    data = [
        "testdata/activation.rendered.txt",
        "values-homelab.yaml",
        ":chart",
        ":chart.package",
        "//:README.md",
        "//projects/factory/deploy:application.yaml",
        "//projects/factory/deploy:deploy_values",
        "@multitool//tools/helm",
    ],
    env = {
        "APPLICATION": "$(rootpath //projects/factory/deploy:application.yaml)",
        "CHART_PACKAGE": "$(rootpath :chart.package)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "HOMELAB_VALUES": "$(rootpath values-homelab.yaml)",
        "ROOT_README": "$(rootpath //:README.md)",
        "HELM_BIN": "$(rootpath @multitool//tools/helm)",
    },
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

_CHART_TEST_PROFILES = [
    "factory_run_all_callers-render.yaml",
    "factory_run_both-render.yaml",
    "factory_run_empty-render.stderr",
    "factory_run_homelab-render.yaml",
    "factory_run_nonempty_catalog-render.stderr",
    "factory_run_security-render.yaml",
    "factory_run_trial-render.yaml",
    "factory_run_unknown_arm-render.stderr",
    "factory_run_unsafe_catalog-render.stderr",
    "explorer-render.yaml",
    "explorer_allowlist-render.stderr",
    "explorer_digest-render.stderr",
    "explorer_namespace-render.stderr",
    "explorer_relay-render.stderr",
]

py_test(
    name = "chart_test",
    srcs = ["chart_test.py"],
    data = [
        "chart-renders.zip",
        "charts/kagent-crds-1.0.1.tgz",
        "deploy-render.yaml",
        "files/memory-prompt.txt",
        "testdata/activation.rendered.txt",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/external-secrets:checks/allowed.yaml",
        "//projects/home-cluster/platform/substrate/resources:atenet-egress-config.yaml",
        "//projects/home-cluster/platform/substrate/resources:network-policy.yaml",
    ] + glob(["crds/**"]) + _CHART_TEST_PROFILES,
    env = {
        "VALUE_TEST_RENDER": "$(rootpath :deploy-render.yaml)",
        "VALUE_TEST_BUNDLE": "$(rootpath :chart-renders.zip)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "SUBSTRATE_EGRESS_CONFIG": "$(rootpath //projects/home-cluster/platform/substrate/resources:atenet-egress-config.yaml)",
        "SUBSTRATE_NETWORK_POLICY": "$(rootpath //projects/home-cluster/platform/substrate/resources:network-policy.yaml)",
    } | profile_env(_CHART_TEST_PROFILES),
    deps = [
        ":render_helper",
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

_ITSAPLAN_PROFILES = [
    "itsaplan_connector_off-render.yaml",
    "itsaplan_dependabot_credentials-render.yaml",
    "itsaplan_dependabot_no_app-render.yaml",
    "itsaplan_dependabot_no_installation-render.yaml",
    "itsaplan_dependabot_off-render.yaml",
    "itsaplan_dependabot_on-render.yaml",
    "itsaplan_disabled-render.yaml",
    "itsaplan_enabled-render.yaml",
    "itsaplan_grimoire_off-render.yaml",
    "itsaplan_reader_trigger-render.stderr",
    "itsaplan_reserved_grimoire-render.stderr",
    "itsaplan_reserved_tla-render.stderr",
    "itsaplan_semgrep_false-render.yaml",
    "itsaplan_semgrep_true-render.yaml",
    "itsaplan_semgrep_without_connector-render.yaml",
    "itsaplan_tla_off-render.yaml",
    "itsaplan_tla_on-render.yaml",
    "itsaplan_tracker_reader-render.yaml",
    "itsaplan_web_image-render.yaml",
    "itsaplan_web_image_without_broker-render.yaml",
    "itsaplan_wrong_namespace-render.stderr",
]

py_test(
    name = "itsaplan_test",
    srcs = ["itsaplan_test.py"],
    data = [
        "files/itsaplan/bootstrap.py",
        "//projects/factory/deploy:application.yaml",
        "//projects/factory/deploy:deploy_values",
    ] + _ITSAPLAN_PROFILES,
    env = {
        "APPLICATION": "$(rootpath //projects/factory/deploy:application.yaml)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
    } | profile_env(_ITSAPLAN_PROFILES),
    deps = [
        ":render_helper",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "secret_init_test",
    srcs = ["secret_init_test.py"],
    data = ["files/itsaplan/secret_init.py"],
    env = {
        "SECRET_INIT": "$(rootpath files/itsaplan/secret_init.py)",
    },
    deps = ["@pip//pytest"],
)

py_test(
    name = "bootstrap_test",
    srcs = ["bootstrap_test.py"],
    data = ["files/itsaplan/bootstrap.py"],
    env = {
        "BOOTSTRAP": "$(rootpath files/itsaplan/bootstrap.py)",
    },
    deps = ["@pip//pytest"],
)

py_venv_binary(
    name = "prepare_autoscaling_values",
    srcs = ["prepare_autoscaling_values.py"],
    visibility = ["//:__subpackages__"],
    deps = ["@pip//pyyaml"],
)

genrule(
    name = "autoscaling_inputs",
    srcs = ["//projects/factory/deploy:deploy_values"],
    outs = [
        "autoscaling-values.yaml",
        "reviewer-concurrency.txt",
    ],
    cmd = "$(location :prepare_autoscaling_values) $(location //projects/factory/deploy:deploy_values) $(location autoscaling-values.yaml) $(location reviewer-concurrency.txt)",
    tools = [":prepare_autoscaling_values"],
)

_AUTOSCALING_TEST_PROFILES = [
    "coder_pool_default-render.yaml",
    "coder_pool_factory-render.yaml",
    "trial_zero-render.stderr",
    "trial_one-render.yaml",
    "worker_wait-render.yaml",
    "worker_drain-render.yaml",
    "scaling_defaults-render.yaml",
    "scaling_coder_on-render.yaml",
    "scaling_custom_bounds-render.yaml",
    "scaling_reviewer_on-render.yaml",
    "scaling_both_on-render.yaml",
    "scaling_minimum_0-render.stderr",
    "scaling_minimum_2-render.stderr",
    "scaling_minimum_unset-render.stderr",
    "scaling_concurrency_four-render.stderr",
    "scaling_no_spare-render.stderr",
    "scaling_reviewer_off-render.yaml",
    "scaling_period_1800-render.yaml",
    "scaling_period_1801-render.stderr",
    "scaling_inverted_bounds-render.stderr",
    "scaling_unknown_setting-render.stderr",
    "scaling_maximum_2-render.stderr",
    "scaling_maximum_3-render.stderr",
    "scaling_maximum_4-render.yaml",
]

py_test(
    name = "autoscaling_test",
    srcs = ["autoscaling_test.py"],
    data = [
        "autoscaling-renders.zip",
        "reviewer-concurrency.txt",
        ":deploy-render.yaml",
        "//projects/factory/deploy:application.yaml",
    ] + _AUTOSCALING_TEST_PROFILES,
    env = {
        "VALUE_TEST_RENDER": "$(rootpath :deploy-render.yaml)",
        "APPLICATION": "$(rootpath //projects/factory/deploy:application.yaml)",
        "VALUE_TEST_BUNDLE": "$(rootpath :autoscaling-renders.zip)",
        "REVIEWER_CONCURRENCY": "$(rootpath reviewer-concurrency.txt)",
    } | profile_env(_AUTOSCALING_TEST_PROFILES),
    deps = [
        ":render_helper",
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

_CONNECTOR_TEST_PROFILES = ["coder_trial-render.yaml"]

py_test(
    name = "connector_test",
    srcs = ["connector_test.py"],
    data = [
        "connector-renders.zip",
        "files/coder-trial-values.yaml",
        "files/memory-audit.yaml",
        "files/tool-guidance.yaml",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
    ] + _CONNECTOR_TEST_PROFILES,
    env = {
        "VALUE_TEST_BUNDLE": "$(rootpath :connector-renders.zip)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
    } | profile_env(_CONNECTOR_TEST_PROFILES),
    deps = [
        ":render_helper",
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

_REVIEWER_PROFILES = [
    "factory_run_reject_factory_db-render.stderr",
    "factory_run_reject_memory-render.stderr",
    "factory_run_reject_observe-render.stderr",
    "factory_run_reviewer-render.yaml",
    "factory_run_reviewer_sql-render.yaml",
]

py_test(
    name = "reviewer_test",
    srcs = ["reviewer_test.py"],
    data = [
        "coder.acceptance.txt",
        "files/coder-mandoline.txt",
        "files/discovery_candidate.py",
        "files/mandoline-prompt.txt",
        "files/push-discovery.json",
        "files/verify-discovery.mjs",
        "planner.acceptance.txt",
        "reviewer-renders.zip",
        "triage.acceptance.txt",
        "values.yaml",
        ":deploy-render.yaml",
        "//projects/factory/chart/configcheck",
        "//projects/factory/deploy:deploy_values",
        "//projects/home-cluster/platform/garage/resources:garage_init.py",
        "//projects/home-cluster/platform/garage/resources:network-policy.yaml",
        "//projects/home-cluster/platform/prometheus/resources:network-policy.yaml",
        "//projects/home-cluster/platform/substrate/resources:network-policy.yaml",
        "@nodejs_linux_amd64//:node_bin",
    ] + _REVIEWER_PROFILES,
    env = {
        "VALUE_TEST_BUNDLE": "$(rootpath :reviewer-renders.zip)",
        "VALUE_TEST_RENDER": "$(rootpath :deploy-render.yaml)",
        "CONFIG_CHECK_BIN": "$(rootpath //projects/factory/chart/configcheck)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "NODE_BIN": "$(rootpath @nodejs_linux_amd64//:node_bin)",
    } | profile_env(_REVIEWER_PROFILES),
    deps = [
        ":render_helper",
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "planner_test",
    srcs = ["planner_test.py"],
    data = [
        "files/mandoline-prompt.txt",
        "planner-renders.zip",
        "values.yaml",
        "//projects/factory/deploy:deploy_values",
    ],
    env = {
        "VALUE_TEST_BUNDLE": "$(rootpath :planner-renders.zip)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
    },
    deps = [
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "intsec_audit_test",
    srcs = ["intsec_audit_test.py"],
    data = [
        "intsec_audit-renders.zip",
        "//projects/factory/deploy:deploy_values",
    ],
    env = {
        "VALUE_TEST_BUNDLE": "$(rootpath :intsec_audit-renders.zip)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
    },
    deps = [
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

filegroup(
    name = "admission_chart",
    srcs = [
        "Chart.lock",
        "Chart.yaml",
        "files/coder-mandoline.txt",
        "files/delivery-retrospective.yaml",
        "files/factory-sql-prompt.txt",
        "files/factory-sql-review-prompt.txt",
        "files/mandoline-prompt.txt",
        "files/memory-audit.yaml",
        "files/memory-prompt.txt",
        "files/reviewer-mandoline.txt",
        "files/tool-lessons-prompt.txt",
        "files/toolchain-prompt.txt",
        "templates/repositories.yaml",
        "templates/reviewer-repositories.yaml",
        "templates/runbook-deadline.yaml",
        "templates/runbook-revert.yaml",
        "values.schema.json",
        "values.yaml",
    ] + glob([
        "templates/_*.tpl",
        "charts/**",
    ]),
)

genrule(
    name = "render_admission",
    srcs = [
        ":admission_chart",
        "Chart.yaml",
        "//projects/factory/deploy:deploy_values",
    ],
    outs = ["admission.yaml"],
    cmd = "$(location @multitool//tools/helm) template factory $$(dirname $(location Chart.yaml)) " +
          "-s templates/runbook-revert.yaml -s templates/runbook-deadline.yaml " +
          "-s templates/repositories.yaml -s templates/reviewer-repositories.yaml " +
          "--set runbookRevert.enabled=true,workers.drainBeforeScaleDown=true -f $(location //projects/factory/deploy:deploy_values) > $@",
    tools = ["@multitool//tools/helm"],
    visibility = ["//projects/factory/chart/admission:__pkg__"],
)

filegroup(
    name = "value_test_chart",
    srcs = [
        "Chart.lock",
        "Chart.yaml",
        "values.schema.json",
        "values.yaml",
    ] + glob([
        "*.acceptance.txt",
        "charts/**",
        "crds/**",
        "files/**",
        "templates/**",
    ]),
)

_BUNDLED_SUITES = [
    "autoscaling",
    "arbiter",
    "fable",
    "intsec_audit",
    "intsec_triage",
    "chart",
    "connector",
    "reviewer",
    "planner",
]

render_values(
    name = "render_value_tests",
    autoscaling_values = "autoscaling-values.yaml",
    bundles = [name + "-renders.zip" for name in _BUNDLED_SUITES],
    catalogs = ["//projects/factory/chart/fixtures:" + name + ".json" for name in _BUNDLED_SUITES],
    chart = ":value_test_chart",
    chart_yaml = "Chart.yaml",
    common_args = glob(["testdata/value-bases/*.args"]),
    manifests = ["deploy-render.yaml"] + [path.split("/")[-1].split(".")[0] + ("-render.stderr" if path.endswith(".error.args") else "-render.yaml") for path in _VALUE_OVERRIDES],
    overrides = _VALUE_OVERRIDES,
    plans = ["//projects/factory/chart/fixtures:" + name + ".py" for name in _BUNDLED_SUITES],
    values = "//projects/factory/deploy:deploy_values",
)

py_test(
    name = "binding_credentials_test",
    srcs = ["binding_credentials_test.py"],
    data = [
        "binding-render.yaml",
        "factory_run_credentials-render.yaml",
    ],
    env = profile_env([
        "binding-render.yaml",
        "factory_run_credentials-render.yaml",
    ]),
    deps = [
        ":render_helper",
        "@pip//pytest",
    ],
)

py_test(
    name = "broker_admission_test",
    srcs = ["broker_admission_test.py"],
    data = [
        "templates/_helpers.tpl",
        ":binding-render.yaml",
    ],
    env = {"VALUE_TEST_RENDER_BINDING": "$(rootpath :binding-render.yaml)"},
    deps = [
        ":render_helper",
        "@pip//pytest",
    ],
)

py_test(
    name = "arbiter_test",
    srcs = ["arbiter_test.py"],
    data = [
        "arbiter-renders.zip",
        "values.schema.json",
        "values.yaml",
        ":deploy-render.yaml",
        "//projects/factory/chart/configcheck",
        "//projects/factory/deploy:deploy_values",
    ],
    env = {
        "VALUE_TEST_BUNDLE": "$(rootpath :arbiter-renders.zip)",
        "VALUE_TEST_RENDER": "$(rootpath :deploy-render.yaml)",
        "CONFIG_CHECK_BIN": "$(rootpath //projects/factory/chart/configcheck)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
    },
    deps = [
        ":render_helper",
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "fable_test",
    srcs = ["fable_test.py"],
    data = [
        "fable-renders.zip",
        "values.yaml",
        ":deploy-render.yaml",
        "//projects/factory/deploy:deploy_values",
    ],
    env = {
        "VALUE_TEST_BUNDLE": "$(rootpath :fable-renders.zip)",
        "VALUE_TEST_RENDER": "$(rootpath :deploy-render.yaml)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
    },
    deps = [
        ":render_helper",
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "intsec_triage_test",
    srcs = ["intsec_triage_test.py"],
    data = [
        "intsec_triage-renders.zip",
        "//projects/factory/deploy:deploy_values",
    ],
    env = {
        "VALUE_TEST_BUNDLE": "$(rootpath :intsec_triage-renders.zip)",
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
    },
    deps = [
        "//projects/factory/chart/fixtures:bundle",
        "@pip//pyyaml",
    ],
)

_CI_KICK_TEST_PROFILES = [
    "ci_kick_off-render.yaml",
    "ci_kick_buildbuddy-render.yaml",
    "ci_kick_missing_item-render.stderr",
]

py_test(
    name = "ci_kick_test",
    srcs = ["ci_kick_test.py"],
    data = [
        "files/ci_kick.py",
        "values.yaml",
        ":deploy-render.yaml",
    ] + _CI_KICK_TEST_PROFILES,
    env = {
        "VALUE_TEST_RENDER": "$(rootpath :deploy-render.yaml)",
        "CI_KICK_SCRIPT": "$(rootpath files/ci_kick.py)",
    } | profile_env(_CI_KICK_TEST_PROFILES),
    deps = [
        ":render_helper",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "semgrep_sync_test",
    srcs = ["semgrep_sync_test.py"],
    data = ["files/semgrep_sync.py"],
    env = {"SYNC_SCRIPT": "$(rootpath files/semgrep_sync.py)"},
    deps = ["@pip//pytest"],
)

# The vendored kagent chart, whose builtin harness images the INTSEC audit
# harness image's base must match (projects/factory/harness/claude).
filegroup(
    name = "kagent_chart",
    srcs = ["charts/kagent-1.0.1.tgz"],
    visibility = ["//projects/factory/harness/claude:__pkg__"],
)

py_test(
    name = "leaderboard_test",
    srcs = ["leaderboard_test.py"],
    data = [
        "files/leaderboard.py",
        "files/leaderboard.sql",
    ],
    env = {
        "SCRIPT": "$(rootpath files/leaderboard.py)",
        "QUERY": "$(rootpath files/leaderboard.sql)",
    },
    deps = ["@pip//pytest"],
)

py_test(
    name = "tla_check_test",
    srcs = ["tla_check_test.py"],
    data = [
        "files/tla_check.py",
        "//bazel/tla:everystate.sh",
    ],
    env = {
        "SCRIPT": "$(rootpath files/tla_check.py)",
        "WRAPPER": "$(rootpath //bazel/tla:everystate.sh)",
    },
    deps = ["@pip//pytest"],
)

exports_files(
    ["templates/semgrep-sync.yaml"],
    visibility = ["//projects/home-cluster/platform/onepassword:__pkg__"],
)

exports_files(
    ["files/leaderboard.sql"],
    visibility = ["//projects/factory/tests/itsaplan:__pkg__"],
)

_BROKER_INGRESS_TEST_PROFILES = [
    "leaderboard_on-render.yaml",
    "leaderboard_off-render.yaml",
]

py_test(
    name = "broker_ingress_test",
    srcs = ["broker_ingress_test.py"],
    data = [
        "//projects/home-cluster/platform/network-policy:policy_resources",
        "//projects/home-cluster/platform/prometheus/stack:kustomize_inputs",
        "@multitool//tools/kustomize",
    ] + _BROKER_INGRESS_TEST_PROFILES,
    env = profile_env(_BROKER_INGRESS_TEST_PROFILES) | {
        "KUSTOMIZE_BIN": "$(rootpath @multitool//tools/kustomize)",
    },
    deps = [
        ":render_helper",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "harness_pins_test",
    srcs = ["harness_pins_test.py"],
    data = [
        ":kagent_chart",
        "//:MODULE.bazel",
        "//projects/factory/deploy:deploy_values",
    ],
    env = {
        "DEPLOY_VALUES": "$(rootpath //projects/factory/deploy:deploy_values)",
        "KAGENT_CHART": "$(rootpath :kagent_chart)",
        "MODULE_BAZEL": "$(rootpath //:MODULE.bazel)",
    },
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "render_bundle_test",
    srcs = ["render_bundle_test.py"],
    deps = ["//projects/factory/chart/fixtures:bundle"],
)

py_test(
    name = "render_helper_test",
    srcs = ["render_helper_test.py"],
    deps = [":render_helper"],
)

_DEPLOY_VALUES_TEST_PROFILES = [
    "custom_node_label-render.yaml",
    "no_factory_agents-render.yaml",
    "no_node_label-render.yaml",
    "no_repository_reads-render.yaml",
    "repository_reads-render.yaml",
    "repository_reads_without_discord-render.yaml",
    "required_reviewer_nodes-render.yaml",
]

py_test(
    name = "deploy_values_test",
    srcs = ["deploy_values_test.py"],
    data = [
        ":deploy-render.yaml",
    ] + _DEPLOY_VALUES_TEST_PROFILES,
    env = {
        "VALUE_TEST_RENDER": "$(rootpath :deploy-render.yaml)",
    } | profile_env(_DEPLOY_VALUES_TEST_PROFILES),
    deps = [
        ":render_helper",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# Only the render action should fetch Helm and chart inputs for value consumers.
_MANIFEST_ONLY = [
    "//projects/factory/chart:binding_credentials_test",
    "//projects/factory/chart:broker_admission_test",
    "//projects/factory/chart:broker_ingress_test",
    "//projects/factory/chart:ci_kick_test",
    "//projects/factory/chart:deploy_values_test",
]

_VALUE_CONSUMERS = _MANIFEST_ONLY + [
    "//projects/factory/chart:" + name + "_test"
    for name in _BUNDLED_SUITES + ["itsaplan"]
]

_RENDER_INPUTS = [
    "//projects/factory/chart:chart",
    "//projects/factory/chart:Chart.yaml",
    "//projects/factory/chart:value_test_chart",
    "@multitool//tools/helm",
]

genquery(
    name = "value_test_runtime_render_inputs",
    expression = "(labels(data, set(%s)) intersect set(%s)) union (labels(data, set(%s)) intersect //projects/factory/deploy:deploy_values)" % (
        " ".join(_VALUE_CONSUMERS),
        " ".join(_RENDER_INPUTS),
        " ".join(_MANIFEST_ONLY + ["//projects/factory/chart:autoscaling_test"]),
    ),
    scope = _VALUE_CONSUMERS + _RENDER_INPUTS + ["//projects/factory/deploy:deploy_values"],
)

sh_test(
    name = "value_test_inputs_test",
    srcs = ["value_test_inputs_test.sh"],
    args = ["$(rootpath :value_test_runtime_render_inputs)"],
    data = [":value_test_runtime_render_inputs"],
)

bzl_library(
    name = "render_values",
    srcs = ["render_values.bzl"],
    visibility = ["//visibility:public"],
)
