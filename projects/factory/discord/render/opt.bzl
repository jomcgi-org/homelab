"""Builds a binary with optimisation, also in a build without it."""

def _opt_impl(_settings, _attr):
    return {"//command_line_option:compilation_mode": "opt"}

_opt = transition(
    implementation = _opt_impl,
    inputs = [],
    outputs = ["//command_line_option:compilation_mode"],
)

def _opt_binary_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = out, target_file = ctx.executable.src, is_executable = True)
    return [DefaultInfo(executable = out, files = depset([out]))]

opt_binary = rule(
    implementation = _opt_binary_impl,
    doc = "The optimised build of a binary.",
    attrs = {
        "src": attr.label(cfg = _opt, executable = True, mandatory = True, doc = "The binary."),
    },
    executable = True,
)
