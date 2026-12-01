"Allow rules_python gazelle to generate a macro that runs pytest as the main"

load("@aspect_rules_py//py:defs.bzl", _py_test = "py_test")

def py_test(name, deps = [], **kwargs):
    # rules_py appends its generated main to deps, and that main imports pytest.
    runner_deps = list(deps)
    if "@pip//pytest" not in runner_deps:
        runner_deps.append("@pip//pytest")

    _py_test(
        name = name,
        deps = runner_deps,
        pytest_main = True,
        **kwargs
    )
