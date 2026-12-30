"""The layer /opt/egress-scan-oracle: what the gates of experiment.yaml run."""

load("@rules_go//go:def.bzl", "GoArchive", "go_context", "go_rule")

_PURE = "@rules_go//go/config:pure"
_GC_GOOPTS = "@rules_go//go/config:gc_goopts"

def _compact_impl(_settings, _attr):
    # The image of egress-scan is also built without cgo. The debug information
    # adds 15 MB to the packed layer, and it does not change the code.
    return {_PURE: True, _GC_GOOPTS: ["-dwarf=false"]}

_compact = transition(implementation = _compact_impl, inputs = [], outputs = [_PURE, _GC_GOOPTS])

def _oracle_layer_impl(ctx):
    go = go_context(ctx, go_context_data = ctx.attr._go_context_data)
    files = {}

    def add(path, f):
        if files.get(path, f) != f:
            fail("two files for", path)
        files[path] = f

    for f in go.sdk.tools.to_list():
        if f.basename in ("compile", "link") and "/pkg/tool/" in f.path:
            add("tool/" + f.basename, f)
    if "tool/compile" not in files or "tool/link" not in files:
        fail("the Go SDK has no compiler or no linker")

    # A test binary of CI names all packages that the gate needs. The gate builds
    # the packages of ctx.attr.candidate and the test binaries itself.
    archives = {}
    for test, name in ctx.attr.tests.items():
        archive = test[GoArchive]
        add(name + "_main.go", archive.data.srcs[0])
        for data in archive.transitive.to_list():
            if data.importmap == archive.data.importmap:
                continue

            # The external test package of each test has no file, so it is no
            # candidate, but the main package imports it.
            if data.importmap in ctx.attr.candidate:
                continue
            if archives.get(data.importmap, data).file != data.file:
                fail("two archives for", data.importmap)
            archives[data.importmap] = data

    # The compiler reads the export data (.x) and the linker the code (.a).
    imports, links = [], []
    for number, path in enumerate(sorted(archives)):
        data = archives[path]
        if data.importpath != path:
            imports.append("importmap %s=%s" % (data.importpath, path))
        for ext, f, config in (("x", data.export_file, imports), ("a", data.file, links)):
            add("pkg/%d.%s" % (number, ext), f)
            config.append("packagefile %s=@/pkg/%d.%s" % (path, number, ext))
    for name, lines in {"compile.cfg": imports, "link.cfg": links}.items():
        config = ctx.actions.declare_file("%s_%s" % (ctx.label.name, name))
        ctx.actions.write(config, "".join([line + "\n" for line in lines]))
        add(name, config)

    env = ctx.actions.declare_file(ctx.label.name + "_goenv")
    ctx.actions.write(env, "".join([
        "export %s='%s'\n" % (name, go.env.get(name, ""))
        for name in ("GOARCH", "GOOS", "GOAMD64", "GOEXPERIMENT", "GOFIPS140")
        if go.env.get(name)
    ]))
    add("goenv", env)
    for target, path in ctx.attr.files.items():
        add(path, target[DefaultInfo].files.to_list()[0])

    [std] = go.stdlib.libs.to_list()
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join(["%s\t%s\n" % (f.path, path) for path, f in sorted(files.items())]))
    out = ctx.actions.declare_file(ctx.label.name + ".tar.gz")
    ctx.actions.run_shell(
        outputs = [out],
        inputs = depset([listing, std] + files.values()),
        arguments = [listing.path, std.path, out.path],
        # The files are links in some sandboxes, and the layer needs their bytes.
        command = """
set -euo pipefail
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
root=$stage/opt/egress-scan-oracle
cut -f2 "$1" | xargs -d '\\n' dirname | sort -u | sed "s|^|$root/|" | xargs -d '\\n' mkdir -p
while IFS=$'\\t' read -r from to; do
  cp -L "$from" "$root/$to"
done <"$1"
cp -rL "$2"/linux_amd64 "$root/std"
rm -rf "$root/std/cmd"
(cd "$root/std" && find . -name '*.a' | LC_ALL=C sort | sed -E 's|^\\./(.*)\\.a$|packagefile \\1=@/std/\\1.a|') >"$stage/std.cfg"
test -s "$stage/std.cfg"
chmod u+w "$root/compile.cfg" "$root/link.cfg"
cat "$stage/std.cfg" >>"$root/compile.cfg"
cat "$stage/std.cfg" >>"$root/link.cfg"
tar -C "$stage" --sort=name --mtime=@1672560000 --mode=u=rwX,go=rX --owner=0 --group=0 --numeric-owner -cf - opt | gzip -n -6 >"$3"
""",
        mnemonic = "EgressScanOracle",
        progress_message = "Packing %{label}",
    )
    return [DefaultInfo(files = depset([out]))]

oracle_layer = go_rule(
    implementation = _oracle_layer_impl,
    cfg = _compact,
    doc = "Packs the Go compiler and linker, the compiled packages below the candidate and the judges.",
    attrs = {
        "candidate": attr.string_list(doc = "The import paths that the gate compiles from the tree"),
        "files": attr.label_keyed_string_dict(allow_files = True, doc = "A file and its path in the layer"),
        "tests": attr.label_keyed_string_dict(providers = [GoArchive], doc = "A test binary and its name in the gate"),
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
    },
)
