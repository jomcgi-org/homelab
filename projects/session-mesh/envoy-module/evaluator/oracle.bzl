"""Offline Rust layers for the gates of experiment.yaml."""

load("@rules_rust//rust:rust_common.bzl", "rust_common")

_RUST = "@rules_rust//rust:toolchain_type"
_TRIPLE = "x86_64-unknown-linux-gnu"

def _opt_impl(_settings, _attr):
    return {"//command_line_option:compilation_mode": "opt"}

_opt = transition(
    implementation = _opt_impl,
    inputs = [],
    outputs = ["//command_line_option:compilation_mode"],
)

def _sysroot(files):
    """rustc, its libraries and the standard library, without the sanitizers and
    the second copy of LLVM."""
    out = {}
    for f in files:
        _, found, path = f.path.partition("/rust_toolchain/")
        if not found:
            continue
        target = path.startswith("lib/rustlib/%s/lib/" % _TRIPLE)
        if path == "bin/rustc" or (path.startswith("lib/") and path.count("/") == 1):
            out["rust/" + path] = f
        elif target and not f.basename.startswith("librustc-") and not f.basename.startswith("libLLVM"):
            out["rust/" + path] = f
    if "rust/bin/rustc" not in out:
        fail("the toolchain has no rust_toolchain/bin/rustc")
    return out

def _oracle_layer_impl(ctx):
    files = _sysroot(ctx.toolchains[_RUST].all_files.to_list()) if ctx.attr.include_rust else {}

    def add(path, f):
        if files.get(path, f) != f:
            fail("two files for", path)
        files[path] = f

    for group, deps in {"core": ctx.attr.core, "glue": ctx.attr.glue, "loom": ctx.attr.loom}.items():
        if not deps:
            continue
        externs = []
        for dep in deps:
            crate = dep[rust_common.crate_info]
            externs.append("%s=%s" % (crate.name, crate.output.basename))
            for f in [crate.output] + dep[rust_common.dep_info].transitive_crate_outputs.to_list():
                add("crates/" + f.basename, f)
        listing = ctx.actions.declare_file("%s_%s.externs" % (ctx.label.name, group))
        ctx.actions.write(listing, "".join([e + "\n" for e in externs]))
        add(group + ".externs", listing)
    for source in ctx.files.sources:
        add(source.short_path, source)
    for target, path in ctx.attr.files.items():
        add(path, target[DefaultInfo].files.to_list()[0])

    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join(["%s\t%s\n" % (f.path, path) for path, f in sorted(files.items())]))
    out = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    ctx.actions.run_shell(
        outputs = [out],
        inputs = depset([listing] + files.values()),
        arguments = [listing.path, out.path, ctx.attr.directory],
        # The files are links in some sandboxes, and the layer needs their bytes.
        command = """
set -euo pipefail
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
root=$stage/opt/$3
cut -f2 "$1" | xargs -d '\\n' dirname | sort -u | sed "s|^|$root/|" | xargs -d '\\n' mkdir -p
while IFS=$'\\t' read -r from to; do
  cp -L "$from" "$root/$to"
done <"$1"
tar -C "$stage" --sort=name --mtime=@1672560000 --mode=u=rwX,go=rX --owner=0 --group=0 --numeric-owner -cf - opt | gzip -n -6 >"$2"
""",
        mnemonic = "RustOracle",
        progress_message = "Packing %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

oracle_layer = rule(
    implementation = _oracle_layer_impl,
    doc = "Packs rustc, the third-party crates in opt mode and the prebuilt judges.",
    attrs = {
        "core": attr.label_list(cfg = _opt, providers = [rust_common.crate_info]),
        "directory": attr.string(default = "envoy-oracle"),
        "files": attr.label_keyed_string_dict(allow_files = True, doc = "A file and its path in the layer"),
        "glue": attr.label_list(cfg = _opt, providers = [rust_common.crate_info]),
        "include_rust": attr.bool(default = True, doc = "Include the compiler unless another layer provides it."),
        "loom": attr.label_list(cfg = _opt, providers = [rust_common.crate_info]),
        "sources": attr.label_list(allow_files = True, doc = "Source files to pack at their repository paths."),
    },
    toolchains = [_RUST],
)

def _locked_package_impl(ctx):
    prefix = ctx.attr.package + "-"
    found = [f for f in ctx.files.contents if f.basename.startswith(prefix) and f.extension == "apk"]
    if len(found) != 1:
        fail("want one package %s in the lock, found %s" % (ctx.attr.package, found))
    return [DefaultInfo(files = depset(found))]

locked_package = rule(
    implementation = _locked_package_impl,
    doc = "The .apk file of one package of an apko lock. It is a tar.gz.",
    attrs = {
        "contents": attr.label(allow_files = True, mandatory = True, doc = "The target contents of the lock"),
        "package": attr.string(mandatory = True),
    },
)
