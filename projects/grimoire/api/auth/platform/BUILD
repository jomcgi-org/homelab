# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Platform accounts: persistence and the private router. Only a private API
# process depends on it; //projects/grimoire/api/auth imports its service lazily.
py_library(
    name = "platform",
    srcs = glob(
        ["*.py"],
        exclude = ["*_test.py"],
    ),
    imports = ["../.."],
    visibility = ["//projects/grimoire:__subpackages__"],
    deps = [
        "//projects/grimoire/api/auth",
        "//projects/grimoire/api/grimoire",
        "@pip//fastapi",
        "@pip//pydantic",
        "@pip//pyjwt",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
        "@pip//starlette",
    ],
)

[
    py_test(
        name = name,
        srcs = [name + ".py"],
        data = ["//projects/grimoire:ARCHITECTURE.md"] if name == "routes_test" else [],
        deps = [
            ":platform",
            "//projects/grimoire/api/auth",
            "//projects/grimoire/api/grimoire",
            "@pip//cryptography",
            "@pip//fastapi",
            "@pip//httpx",
            "@pip//pyjwt",
            "@pip//pytest",
            "@pip//sqlmodel",
        ],
    )
    for name in [
        "browser_identity_test",
        "grimoire_test",
        "routes_test",
        "service_test",
    ]
]

py_test(
    name = "postgres_test",
    size = "medium",
    srcs = [
        "postgres_test.py",
        "//projects/grimoire/api/grimoire:postgres_fixture.py",
    ],
    data = ["@postgres_test//:postgres"],
    env = {"PYTEST_ADDOPTS": "-p grimoire.postgres_fixture"},
    target_compatible_with = [
        "@platforms//cpu:x86_64",
        "@platforms//os:linux",
    ],
    deps = [
        ":platform",
        "//projects/grimoire/api/auth",
        "//projects/grimoire/api/grimoire",
        "@pip//fastapi",
        "@pip//pytest",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)
