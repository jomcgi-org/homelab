"""intsec_toolchain_layers: the INTSEC audit's tools as image layers (HOME-235).

The audit sandbox reaches only the broker and github.com, so the image holds
what the harness runs:

- python.tar: CPython for musl at /opt/python, from python-build-standalone;
- go.tar: the Go release that go.mod names, at /usr/local/go;
- goproxy_layers: a Go module proxy directory at /opt/go-proxy for every module
  of go.mod's build list, in several layers. `go mod download` checks each
  module against go.sum. The sandbox fills its module cache from it with
  GOPROXY=file:///opt/go-proxy and no network.

Both downloads are pinned by sha256. The rule fails when go.mod names another
Go version than `go_version`. The proxy layers follow go.mod and go.sum, so
the image changes with them; a deployed image older than go.sum only makes a
reproduction that needs a newer module fail.
"""

# A module above this size has its own proxy layer. The others share a fixed
# number of layers, so an update uploads the layers of the changed modules. One
# layer for the whole proxy was 480 MB for each go.mod change (HOME-2107).
_OWN_LAYER_BYTES = 5000000
_SHARED_LAYERS = 16

_TAR = ["tar", "--sort=name", "--mtime=@0", "--owner=0", "--group=0", "--numeric-owner", "--format=gnu"]

def _run(rctx, cmd, env = {}, timeout = 1800):
    result = rctx.execute(cmd, environment = env, timeout = timeout)
    if result.return_code != 0:
        fail("intsec_toolchain_layers: %s failed:\n%s%s" % (cmd[0], result.stdout, result.stderr))
    return result.stdout

def _go_line(content):
    for line in content.splitlines():
        fields = [f for f in line.strip().split(" ") if f]
        if len(fields) == 2 and fields[0] == "go":
            return fields[1]
    return ""

def proxy_layers(sizes):
    """Assigns each module directory of the proxy to an image layer.

    The path of a module selects its shared layer, so a new module does not
    move the others.

    Args:
        sizes: dict of module directory to the bytes of its files.

    Returns:
        dict of layer name to its sorted module directories.
    """
    layers = {}
    for directory in sorted(sizes):
        if sizes[directory] > _OWN_LAYER_BYTES:
            name = directory.removeprefix("opt/go-proxy/").removesuffix("/@v").replace("/", "_").replace("!", "")
        else:
            name = "shared-%d" % (hash(directory) % _SHARED_LAYERS)
        layers.setdefault(name, []).append(directory)
    return layers

def _tar_proxy(rctx, stage):
    """Writes the proxy under `stage` as one tar file for each layer."""
    files = {}
    sizes = {}
    for line in _run(rctx, ["find", stage, "-type", "f", "-printf", "%s %P\\n"]).splitlines():
        size, _, path = line.partition(" ")
        directory = path.rpartition("/")[0]
        files.setdefault(directory, []).append(path)
        sizes[directory] = sizes.get(directory, 0) + int(size)

    _run(rctx, ["mkdir", "goproxy"])
    tars = []
    for name, directories in sorted(proxy_layers(sizes).items()):
        # Each layer lists the parent directories too, so it sets their mode.
        entries = {}
        for directory in directories:
            parts = directory.split("/")
            for i in range(len(parts)):
                entries["/".join(parts[:i + 1])] = True
            for path in files[directory]:
                entries[path] = True
        listing = "stage/lists/" + name
        rctx.file(listing, "".join(["./%s\n" % entry for entry in sorted(entries)]))
        tars.append("goproxy/%s.tar" % name)
        _run(rctx, _TAR + ["-C", stage, "-cf", tars[-1], "--no-recursion", "-T", str(rctx.path(listing))])

    # The order of $(rootpaths), which the image tests compare with the image.
    return sorted(tars)

def _impl(rctx):
    go_mod = rctx.path(rctx.attr.go_mod)
    go_sum = rctx.path(rctx.attr.go_sum)
    rctx.watch(go_mod)
    rctx.watch(go_sum)
    want = _go_line(rctx.read(go_mod))
    if want != rctx.attr.go_version:
        fail("intsec_toolchain_layers: go.mod names Go %s, the image pins %s: update go_version, go_sha256 and go_url" % (want, rctx.attr.go_version))

    rctx.download_and_extract(rctx.attr.go_url, output = "stage/go/usr/local", sha256 = rctx.attr.go_sha256)
    rctx.download_and_extract(rctx.attr.python_url, output = "stage/python/opt", sha256 = rctx.attr.python_sha256)

    # Every module of go.mod's build list, checked against go.sum.
    rctx.file("mod/go.mod", rctx.read(go_mod))
    rctx.file("mod/go.sum", rctx.read(go_sum))
    work = str(rctx.path("."))
    go = work + "/stage/go/usr/local/go/bin/go"
    env = {
        "HOME": work + "/home",
        "GOPATH": work + "/gopath",
        "GOMODCACHE": work + "/modcache",
        "GOCACHE": work + "/gocache",
        "GOTOOLCHAIN": "local",
        "GOFLAGS": "-mod=mod -modcacherw",
        "GOPROXY": "https://proxy.golang.org",
        "CGO_ENABLED": "0",
        "PATH": "/usr/bin:/bin",
    }
    rctx.report_progress("go mod download")
    _run(rctx, ["sh", "-c", 'cd mod && exec "$0" mod download', go], env = env)
    _run(rctx, ["mkdir", "-p", "stage/goproxy/opt"])
    _run(rctx, ["mv", "modcache/cache/download", "stage/goproxy/opt/go-proxy"])

    # Go's copy of the checksum database changes with each download, so it would
    # give its layers a new digest at each fetch. Go never reads it from a proxy
    # without a "supported" file.
    rctx.delete("stage/goproxy/opt/go-proxy/sumdb")
    _run(rctx, ["find", "stage/goproxy/opt/go-proxy", "-name", "*.lock", "-delete"])
    _run(rctx, ["find", "stage/goproxy/opt/go-proxy", "-name", "*.partial", "-delete"])
    _run(rctx, ["chmod", "-R", "a+rX,go-w", "stage"])

    for name in ["go", "python"]:
        _run(rctx, _TAR + ["-C", "stage/" + name, "-cf", name + ".tar", "."])
    goproxy = _tar_proxy(rctx, "stage/goproxy")
    for path in ["stage", "mod", "modcache", "gopath", "gocache", "home"]:
        rctx.delete(path)
    rctx.file("BUILD.bazel", """_USERS = [
    "@@//projects/factory/harness/claude:__pkg__",
    "@@//projects/factory/v2/seeds/claude:__pkg__",
    "@@//projects/factory/v2/seeds/codex:__pkg__",
    "@@//projects/factory/v2/seeds/replay-evaluator:__pkg__",
]

exports_files(
    ["go.tar", "python.tar"],
    visibility = _USERS,
)

filegroup(
    name = "goproxy_layers",
    srcs = %s,
    visibility = _USERS,
)
""" % json.encode_indent(goproxy))

intsec_toolchain_layers = repository_rule(
    implementation = _impl,
    attrs = {
        "go_mod": attr.label(allow_single_file = True),
        "go_sum": attr.label(allow_single_file = True),
        "go_version": attr.string(mandatory = True),
        "go_url": attr.string(mandatory = True),
        "go_sha256": attr.string(mandatory = True),
        "python_url": attr.string(mandatory = True),
        "python_sha256": attr.string(mandatory = True),
    },
)
