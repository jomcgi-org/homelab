"""Check that a toolchain pin edit also changes the model archive request."""

import ast
import os
from pathlib import Path
from types import SimpleNamespace


def test_model_follows_toolchain_pin():
    module = ast.parse(Path(os.environ["MODULE_FILE"]).read_text())
    overrides = []
    archives = []
    namespace = {
        "CPYTHON_URL": "next-release/{}.tar.gz",
        "CPYTHON_SHA256": {"x86_64-unknown-linux-gnu": "a" * 64},
        "python": SimpleNamespace(
            single_version_platform_override=lambda **args: overrides.append(args)
        ),
        "http_file": lambda **args: archives.append(args),
    }
    # Evaluate just the two pin consumers with a replacement URL and checksum.
    for statement in module.body:
        if not isinstance(statement, ast.Expr):
            continue
        expression = ast.unparse(statement.value)
        if "python.single_version_platform_override(" in expression or (
            expression.startswith("http_file(")
            and "'factory_model_python'" in expression
        ):
            eval(
                compile(ast.Expression(statement.value), "MODULE.bazel", "eval"),
                namespace,
            )

    toolchain = next(
        row for row in overrides if row["platform"] == "x86_64-unknown-linux-gnu"
    )
    (archive,) = archives
    assert (
        toolchain["urls"]
        == archive["urls"]
        == ["next-release/x86_64-unknown-linux-gnu.tar.gz"]
    )
    assert toolchain["sha256"] == archive["sha256"] == "a" * 64
