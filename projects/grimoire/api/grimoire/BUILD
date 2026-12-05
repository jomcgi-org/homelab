# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "grimoire",
    srcs = glob(
        ["*.py"],
        exclude = [
            "*_test.py",
            "sqlite_fixture.py",
            "audience_matrix.py",
            "postgres_fixture.py",
        ],
    ),
    imports = [".."],
    deps = [
        "//projects/grimoire/api/auth",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pgvector",
        "@pip//psycopg",
        "@pip//psycopg_binary",
        "@pip//pydantic",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)

py_test(
    name = "audience_test",
    srcs = [
        "audience_matrix.py",
        "audience_test.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "browser_lane_test",
    srcs = [
        "browser_lane_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "//projects/grimoire/api/auth",
        "@pip//cryptography",
        "@pip//httpx",
        "@pip//pyjwt",
        "@pip//pytest",
    ],
)

py_test(
    name = "campaign_services_test",
    srcs = ["campaign_services_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "dice_test",
    srcs = ["dice_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "explore_test",
    srcs = [
        "explore_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "images_test",
    srcs = ["images_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "journal_test",
    srcs = ["journal_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "library_test",
    srcs = ["library_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "models_test",
    srcs = [
        "models_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "public_test",
    srcs = [
        "public_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "router_public_test",
    srcs = [
        "router_public_test.py",
        "sqlite_fixture.py",
    ],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "routes_test",
    srcs = [
        "routes_test.py",
        "sqlite_fixture.py",
    ],
    data = ["//projects/grimoire:ARCHITECTURE.md"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "search_test",
    srcs = ["search_test.py"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

py_test(
    name = "visibility_test",
    srcs = ["visibility_test.py"],
    data = ["reveal-projections.json"],
    deps = [
        ":grimoire",
        "@pip//httpx",
        "@pip//pytest",
    ],
)

# The Postgres tests load one plugin that starts PostgreSQL with pgvector.
[
    py_test(
        name = name,
        size = "medium",
        srcs = [
            name + ".py",
            "postgres_fixture.py",
        ],
        data = ["@postgres_test//:postgres"],
        env = {"PYTEST_ADDOPTS": "-p grimoire.postgres_fixture"},
        target_compatible_with = [
            "@platforms//cpu:x86_64",
            "@platforms//os:linux",
        ],
        deps = [
            ":grimoire",
            "@pip//httpx",
            "@pip//pytest",
        ],
    )
    for name in [
        "aliases_postgres_test",
        "postgres_fixture_test",
    ]
]
