"""Run a contract's correctness checks with a packed evaluator layer."""

load("@rules_shell//shell:sh_test.bzl", "sh_test")

_PACKAGE = "//projects/factory/v2/mutation-audit"
_RUNNER = _PACKAGE + ":mutation-audit"
_MUTATOR = _PACKAGE + ":mutator"

def _manifest_impl(ctx):
    # The test runs in the runfiles tree. Stage only the named sources. The
    # runner, compilers and layer archives do not belong in each candidate.
    manifest = ctx.actions.declare_file(ctx.label.name + ".files")
    paths = {}
    for f in ctx.files.srcs:
        if f.short_path.startswith("../") or f.is_directory:
            fail("expected a repository file, got " + f.short_path)
        paths[f.short_path] = True
    ctx.actions.write(manifest, "".join([p + "\n" for p in sorted(paths.keys())]))
    return [DefaultInfo(
        files = depset([manifest]),
        runfiles = ctx.runfiles(files = [manifest] + ctx.files.srcs),
    )]

_manifest = rule(
    implementation = _manifest_impl,
    attrs = {"srcs": attr.label_list(allow_files = True)},
)

def mutation_audit_test(name, contract, layer, srcs, accepted = None, max_mutants = None, time_limit = None, format = "text", **kwargs):
    """Audit one offline contract. Pass gate_test's source inputs in srcs."""
    manifest = name + "_inputs"
    _manifest(
        name = manifest,
        testonly = True,
        srcs = depset(srcs + [contract] + ([accepted] if accepted else [])).to_list(),
    )
    args = [
        "$(rootpath %s)" % _RUNNER,
        "$(rootpath %s)" % _MUTATOR,
        "$(rootpath %s)" % layer,
        "$(rootpath :%s)" % manifest,
        "$(rootpath %s)" % contract,
        "--format=" + format,
    ]
    if accepted:
        args.append("--accepted=$(rootpath %s)" % accepted)
    if max_mutants != None:
        args.append("--max-mutants=" + str(max_mutants))
    if time_limit != None:
        args.append("--time-limit=" + time_limit)
    sh_test(
        name = name,
        size = kwargs.pop("size", "large"),
        srcs = [_PACKAGE + ":layer_test.sh"],
        args = args,
        data = [_RUNNER, _MUTATOR, layer, ":" + manifest, contract] + ([accepted] if accepted else []),
        target_compatible_with = ["@platforms//os:linux", "@platforms//cpu:x86_64"],
        **kwargs
    )
