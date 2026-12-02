"""Python binary entry points for Gazelle-generated targets."""

load("@aspect_rules_py//py/private/py_venv:defs.bzl", _py_venv_binary = "py_venv_binary")

def py_venv_binary(name, main = None, **kwargs):
    """Builds a venv binary, defaulting its entry point to its sole source."""
    if main == None:
        srcs = kwargs.get("srcs")
        if type(srcs) != "list" or len(srcs) != 1:
            fail("%s: set main explicitly unless srcs lists exactly one source" % name)
        main = srcs[0]
    _py_venv_binary(name = name, main = main, **kwargs)
