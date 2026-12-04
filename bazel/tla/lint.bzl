"""tla_spec_lint_test: mechanical quality checks for one TLA+ spec package.

The test runs //bazel/tla:lint_spec (lint_spec.py) over a spec, its modules
and its TLC configs. The linter also needs the package's tlc_test
declarations: which configs must fail, which invariant each one names, and
which one is the non-vacuity witness. A macro cannot read other targets, so
the BUILD file keeps one list of test dicts and passes it to both.
tla_spec_tests does that in one call.

A test dict has these keys:

  name       tlc_test name
  cfg        TLC config
  expect     "pass" (default) or "fail"
  invariant  for expect = "fail", the invariant TLC must name as violated
  witness    True for the non-vacuity witness (default False)

tla_spec_tests passes any other key to tlc_test, such as size, tags or
stop_after.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tla:defs.bzl", "tlc_test")

_LINTER = "//bazel/tla:lint_spec"
_TEST_KEYS = ["name", "cfg", "expect", "invariant", "witness"]

def tla_spec_lint_test(
        name,
        spec,
        tests,
        cfgs = [],
        manifest = None,
        anchored_srcs = [],
        modules = [],
        bug_constant = "Bug",
        **kwargs):
    """Declares the lint test of one spec.

    Args:
      name: test name.
      spec: the root .tla module.
      tests: the test dicts of the spec's tlc_test targets (see the file doc).
      cfgs: TLC configs that no test dict names.
      manifest: tla-manifest.toml beside the spec. It turns on the citation
        checks.
      anchored_srcs: the files that the manifest anchors. Each file must be
        visible to this package.
      modules: other .tla modules the spec extends or instances.
      bug_constant: the constant that selects a broken protocol.
      **kwargs: other sh_test attributes, such as tags.
    """
    args = [
        "$(rootpath %s)" % _LINTER,
        "--spec=$(rootpath %s)" % spec,
        "--bug-constant=" + bug_constant,
    ]
    args += ["--module=$(rootpath %s)" % module for module in modules]
    args += ["--cfg=$(rootpath %s)" % cfg for cfg in cfgs]
    data = [_LINTER, spec] + modules + cfgs + anchored_srcs
    for test in tests:
        args.append("--test=$(rootpath %s),%s,%s,%s" % (
            test["cfg"],
            test.get("expect", "pass"),
            test.get("invariant", "") or "-",
            "witness" if test.get("witness", False) else "-",
        ))
        if test["cfg"] not in data:
            data.append(test["cfg"])
    if manifest:
        args.append("--manifest=$(rootpath %s)" % manifest)
        data.append(manifest)
    sh_test(
        name = name,
        size = "small",
        srcs = ["//bazel/tla:lint_spec_test.sh"],
        args = args,
        data = data,
        **kwargs
    )

def tla_spec_tests(
        name,
        spec,
        tests,
        modules = [],
        cfgs = [],
        manifest = None,
        anchored_srcs = [],
        bug_constant = "Bug"):
    """Declares one tlc_test for each test dict, and the lint over the list.

    Args:
      name: name of the lint test.
      spec: the root .tla module.
      tests: test dicts (see the file doc).
      modules: other .tla modules the spec extends or instances.
      cfgs: TLC configs that no test dict names.
      manifest: tla-manifest.toml beside the spec.
      anchored_srcs: the files that the manifest anchors.
      bug_constant: the constant that selects a broken protocol.
    """
    for test in tests:
        tlc_test(
            name = test["name"],
            spec = spec,
            cfg = test["cfg"],
            expect = test.get("expect", "pass"),
            invariant = test.get("invariant", ""),
            modules = modules,
            **{key: value for key, value in test.items() if key not in _TEST_KEYS}
        )
    tla_spec_lint_test(
        name = name,
        spec = spec,
        tests = tests,
        cfgs = cfgs,
        manifest = manifest,
        anchored_srcs = anchored_srcs,
        modules = modules,
        bug_constant = bug_constant,
    )
