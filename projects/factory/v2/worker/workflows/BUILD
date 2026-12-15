load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "workflows",
    srcs = [
        "pr_review.go",
        "scheduled_pass.go",
        "work_item.go",
        "workflows.go",
    ],
    importpath = "github.com/jomcgi/homelab/projects/factory/v2/worker/workflows",
    visibility = ["//projects/factory/v2/worker:__subpackages__"],
    deps = [
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/author",
        "//projects/factory/v2/worker/intsec",
        "//projects/factory/v2/worker/review",
        "//projects/factory/v2/worker/roles",
        "//projects/factory/v2/worker/schedules",
        "@io_temporal_go_sdk//temporal",
        "@io_temporal_go_sdk//workflow",
    ],
)

go_test(
    name = "workflows_test",
    srcs = [
        "pr_review_test.go",
        "replay_test.go",
        "scheduled_pass_history_test.go",
        "scheduled_pass_test.go",
        "work_item_test.go",
        "workflows_test.go",
    ],
    data = ["//projects/factory/v2/worker/testdata:golden_histories"],
    deps = [
        ":workflows",
        "//projects/factory/v2/worker/activities",
        "//projects/factory/v2/worker/author",
        "//projects/factory/v2/worker/intsec",
        "//projects/factory/v2/worker/payloadguard",
        "//projects/factory/v2/worker/review",
        "//projects/factory/v2/worker/roles",
        "//projects/factory/v2/worker/schedules",
        "@com_github_stretchr_testify//mock",
        "@io_temporal_go_sdk//activity",
        "@io_temporal_go_sdk//interceptor",
        "@io_temporal_go_sdk//temporal",
        "@io_temporal_go_sdk//testsuite",
        "@io_temporal_go_sdk//worker",
        "@io_temporal_go_sdk//workflow",
    ],
)
