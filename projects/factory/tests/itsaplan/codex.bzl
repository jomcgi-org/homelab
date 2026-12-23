"""Extracts the Codex CLI from the Codex harness image for the tracker reader test."""

_CODEX = "usr/local/bin/codex"

def _codex_binary_impl(ctx):
    index = ctx.path(ctx.attr.index)
    blobs = index.dirname.get_child("blobs").get_child("sha256")
    manifest = json.decode(ctx.read(index))["manifests"][0]
    layers = json.decode(ctx.read(blobs.get_child(manifest["digest"].split(":")[1])))["layers"]
    for layer in layers:
        blob = blobs.get_child(layer["digest"].split(":")[1])
        listing = ctx.execute(["tar", "tf", blob])
        if listing.return_code:
            fail(listing.stderr)
        members = [path for path in listing.stdout.split("\n") if path.lstrip("./") == _CODEX]
        if members:
            result = ctx.execute(["tar", "--no-same-owner", "-xf", blob] + members)
            if result.return_code:
                fail(result.stderr)
    ctx.file("BUILD.bazel", "exports_files(%s)" % repr([_CODEX]))

codex_binary = repository_rule(
    implementation = _codex_binary_impl,
    attrs = {"index": attr.label(mandatory = True)},
)
