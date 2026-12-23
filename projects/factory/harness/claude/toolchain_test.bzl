"""Tests of the Go module proxy's image layers."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load(":toolchain.bzl", "proxy_layers")

_SMALL = {"opt/go-proxy/example.com/m%d/@v" % i: 1000 for i in range(200)}

def _by_directory(layers):
    return {d: name for name, directories in layers.items() for d in directories}

def _new_module_impl(ctx):
    """A new module changes one shared layer and moves no other module."""
    env = unittest.begin(ctx)
    before = proxy_layers(_SMALL)
    after = proxy_layers(_SMALL | {"opt/go-proxy/example.com/new/@v": 1000})
    asserts.equals(env, 16, len(before))
    changed = [name for name in after if after[name] != before.get(name)]
    asserts.equals(env, 1, len(changed))
    moved = [d for d, name in _by_directory(before).items() if _by_directory(after)[d] != name]
    asserts.equals(env, [], moved)
    return unittest.end(env)

def _large_module_impl(ctx):
    """A large module is alone in a layer, and each module is in one layer."""
    env = unittest.begin(ctx)
    large = {
        "opt/go-proxy/github.com/!burnt!sushi/toml/@v": 5000001,
        "opt/go-proxy/google.golang.org/api/@v": 48000000,
    }
    layers = proxy_layers(_SMALL | large)
    asserts.equals(env, ["opt/go-proxy/github.com/!burnt!sushi/toml/@v"], layers["github.com_burntsushi_toml"])
    asserts.equals(env, ["opt/go-proxy/google.golang.org/api/@v"], layers["google.golang.org_api"])
    asserts.equals(env, 18, len(layers))
    placed = [d for directories in layers.values() for d in directories]
    asserts.equals(env, sorted(_SMALL | large), sorted(placed))
    return unittest.end(env)

_new_module_test = unittest.make(_new_module_impl)
_large_module_test = unittest.make(_large_module_impl)

def toolchain_test_suite(name):
    unittest.suite(name, _new_module_test, _large_module_test)
