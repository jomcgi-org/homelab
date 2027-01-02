"""Offline Lean 4 proof checks, certificates and executable tests."""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_shell//shell:sh_test.bzl", "sh_test")

_LEAN = "@lean4_linux_amd64//:bin/lean"
_CHECKER = "@lean4_linux_amd64//:bin/leanchecker"
_AUDITOR = "//bazel/lean:Audit.lean"
_TOOLS = [_LEAN, _CHECKER, _AUDITOR, "@lean4_linux_amd64//:toolchain"]
_CHECK = "//bazel/lean:lean_check.py"
_LAUNCHER = "//bazel/lean:lean_check.sh"

def _args(srcs, path):
    return [
        path % _CHECK,
        "--lean",
        path % _LEAN,
        "--checker",
        path % _CHECKER,
        "--auditor",
        path % _AUDITOR,
        "--package",
        native.package_name() or ".",
    ] + ["--src=" + path % src for src in srcs]

def _audit(root_module, theorems, metadata_json, type_lock, path):
    args = ["--root", root_module] + ["--theorem=" + t for t in theorems]
    if metadata_json:
        args += ["--metadata", path % metadata_json]
    if type_lock:
        args += ["--type-lock", path % type_lock]
    return args

def lean_proof_certificate(name, srcs, root_module, theorems, metadata_json = None, out = None, type_lock = None, **kwargs):
    """Build a JSON certificate for the named theorems in dependency-ordered srcs."""
    args = _args(srcs, "$(execpath %s)") + _audit(root_module, theorems, metadata_json, type_lock, "$(execpath %s)")
    native.genrule(
        name = name,
        srcs = srcs + [f for f in [metadata_json, type_lock] if f],
        outs = [out or name + ".json"],
        tools = _TOOLS + [_LAUNCHER, _CHECK],
        cmd = "$(execpath %s) %s --out $@" % (_LAUNCHER, " ".join([shell.quote(a) for a in args])),
        **kwargs
    )

def lean_proof_test(name, srcs, root_module, theorems, expect = "pass", data = [], metadata_json = None, type_lock = None, **kwargs):
    """Check the same proofs or require an explicit proof rejection."""
    sh_test(
        name = name,
        srcs = [_LAUNCHER],
        args = _args(srcs, "$(rootpath %s)") + _audit(root_module, theorems, metadata_json, type_lock, "$(rootpath %s)") + ["--expect", expect],
        data = [_CHECK] + _TOOLS + srcs + data + [f for f in [metadata_json, type_lock] if f],
        **kwargs
    )

def lean_run_test(name, srcs, main, driver = [], data = [], **kwargs):
    """Run main, or pass the Lean invocation to a test driver as its last arguments."""
    sh_test(
        name = name,
        srcs = [_LAUNCHER],
        args = _args(srcs, "$(rootpath %s)") + ["--run", main] + ["$(rootpath %s)" % item for item in driver],
        data = [_CHECK] + _TOOLS + srcs + driver + data,
        **kwargs
    )
