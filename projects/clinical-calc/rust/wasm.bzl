"""Builds a Rust shared library for WebAssembly from a build for another platform."""

def _wasm_impl(_settings, _attr):
    return {
        "//command_line_option:compilation_mode": "opt",
        "//command_line_option:platforms": str(Label("//projects/clinical-calc/rust:wasm32_unknown_unknown")),
    }

_wasm = transition(
    implementation = _wasm_impl,
    inputs = [],
    outputs = [
        "//command_line_option:compilation_mode",
        "//command_line_option:platforms",
    ],
)

def _wasm_module_impl(ctx):
    modules = [
        file
        for file in ctx.files.src
        if file.extension == "wasm"
    ]
    if len(modules) != 1:
        fail("%s must have one .wasm file, and it has %s" % (ctx.attr.src[0].label, modules))
    ctx.actions.symlink(output = ctx.outputs.out, target_file = modules[0])
    return [DefaultInfo(
        files = depset([ctx.outputs.out]),
        runfiles = ctx.runfiles([ctx.outputs.out]),
    )]

wasm_module = rule(
    implementation = _wasm_module_impl,
    doc = "The optimised wasm32-unknown-unknown build of a rust_shared_library.",
    attrs = {
        "out": attr.output(mandatory = True, doc = "The name of the .wasm file."),
        "src": attr.label(cfg = _wasm, mandatory = True, doc = "The rust_shared_library."),
    },
)
