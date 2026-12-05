load("//bazel/tla:lint.bzl", "tla_spec_tests")

# Model checks of the packs in //bazel/tla/packs. Each pack has a clean
# config, a non-vacuity witness and one config for each broken protocol. Each
# check ends in about one second, inside a 30-second bound. The pack is a
# module from another package, as it is for a spec that uses it.

# pack: (witness invariant, [(broken config, invariant it must violate)])
_PACKS = {
    "GitHubPR": (
        "NoMergeAfterPush",
        [
            ("clear_all_passes", "FailedRunCanReport"),
            ("optional_eviction", "QueuedHeadHasPass"),
            ("keep_failed_queue", "FailedRunCanReport"),
            ("skip_failure", "FailedRunCanReport"),
            ("skip_removal", "QueuedHeadCanBeRemoved"),
            ("skip_stale_removal", "QueuedHeadCanBeRemoved"),
            ("skip_auto_approval", "PrCanAdvance"),
            ("skip_enqueue", "PrCanAdvance"),
            ("approval_binds_latest", "ApprovalNamesItsHead"),
            ("check_binds_latest", "PassNamesItsHead"),
            ("push_clears_hold", "HoldBlocksMerge"),
            ("stale_queue_entry", "MergedHeadGated"),
        ],
    ),
    "GoSqlAdvisoryLock": (
        "NoLeaseBesideIdleSession",
        [
            ("skip_checkout", "LockCanCheckout"),
            ("skip_release", "LockCanRelease"),
            ("bare_close", "IdleConnHoldsNoLock"),
            ("bare_close_stacked", "LockDepthAtMostOne"),
            ("bare_close_unacquirable", "LeaseAcquirableWhenUnowned"),
        ],
    ),
    "K8sController": (
        "NoSecondGenerationReady",
        [
            ("skip_create", "CtlCanReconcile"),
            ("skip_status", "CtlCanReconcile"),
            ("alias_already_exists", "AdoptedIsCurrent"),
            ("delete_without_uid", "AdoptedIsCurrent"),
            ("partial_status", "StatusConsistent"),
        ],
    ),
    "PostgresTx": (
        "NoDeduplicatedRetry",
        [
            ("stop_retries", "TxCanAdvance"),
            ("fresh_key_retry", "EffectAtMostOnce"),
            ("rpc_before_commit", "EffectImpliesCommitted"),
            ("split_commit", "CommittedHasJournal"),
        ],
    ),
    "SubstratePool": (
        "NoGoneChildPruned",
        [
            ("skip_prune", "PoolCanPrune"),
            ("skip_create", "PoolCanPrune"),
            ("skip_list", "PoolCanPrune"),
            ("prune_without_grace", "NoLostChild"),
            ("prune_without_grace_capacity", "CapacityRespected"),
            ("short_grace", "NoLostChild"),
        ],
    ),
}

[
    tla_spec_tests(
        name = "%s_lint_test" % pack,
        modules = ["//bazel/tla/packs:%s.tla" % pack],
        spec = "%sSelfTest.tla" % pack,
        tests = [
            {
                "name": "%s_test" % pack,
                "cfg": "%s.cfg" % pack,
                "size": "small",
                "stop_after": 30,
            },
            {
                "name": "%s_witness_test" % pack,
                "cfg": "%s_witness.cfg" % pack,
                "expect": "fail",
                "invariant": witness,
                "witness": True,
                "size": "small",
                "stop_after": 30,
            },
        ] + [
            {
                "name": "%s_bug_%s_test" % (pack, bug),
                "cfg": "%s_bug_%s.cfg" % (pack, bug),
                "expect": "fail",
                "invariant": invariant,
                "size": "small",
                "stop_after": 30,
            }
            for bug, invariant in bugs
        ],
    )
    for pack, (witness, bugs) in _PACKS.items()
]

# The linter's own tests read these files (//bazel/tla:lint_spec_test).
filegroup(
    name = "lint_inputs",
    srcs = glob([
        "*.cfg",
        "*.tla",
    ]),
    visibility = ["//bazel/tla:__pkg__"],
)
