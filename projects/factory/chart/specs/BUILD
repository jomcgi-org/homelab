load("//bazel/tla:drift.bzl", "tla_drift_test")
load("//bazel/tla:lint.bzl", "tla_spec_tests")

_ANCHORED_SRCS = ["//projects/factory/chart:files/semgrep_sync.py"]

# TLC and everystate checks of the INTSEC finding sync (README.md). This
# package keeps the model out of the published chart.
tla_spec_tests(
    name = "semgrep_sync_lint_test",
    anchored_srcs = _ANCHORED_SRCS,
    manifest = "tla-manifest.toml",
    spec = "semgrep_sync.tla",
    tests = [
        {
            "name": "semgrep_sync_test",
            "cfg": "semgrep_sync.cfg",
            "size": "small",
            "stop_after": 60,
        },
        # Non-vacuity: an alert goes out, a twin closes and the issue closes.
        {
            "name": "semgrep_sync_witness_test",
            "cfg": "semgrep_sync_witness.cfg",
            "expect": "fail",
            "invariant": "NoFullLife",
            "witness": True,
            "size": "small",
            "stop_after": 30,
        },
    ] + [
        # Each broken rule must fail the invariant it targets.
        {
            "name": "semgrep_sync_bug_%s_test" % bug,
            "cfg": "semgrep_sync_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
            "size": "small",
            "stop_after": 30,
        }
        for bug, invariant in [
            ("alert_first", "AlertNeedsIssue"),
            ("confirm_early", "AlertStaysOwed"),
            ("damage_stops_run", "CleanRunAlerts"),
            ("drop_unposted", "AlertStaysOwed"),
            ("error_stops_run", "CleanRunMirrors"),
            ("fixed_stays_silent", "CleanRunAlerts"),
            ("no_fsync", "AlertStaysOwed"),
            ("one_poll_closes", "CloseNeedsTwoPolls"),
            ("outage_stops_run", "CleanRunMirrors"),
            ("record_stops_run", "CleanRunMirrors"),
            ("retry_counts", "CloseNeedsTwoPolls"),
            ("send_once", "AlertStaysOwed"),
            ("stale_record", "CloseNeedsTwoPolls"),
            ("twins_stop_run", "CleanRunMirrors"),
        ]
    ],
)

# The lock (tla-manifest.lock.json) matches the anchored script. Observe mode:
# the test prints the drift and passes (docs/agents/evolution.md).
tla_drift_test(
    name = "semgrep_sync_drift_test",
    srcs = _ANCHORED_SRCS,
    lock = "tla-manifest.lock.json",
    manifest = "tla-manifest.toml",
    observe = True,
)

filegroup(
    name = "model_inputs",
    srcs = glob([
        "*.cfg",
        "*.tla",
    ]) + glob(
        [
            "*.json",
            "*.jsonl",
        ],
        allow_empty = True,
        exclude = ["tla-manifest.lock.json"],
    ),
    visibility = ["//projects/factory/chart:__pkg__"],
)

# The preflight audit parses this package in its own test.
filegroup(
    name = "fidelity_fixtures",
    srcs = [
        "BUILD",
        ":model_inputs",
    ],
    visibility = ["//projects/factory/preflight:__pkg__"],
)
