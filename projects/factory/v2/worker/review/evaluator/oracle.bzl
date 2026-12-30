"""The layer /opt/factory-eval: what the gates of experiment.yaml run."""

load("@rules_go//go:def.bzl", "GoArchive", "go_context", "go_rule")

_PURE = "@rules_go//go/config:pure"

def _pure_impl(_settings, _attr):
    return {_PURE: True}

# The gates link without a C compiler, so each archive must come without cgo.
_pure = transition(
    implementation = _pure_impl,
    inputs = [],
    outputs = [_PURE],
)

def _toolchain(sdk):
    """The go command, the compiler and the linker."""
    out = {"go/bin/go": sdk.go}
    for f in sdk.tools.to_list():
        if f.basename in ("compile", "link") and "/pkg/tool/" in f.path:
            out["go/pkg/tool/%s_%s/%s" % (sdk.goos, sdk.goarch, f.basename)] = f
    if len(out) != 3:
        fail("the toolchain has no compiler or no linker, only", out.keys())
    return out

def _oracle_layer_impl(ctx):
    go = go_context(ctx, maybe_needs_cc_toolchain = False)
    files = _toolchain(go.sdk)

    def add(path, f):
        if files.get(path, f) != f:
            fail("two files for", path)
        files[path] = f

    # A gate compiles the package itself from the tree of the candidate.
    package = ctx.attr.package[GoArchive]
    archives = depset(transitive = [package.transitive] + [dep[GoArchive].transitive for dep in ctx.attr.test_deps])
    for data in archives.to_list():
        if data.importpath == package.data.importpath:
            continue
        if data.importmap != data.importpath:
            fail("%s has the import map %s" % (data.importpath, data.importmap))
        add("deps/%s.a" % data.importpath, data.file)
        add("deps/%s.x" % data.importpath, data.export_file)
    for target, path in ctx.attr.files.items():
        add(path, target[DefaultInfo].files.to_list()[0])

    # The standard library is one directory, with cmd next to the packages.
    std = go.stdlib.libs.to_list()
    if len(std) != 1 or not std[0].is_directory:
        fail("the standard library is not one directory:", std)

    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join(["%s\t%s\n" % (f.path, path) for path, f in sorted(files.items())]))
    out = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    ctx.actions.run_shell(
        outputs = [out],
        inputs = depset([listing] + std + files.values()),
        arguments = [listing.path, "%s/%s_%s" % (std[0].path, go.mode.goos, go.mode.goarch), out.path],
        # The files are links in some sandboxes, and the layer needs their bytes.
        command = """
set -euo pipefail
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
root=$stage/opt/factory-eval
{
  cat "$1"
  (cd "$2" && find -L . -path ./cmd -prune -o -name '*.a' -print) | sed "s|^\\./\\(.*\\)|$2/\\1\\tstd/\\1|"
} >"$stage/files"
grep -q '\tstd/fmt\\.a$' "$stage/files"
cut -f2 "$stage/files" | xargs -d '\\n' dirname | sort -u | sed "s|^|$root/|" | xargs -d '\\n' mkdir -p
while IFS=$'\\t' read -r from to; do
  cp -L "$from" "$root/$to"
done <"$stage/files"
tar -C "$stage" --sort=name --mtime=@1672560000 --mode=u=rwX,go=rX --owner=0 --group=0 --numeric-owner -cf - opt | gzip -n -6 >"$3"
""",
        mnemonic = "FactoryEvalOracle",
        progress_message = "Packing %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

oracle_layer = go_rule(
    implementation = _oracle_layer_impl,
    cfg = _pure,
    doc = "Packs the Go toolchain, the archives that a package and its tests need, and the judge.",
    attrs = {
        "files": attr.label_keyed_string_dict(allow_files = True, doc = "A file and its path in the layer"),
        "package": attr.label(mandatory = True, providers = [GoArchive], doc = "The package that a gate compiles. The layer has only its dependencies"),
        "test_deps": attr.label_list(providers = [GoArchive], doc = "What only the tests of the package import"),
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
    },
)
