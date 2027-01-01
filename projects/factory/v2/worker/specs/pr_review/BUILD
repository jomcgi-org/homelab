load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/v2/worker:live_wiring.go",
    "//projects/factory/v2/worker/review:activities.go",
    "//projects/factory/v2/worker/review:candidate_ci.go",
    "//projects/factory/v2/worker/review:clients.go",
    "//projects/factory/v2/worker/review:goal.go",
    "//projects/factory/v2/worker/review:goal_prompt.go",
    "//projects/factory/v2/worker/review:verify.go",
    "//projects/factory/v2/worker/workflows:pr_review.go",
]

# TLC and everystate checks of the review of one PR (README.md). Each broken
# protocol must fail its invariant.
tla_spec_tests(
    name = "pr_review_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "pr_review.tla",
    tests = [
        {
            "name": "pr_review_test",
            "cfg": "pr_review.cfg",
        },
        {
            "name": "pr_review_live_test",
            "cfg": "pr_review_live.cfg",
        },
        {
            "name": "pr_review_goal_test",
            "cfg": "pr_review_goal.cfg",
        },
        # Non-vacuity: TLC must pass a PR after a turn without a report, and its
        # merge group.
        {
            "name": "pr_review_witness_test",
            "cfg": "pr_review_witness.cfg",
            "expect": "fail",
            "invariant": "NoRepairedPass",
            "size": "small",
            "stop_after": 30,
            "witness": True,
        },
    ] + [
        {
            "name": "pr_review_bug_%s_test" % bug,
            "cfg": "pr_review_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("fails_outage", "IdleIsCurrent"),
            ("silent_end", "IdleIsCurrent"),
            ("drops_input", "IdleIsCurrent"),
            ("sticky_close", "IdleIsCurrent"),
            ("undrained_end", "IdleIsCurrent"),
            ("polls_ci_only", "IdleIsCurrent"),
            ("misses_group", "IdleIsCurrent"),
            ("late_group", "IdleIsCurrent"),
            ("forgets_model", "PassIsEarned"),
            ("opens_gate", "PassIsEarned"),
            ("late_hold", "HoldShows"),
            ("blames_author", "ChangesHaveDefect"),
            ("stages_newer_input", "ReviewedOnce"),
            ("hold_rereviews", "ReviewedOnce"),
            ("misses_review", "ReviewedOnce"),
            ("forgets_turn", "ReviewedOnce"),
            ("unbounded_turns", "TurnsBounded"),
            ("skips_ci", "ChecksFirst"),
            ("trusts_record", "PassIsEarned"),
            ("skips_goal", "PassIsEarned"),
            ("stale_head", "TurnKept"),
            ("leaks_slot", "SlotFreed"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "pr_review_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
