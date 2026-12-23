# The Go package already owns the mcp target. Declare the Python generator
# separately so the contract test can import it by its standalone module name.
# gazelle:exclude generate_schemas.py
# gazelle:exclude output_schemas_test.py

load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@rules_go//go:def.bzl", "go_library", "go_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

go_library(
    name = "mcp",
    srcs = [
        "mcp.go",
        "tools.go",
    ],
    embedsrcs = ["output_schemas.json"],
    importpath = "github.com/jomcgi/homelab/projects/scotland-connector/internal/mcp",
    visibility = ["//projects/scotland-connector:__subpackages__"],
    deps = [
        "//projects/scotland-connector/internal/connector",
        "//projects/scotland-connector/internal/meter",
    ],
)

go_test(
    name = "mcp_test",
    srcs = [
        "mcp_test.go",
        "parity_test.go",
        "roadworks_test.go",
    ],
    embed = [":mcp"],
    deps = [
        "//projects/scotland-connector/internal/connector",
        "//projects/scotland-connector/internal/fixture",
        "//projects/scotland-connector/internal/httpapi",
        "//projects/scotland-connector/internal/meter",
        "//projects/scotland-connector/internal/walks",
        "@com_github_prometheus_client_golang//prometheus",
        "@com_github_prometheus_client_golang//prometheus/testutil",
    ],
)

py_library(
    name = "schema_generator",
    srcs = ["generate_schemas.py"],
    imports = ["."],
)

py_test(
    name = "output_schemas_test",
    srcs = ["output_schemas_test.py"],
    data = [
        "output_schemas.json",
        "//projects/scotland-connector/internal/httpapi:openapi.json",
    ],
    deps = [
        ":schema_generator",
        "@pip//jsonschema",
        "@pip//pytest",
    ],
)
