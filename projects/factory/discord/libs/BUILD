load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")
load(":libs.bzl", "LIBS")

exports_files(
    [
        "house/house-1.css",
        "house/house-1.js",
        "house/house-2.css",
        "house/house-2.js",
        "house/house-3.css",
        "house/house-3.js",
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

# Every /_lib/ reference in the self-test page, a page of house-2, carries the
# sha384 of the shipped file. artifacts_test holds the tags and the hashes of the
# house-3 pages.
py_test(
    name = "sri_test",
    srcs = ["sri_test.py"],
    data = LIBS.values(),
    env = {
        "LIB_FILES": " ".join(["$(rootpath %s)" % label for label in LIBS.values()]),
        "LIB_NAMES": " ".join(LIBS.keys()),
        "PAGES": "$(rootpath :selftest/architecture.html)",
    },
)

bzl_library(
    name = "libs",
    srcs = ["libs.bzl"],
    visibility = ["//visibility:public"],
)
