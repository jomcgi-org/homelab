"""Builds a target and all its dependencies with `-c opt`."""

def _opt_impl(_settings, _attr):
    return {"//command_line_option:compilation_mode": "opt"}

_opt = transition(
    implementation = _opt_impl,
    inputs = [],
    outputs = ["//command_line_option:compilation_mode"],
)

def _optimized_impl(ctx):
    files = ctx.attr.src[0][DefaultInfo].files
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

optimized = rule(
    implementation = _optimized_impl,
    doc = "The files of src. rustc_flags of src would not reach the third-party crates.",
    attrs = {"src": attr.label(cfg = _opt, mandatory = True)},
)
