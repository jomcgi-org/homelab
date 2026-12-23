"""Compile the hikes tests in the same Go package as the writer."""

load("@rules_go//go:def.bzl", "GoArchive", "GoInfo")

_Writer = provider(fields = ["library"])

def _writer_impl(_target, ctx):
    # Gazelle builds the command from one main library. Its import path and
    # dependencies let the tests use the writer's internal packages.
    [library] = ctx.rule.attr.embed
    return [_Writer(library = library)]

_writer = aspect(implementation = _writer_impl)

def _writer_test_library_impl(ctx):
    library = ctx.attr.binary[_Writer].library
    return [library[GoInfo], library[GoArchive]]

writer_test_library = rule(
    implementation = _writer_test_library_impl,
    attrs = {
        "binary": attr.label(mandatory = True, aspects = [_writer]),
    },
)
