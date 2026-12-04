"""tla_drift_test: the lock of a spec's manifest matches the anchored code.

The test runs `//bazel/tla:drift check` (drift.py) over one
tla-manifest.toml, its tla-manifest.lock.json and the anchored sources. It
uses no model checker and no analyzer: drift.py hashes the source text.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")

_DRIFT = "//bazel/tla:drift"

def tla_drift_test(
        name,
        manifest,
        lock,
        srcs,
        observe = False,
        **kwargs):
    """Declares the drift test of one manifest.

    Args:
      name: test name.
      manifest: tla-manifest.toml beside the spec.
      lock: tla-manifest.lock.json, written by `drift.py lock`.
      srcs: the anchored files, and the other source files of their
        directories. drift.py reads 1-hop callees from those. A callee whose
        file is not listed reads as changed.
      observe: True prints the drift and passes
        (docs/agents/evolution.md, "Start a new gate in observe mode").
        False fails on drift. A manifest or a lock that cannot be read fails
        in both modes.
      **kwargs: other sh_test attributes, such as tags.
    """
    args = ["$(rootpath %s)" % _DRIFT, "check"]
    if observe:
        args.append("--observe")
    args += [
        "--lock=$(rootpath %s)" % lock,
        "$(rootpath %s)" % manifest,
    ]
    sh_test(
        name = name,
        size = "small",
        # The launcher runs its arguments. It has no lint logic.
        srcs = ["//bazel/tla:lint_spec_test.sh"],
        args = args,
        data = [_DRIFT, manifest, lock] + srcs,
        **kwargs
    )
