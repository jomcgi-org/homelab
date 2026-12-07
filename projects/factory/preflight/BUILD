load("@aspect_rules_py//py:defs.bzl", "py_binary", "py_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# Preflight tools for the invariant agents (HOME-1438): standard library only,
# so an agent sandbox runs them with plain python3. See README.md.
# This BUILD file owns every target, so gazelle skips the package.
# gazelle:ignore

py_library(
    name = "preflight",
    # keep
    srcs = [
        "__init__.py",
        "fidelity_audit.py",
        "invariants.py",
        "preload_protocol.py",
        "surface_scan.py",
        "workers_ai.py",
    ],
    # The modules import each other as `preflight.<module>`.
    imports = [".."],
    visibility = ["//projects/factory:__subpackages__"],
)

[
    py_binary(
        name = tool,
        srcs = [tool + ".py"],  # keep
        main = tool + ".py",
        deps = [":preflight"],  # keep
    )
    for tool in [
        "fidelity_audit",
        "preload_protocol",
        "surface_scan",
    ]
]

py_test(
    name = "workers_ai_test",
    srcs = ["workers_ai_test.py"],  # keep
    # keep
    deps = [
        ":preflight",
        "@pip//pytest",
    ],
)

py_test(
    name = "invariants_test",
    srcs = ["invariants_test.py"],  # keep
    # keep
    data = [
        "//:INVARIANTS.yaml",
        "//:docs/templates/INVARIANTS.yaml",
        "//bazel/tools/format/document_bundles:INVARIANTS.yaml",
        "//bazel/tools/http:INVARIANTS.yaml",
        "//bazel/tools/python:INVARIANTS.yaml",
        "//projects/factory:INVARIANTS.yaml",
        "//projects/factory-landing:INVARIANTS.yaml",
        "//projects/factory-storyboard:INVARIANTS.yaml",
        "//projects/factory/connector/specs:README.md",
        "//projects/factory/kagent-postgres:INVARIANTS.yaml",
        "//projects/factory/reviewer:INVARIANTS.yaml",
        "//projects/home-cluster:INVARIANTS.yaml",
        "//projects/home-cluster/platform:INVARIANTS.yaml",
        "//projects/shared/helm/factory-library:INVARIANTS.yaml",
    ],
    # keep
    deps = [
        ":preflight",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "surface_scan_test",
    srcs = ["surface_scan_test.py"],  # keep
    # keep
    deps = [
        ":preflight",
        "@pip//pytest",
    ],
)

py_test(
    name = "preload_protocol_test",
    srcs = ["preload_protocol_test.py"],  # keep
    # keep
    deps = [
        ":preflight",
        "@pip//pytest",
    ],
)

py_test(
    name = "fidelity_audit_test",
    srcs = ["fidelity_audit_test.py"],  # keep
    data = ["//projects/factory/connector/specs:fidelity_fixtures"],  # keep
    # keep
    deps = [
        ":preflight",
        "@pip//pytest",
    ],
)
