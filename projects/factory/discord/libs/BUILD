load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":libs.bzl", "LIBS")

exports_files(
    [
        "house/house-1.css",
        "house/house-1.js",
        "house/house-2.css",
        "house/house-2.js",
        "selftest/architecture.html",
    ],
    visibility = [
        "//projects/factory/connector/image:__pkg__",
        "//projects/factory/discord/artifacts:__pkg__",
        "//projects/factory/discord/gate:__pkg__",
    ],
)

# The hashes of the house fonts, for a site that keeps its own copy of a file.
exports_files(
    ["sri_test.py"],
    visibility = ["//projects/jomcgi-site/web:__pkg__"],
)

PAGES = [
    "//projects/factory/discord/libs:selftest/architecture.html",
    "//projects/factory/discord/artifacts:template.html",
    "//projects/factory/discord/artifacts:examples/comparison.html",
    "//projects/factory/discord/artifacts:examples/explainer.html",
    "//projects/factory/discord/artifacts:examples/report.html",
]

# Every /_lib/ reference in the pages carries the sha384 of the shipped file.
py_test(
    name = "sri_test",
    srcs = ["sri_test.py"],
    # The self-test page is in both lists.
    data = [page for page in PAGES if page not in LIBS.values()] + LIBS.values(),
    env = {
        "LIB_FILES": " ".join(["$(rootpath %s)" % label for label in LIBS.values()]),
        "LIB_NAMES": " ".join(LIBS.keys()),
        "PAGES": " ".join(["$(rootpath %s)" % page for page in PAGES]),
    },
)

bzl_library(
    name = "libs",
    srcs = ["libs.bzl"],
    visibility = ["//visibility:public"],
)
