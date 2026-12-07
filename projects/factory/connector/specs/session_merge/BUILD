load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = [
    "//projects/factory/connector/dispatch:github_facts.go",
    "//projects/factory/connector/dispatch:session_merge.go",
    "//projects/factory/connector/store:session_merge.go",
]

# invariant: HOME-1572-1
# TLC and everystate checks of the session merge healer (README.md). The CI
# bounds end in seconds; the large bound (about 2 min) is manual. Each broken
# protocol must fail its property.
tla_spec_tests(
    name = "session_merge_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "session_merge.tla",
    tests = [
        {
            "name": "session_merge_test",
            "cfg": "session_merge.cfg",
        },
        # Non-vacuity: TLC must reach a merge that only a periodic scan heals.
        {
            "name": "session_merge_witness_test",
            "cfg": "session_merge_witness.cfg",
            "expect": "fail",
            "invariant": "NoPeriodicHeal",
            "witness": True,
        },
        # Two issues, a scan every two passes. "manual" keeps it out of //...
        {
            "name": "session_merge_large_test",
            "cfg": "session_merge_large.cfg",
            "size": "large",
            "tags": ["manual"],
        },
    ] + [
        {
            "name": "session_merge_bug_%s_test" % bug,
            "cfg": "session_merge_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("no_scan", "MergedResolves"),
            ("ignore_activation", "NoDoneWhilePending"),
            ("ignore_human", "HumanUnchanged"),
            ("no_dedupe", "MovedOnce"),
            ("close_related", "RelatedUnchanged"),
            ("joe_any_author", "HumanUnchanged"),
            ("joe_protected", "SessionWorkCloses"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored Go code.
# Observe mode: the test prints the drift and passes. Exit rule
# (docs/agents/evolution.md): set observe = False after 10 PRs changed an
# anchored file, when each drift that the test printed named a change the
# model had to follow.
tla_drift_test(
    name = "session_merge_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)
