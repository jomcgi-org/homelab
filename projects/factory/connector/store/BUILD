load("@rules_go//go:def.bzl", "go_library", "go_test")

exports_files(["export_run_usage.sql"])

go_library(
    name = "store",
    srcs = [
        "activation.go",
        "admission.go",
        "bosun_requests.go",
        "deferred.go",
        "delivery.go",
        "delivery_metrics.go",
        "delivery_metrics_rounds.go",
        "escapes.go",
        "fix_verdicts.go",
        "github_facts.go",
        "human_gate.go",
        "notify.go",
        "planner.go",
        "poolcapacity.go",
        "pooldemand.go",
        "provenance.go",
        "recovery.go",
        "reliability_evidence.go",
        "renovate.go",
        "session_merge.go",
        "sessions.go",
        "stalled_delivery.go",
        "status.go",
        "store.go",
        "transcript.go",
        "usage.go",
        "withheld.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/connector/store",
    visibility = ["//visibility:public"],
    deps = [
        "//projects/factory/connector/internal/tracing",
        "//projects/factory/connector/itsaplan",
        "//projects/factory/connector/planner",
        "//projects/factory/connector/provenance",
        "@com_github_lib_pq//:pq",
        "@io_opentelemetry_go_otel//attribute",
        "@io_opentelemetry_go_otel_trace//:trace",
    ],
)

go_test(
    name = "store_test",
    srcs = [
        "deferred_test.go",
        "delivery_metrics_rounds_test.go",
        "delivery_metrics_test.go",
        "escapes_test.go",
        "fix_verdicts_test.go",
        "github_facts_test.go",
        "planner_test.go",
        "poolcapacity_test.go",
        "pooldemand_test.go",
        "provenance_test.go",
        "recovery_test.go",
        "reliability_evidence_test.go",
        "renovate_test.go",
        "reviewer_provenance_test.go",
        "rounds_test.go",
        "stalled_delivery_test.go",
        "status_test.go",
        "store_test.go",
        "storyboard_messages_test.go",
        "transcript_test.go",
        "usage_test.go",
    ],
    data = [
        "@postgres_test//:postgres",
    ],
    embedsrcs = [
        "delivered_issue_usage.sql",
        "delivery_timings.sql",
        "planner_breaker_test.sql",
    ],
    deps = [
        ":store",
        "//projects/factory/broker/config",
        "//projects/factory/broker/usage",
        "//projects/factory/connector/github",
        "//projects/factory/connector/internal/pgtest",
        "//projects/factory/connector/migrations",
        "//projects/factory/connector/planner",
        "//projects/factory/connector/provenance",
    ],
)

# The package sources, for the spec drift check: ../specs/tla-manifest.toml
# anchors symbols here, and //bazel/tla:drift.py reads their callees.
filegroup(
    name = "tla_anchored_srcs",
    srcs = glob(
        ["*.go"],
        exclude = ["*_test.go"],
    ),
    visibility = [
        "//projects/factory/connector/specs:__subpackages__",
        "//projects/factory/reviewer/specs:__pkg__",
    ],
)
