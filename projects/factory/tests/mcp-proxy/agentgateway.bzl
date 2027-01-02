"""Extract the tested executable and the digest of its parent image."""

def _agentgateway_binary_impl(ctx):
    index = ctx.path(ctx.attr.index)
    blobs = index.dirname.get_child("blobs").get_child("sha256")
    manifest = json.decode(ctx.read(index))["manifests"][0]
    layers = json.decode(ctx.read(blobs.get_child(manifest["digest"].split(":")[1])))["layers"]
    for layer in reversed(layers):
        blob = blobs.get_child(layer["digest"].split(":")[1])
        listing = ctx.execute(["tar", "tf", blob])
        if listing.return_code:
            fail(listing.stderr)
        members = [m for m in listing.stdout.splitlines() if m.split("/")[-1] == "agentgateway"]
        if members:
            if len(members) != 1:
                fail("ambiguous agentgateway executable: %s" % members)
            result = ctx.execute(["tar", "--no-same-owner", "-xf", blob, members[0]])
            if result.return_code:
                fail(result.stderr)
            path = members[0].lstrip("./")
            if path != "agentgateway":
                ctx.symlink(path, "agentgateway")
            ctx.file("digest", ctx.attr.digest, executable = False)
            ctx.file("BUILD.bazel", 'exports_files(["agentgateway", "digest"])\n')
            return
    fail("agentgateway missing from %s" % ctx.attr.digest)

agentgateway_binary = repository_rule(
    implementation = _agentgateway_binary_impl,
    attrs = {
        "digest": attr.string(mandatory = True),
        "index": attr.label(mandatory = True),
    },
)
