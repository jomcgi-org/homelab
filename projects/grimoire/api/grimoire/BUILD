# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")

py_library(
    name = "grimoire",
    srcs = glob(
        ["*.py"],
        exclude = [
            "*_test.py",
            "sqlite_fixture.py",
            "audience_matrix.py",
        ],
    ),
    imports = [".."],
    deps = [
        "@pip//pgvector",
        "@pip//psycopg",
        "@pip//psycopg_binary",
        "@pip//sqlalchemy",
        "@pip//sqlmodel",
    ],
)
