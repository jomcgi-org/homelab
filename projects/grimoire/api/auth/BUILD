# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Identity verification only. No platform persistence or routers.
py_library(
    name = "auth",
    srcs = glob(
        ["*.py"],
        exclude = ["*_test.py"],
    ),
    imports = [".."],
    visibility = ["//projects/grimoire:__subpackages__"],
    deps = [
        "@pip//cryptography",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//opentelemetry_api",
        "@pip//pyjwt",
        "@pip//starlette",
    ],
)

py_test(
    name = "plumbing_test",
    srcs = ["plumbing_test.py"],
    deps = [
        ":auth",
        "@pip//fastapi",
        "@pip//httpx",
        "@pip//pytest",
        "@pip//pytest_asyncio",
    ],
)

py_test(
    name = "verifier_test",
    srcs = ["verifier_test.py"],
    deps = [
        ":auth",
        "@pip//cryptography",
        "@pip//pyjwt",
        "@pip//pytest",
        "@pip//pytest_asyncio",
    ],
)
