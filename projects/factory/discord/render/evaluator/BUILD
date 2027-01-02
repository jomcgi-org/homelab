# gazelle:ignore

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//projects/factory/v2/mutation-audit:audit.bzl", "mutation_audit_test")
load("//projects/factory/v2/seeds/evaluator:oracle.bzl", "locked_package", "oracle_layer")

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

filegroup(
    name = "unit_sources",
    srcs = [
        "chart_test.rs",
        "table_test.rs",
    ],
    visibility = ["//projects/factory/discord/render:__pkg__"],
)

genrule(
    name = "input_test_list",
    testonly = False,
    outs = ["input_test.list"],
    cmd = "$(execpath //projects/factory/discord/render:input_test) --list --format terse | sed -n 's/: test$$//p' | LC_ALL=C sort >$@ && test -s $@",
    target_compatible_with = LINUX_AMD64,
    tools = ["//projects/factory/discord/render:input_test"],
)

ORACLE_INPUTS = [
    "//projects/factory/v2/evaluation:cg_summary.py",
    "BUILD",
    "gate",
    "gate_test.sh",
    "microbench.rs",
    "renderer.rs",
    "//projects/factory/discord/render:oracle_inputs",
]

genrule(
    name = "oracle_sha256",
    srcs = ORACLE_INPUTS,
    outs = ["oracle.sha256"],
    cmd = "sha256sum %s | LC_ALL=C sort -k 2 >$@" % " ".join(["$(execpaths %s)" % i for i in ORACLE_INPUTS]),
)

oracle_layer(
    name = "layer",
    core = [
        "@discord_render_crates//:serde_json",
        "@discord_render_crates//:tiny_http",
    ],
    directory = "discord-render-oracle",
    files = {
        "//projects/factory/v2/evaluation:cg_summary.py": "cg_summary.py",
        "gate": "gate",
        "microbench.rs": "microbench.rs",
        "renderer.rs": "renderer.rs",
        ":input_test_list": "input_test.list",
        ":oracle_sha256": "oracle.sha256",
    },
    sources = ["//projects/factory/discord/render:oracle_sources"],
    target_compatible_with = LINUX_AMD64,
    visibility = ["//projects/factory/v2/seeds/evaluator:__pkg__"],
)

locked_package(
    name = "valgrind",
    contents = "@evaluator_seed_lock//:contents",
    package = "valgrind",
)

sh_test(
    name = "gate_test",
    size = "large",
    srcs = ["gate_test.sh"],
    args = [
        "$(rootpath :layer)",
        "$(rootpath :valgrind)",
    ],
    data = ORACLE_INPUTS + [
        ":layer",
        ":valgrind",
        "//projects/factory/discord/render:editable",
    ],
    target_compatible_with = LINUX_AMD64,
)

# The inventory pins edit counts and source positions. Experiment PRs can
# change both, but cannot update the inventory. Build it only for the audit.
genrule(
    name = "accepted",
    testonly = True,
    srcs = [
        "mutation-audit.json",
        "//projects/factory/discord/render:editable",
    ],
    outs = ["accepted.json"],
    cmd = """python3 - $(execpath //projects/factory/v2/mutation-audit:mutator) $(execpath mutation-audit.json) $(execpaths //projects/factory/discord/render:editable) >$@ <<'PY'
import json, subprocess, sys
_, mutator, inventory, *paths = sys.argv
with open(inventory) as source:
    files = json.load(source)["files"]
assert sorted(f["path"] for f in files) == sorted(paths)
accepted = []
for f in files:
    with open(f["path"], "rb") as source:
        edits = json.loads(subprocess.check_output([mutator, "rs"], stdin=source))
    counts = {"mutants": len(edits), "accepted": len(f["accepted"])}
    assert counts == f["counts"], (f["path"], counts)
    assert all(m["id"].startswith(f["path"] + ":") for m in f["accepted"])
    accepted.extend(f["accepted"])
json.dump(accepted, sys.stdout)
PY""",
    tags = ["manual"],
    target_compatible_with = LINUX_AMD64,
    tools = ["//projects/factory/v2/mutation-audit:mutator"],
)

mutation_audit_test(
    name = "mutation_audit_test",
    size = "enormous",
    srcs = ORACLE_INPUTS + ["//projects/factory/discord/render:editable"],
    accepted = ":accepted",
    contract = "//projects/factory/discord/render:experiment.yaml",
    format = "json",
    layer = ":layer",
    # Each edit rebuilds the test binary. A hung mutant uses up to 900 s.
    shard_count = 48,
    tags = ["manual"],
)
