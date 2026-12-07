# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")

# Test-only helpers. A package boundary keeps them out of the library glob.
# A test that uses them also depends on the grimoire library.
py_library(
    name = "testing",
    testonly = True,
    srcs = glob(["*.py"]),
    imports = ["../.."],
    visibility = ["//projects/grimoire/api/grimoire:__pkg__"],
    deps = [
        "//projects/grimoire/api/auth",
        "@pip//fastapi",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)
