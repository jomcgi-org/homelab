load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude make_bundle.py
# gazelle:exclude make_fixtures.py
# gazelle:exclude make_holdout.py
# gazelle:exclude mandoline.py
# gazelle:exclude replay_runner.py
# gazelle:exclude score.py

FIXTURES = glob(["fixtures/*.json"])

py_test(
    name = "holdout_test",
    srcs = ["holdout_test.py"],
    data = [
        "make_bundle.py",
        "make_fixtures.py",
        "make_holdout.py",
        "replay_runner.py",
        "score.py",
    ],
)

py_test(
    name = "score_test",
    srcs = ["score_test.py"],
    data = [
        "cases.json",
        "rubrics.json",
        "score.py",
    ],
)

py_test(
    name = "replay_runner_test",
    srcs = ["replay_runner_test.py"],
    data = [
        "cases.json",
        "make_bundle.py",
        "replay_runner.py",
        "rubrics.json",
        "score.py",
    ] + FIXTURES,
    deps = ["@pip//pytest"],
)

exports_files(
    [
        "score.py",
    ],
    visibility = ["//projects/factory/connector/specs/escaped_defects:__pkg__"],
)

exports_files(
    ["experiment.yaml"],
    visibility = ["//projects/factory/v2:__subpackages__"],
)

# The candidate of an experiment can read these files. They have no answer.
exports_files(
    FIXTURES,
    visibility = ["//projects/factory/v2/worker/review/evaluator:__pkg__"],
)

# The judges of the live replay. turn-agent hides /var from the candidate and from
# the reviewer, and it runs the runner only when root owns each directory above it.
tar(
    name = "replay_oracle_layer",
    srcs = [
        "cases.json",
        "replay_runner.py",
        "rubrics.json",
        "score.py",
        "@review_replay_cases//:replay-cases.bundle",
    ],
    mtree = [
        ". type=dir mode=0755 uid=0 gid=0 time=1672560000",
        "./var type=dir mode=0755 uid=0 gid=0 time=1672560000",
        "./var/lib type=dir mode=0755 uid=0 gid=0 time=1672560000",
        "./var/lib/review-replay-oracle type=dir mode=0755 uid=0 gid=0 time=1672560000",
        "./var/lib/review-replay-oracle/cases.json type=file mode=0444 content=$(execpath cases.json) uid=0 gid=0 time=1672560000",
        "./var/lib/review-replay-oracle/holdout type=dir mode=0700 uid=65532 gid=65532 time=1672560000",
        "./var/lib/review-replay-oracle/replay-cases.bundle type=file mode=0444 content=$(execpath @review_replay_cases//:replay-cases.bundle) uid=0 gid=0 time=1672560000",
        "./var/lib/review-replay-oracle/rubrics.json type=file mode=0444 content=$(execpath rubrics.json) uid=0 gid=0 time=1672560000",
        "./var/lib/review-replay-oracle/runner type=file mode=0555 content=$(execpath replay_runner.py) uid=0 gid=0 time=1672560000",
        "./var/lib/review-replay-oracle/score.py type=file mode=0444 content=$(execpath score.py) uid=0 gid=0 time=1672560000",
    ],
    visibility = ["//projects/factory/v2/seeds/replay-evaluator:__pkg__"],
)

py_test(
    name = "mandoline_test",
    srcs = ["mandoline_test.py"],
    data = ["mandoline.py"],
    deps = ["@pip//pytest"],
)
