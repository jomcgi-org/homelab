# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Private chat: session, message and transcript for campaign members. The
# campaign app imports it lazily behind GRIMOIRE_CHAT_ENABLED, so this library
# depends on //projects/grimoire/api/grimoire and not the other way round.
# No binary or image serves app_campaign yet (only //projects/grimoire/corpus,
# which serves grimoire.app). The binary that serves app_campaign must list
# this target in its deps, or GRIMOIRE_CHAT_ENABLED=true fails at import.
# router_test's fresh-interpreter test covers that import path.
py_library(
    name = "grimoire_chat",
    srcs = glob(
        ["*.py"],
        exclude = [
            "*_test.py",
            "chat_fixture.py",
        ],
    ),
    imports = [".."],
    visibility = ["//projects/grimoire:__subpackages__"],
    deps = [
        "//projects/grimoire/api/auth",
        "//projects/grimoire/api/grimoire",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pydantic",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)

[
    py_test(
        name = name,
        srcs = [
            name + ".py",
            "chat_fixture.py",
            "//projects/grimoire/api/grimoire:sqlite_fixture.py",
        ],
        data = ["//projects/grimoire:ARCHITECTURE.md"] if name == "router_test" else [],
        deps = [
            ":grimoire_chat",
            "//projects/grimoire/api/auth",
            "//projects/grimoire/api/grimoire",
            "@pip//fastapi",
            "@pip//httpx",
            "@pip//pytest",
            "@pip//pytest_asyncio",
            "@pip//sqlmodel",
        ],
    )
    for name in [
        "inference_test",
        "retrieval_test",
        "router_test",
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
        ":grimoire_chat",
        "//projects/grimoire/api/grimoire",
        "@pip//pytest",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)
