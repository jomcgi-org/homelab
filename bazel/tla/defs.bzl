"""tlc_test: model-check one TLA+ spec and config as a Bazel test.

The test runs //bazel/tla:tlc.sh with the vendored JRE and tla2tools.jar. It
is an ordinary test rule, so the affected-target walk selects it when the
spec, the config or the toolchain changes, and a cache hit skips a check whose
inputs did not change.

expect = "pass" needs an exhaustive clean run. expect = "fail" needs TLC to
report a violation, of `invariant` when given: a deliberately broken protocol
that the model must still catch. A run that stops at `stop_after` seconds or
exhausts the `heap` is INCOMPLETE and fails in both modes.
"""

load("@rules_shell//shell:sh_test.bzl", "sh_test")

_JAVA = "@temurin21_jre_linux_amd64//:bin/java"
_JRE = "@temurin21_jre_linux_amd64//:jre"
_JAR = "@tla2tools//file"

def tlc_test(
        name,
        spec,
        cfg,
        expect = "pass",
        invariant = "",
        modules = [],
        stop_after = 240,
        heap = "1536m",
        size = "medium",
        **kwargs):
    """Declares a TLC model-checking test.

    Args:
      name: test name.
      spec: the root .tla module.
      cfg: the TLC config.
      expect: "pass" or "fail".
      invariant: for expect = "fail", the invariant TLC must name as violated.
      modules: other .tla modules the spec extends or instances.
      stop_after: TLC wall-time bound in seconds; keep it below the test timeout.
      heap: Java heap for TLC.
      size: Bazel test size.
      **kwargs: other sh_test attributes, such as tags or timeout.
    """
    sh_test(
        name = name,
        size = size,
        srcs = ["//bazel/tla:tlc.sh"],
        args = [
            "$(rootpath %s)" % _JAVA,
            "$(rootpath %s)" % _JAR,
            "$(rootpath %s)" % spec,
            "$(rootpath %s)" % cfg,
            # Bazel drops empty args, so "-" stands for "none".
            "-",
            expect,
            invariant or "-",
        ] + ["$(rootpath %s)" % m for m in modules],
        data = [_JAVA, _JRE, _JAR, spec, cfg] + modules,
        env = {
            "TLC_HEAP": heap,
            "TLC_STOP_AFTER": str(stop_after),
        },
        **kwargs
    )

    tags = kwargs.pop("tags", [])
    spec_label = native.package_relative_label(spec)
    spec_path = "/".join([part for part in [spec_label.package, spec_label.name] if part])
    checker = "@everystate_linux_amd64//:everystate"
    sh_test(
        name = name + "_everystate",
        size = size,
        srcs = ["//bazel/tla:everystate.sh"],
        args = [
            "$(rootpath %s)" % checker,
            "$(rootpath %s)" % spec,
            "$(rootpath %s)" % cfg,
            expect,
            invariant or "-",
            str(stop_after),
        ] + ["$(rootpath %s)" % m for m in modules],
        tags = tags + [
            "tla-daily" if "manual" in tags else "tla-hourly",
            "tla-spec=" + spec_path,
        ],
        data = [checker, spec, cfg] + modules,
        **kwargs
    )
