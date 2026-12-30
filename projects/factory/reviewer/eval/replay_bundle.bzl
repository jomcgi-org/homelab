"""Fetch the pinned replay trees during repository resolution, outside the actors."""

def _replay_bundle_impl(ctx):
    builder = ctx.path(ctx.attr._builder)
    cases = ctx.path(ctx.attr.cases)
    ctx.watch(builder)
    ctx.watch(cases)
    result = ctx.execute(
        ["python3", "-I", builder, cases, "replay-cases.bundle"],
        timeout = 600,
    )
    if result.return_code:
        fail("Cannot build the replay bundle: " + result.stderr)
    ctx.file("BUILD.bazel", 'exports_files(["replay-cases.bundle"], visibility = ["@@//projects/factory/reviewer/eval:__pkg__"])\n')

replay_bundle = repository_rule(
    implementation = _replay_bundle_impl,
    attrs = {
        "cases": attr.label(mandatory = True),
        "_builder": attr.label(default = "//projects/factory/reviewer/eval:make_bundle.py"),
    },
)
