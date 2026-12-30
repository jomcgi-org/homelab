# gazelle:exclude
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

package(default_visibility = ["//visibility:public"])

exports_files([
    "ate-remote-test.sh",
    "ci",
    "oci_push_layout.py",
    "source_ratchet.py",
])

py_library(
    name = "regression_probe",
    srcs = ["regression_probe.py"],
    imports = ["."],
)

py_test(
    name = "regression_probe_test",
    srcs = ["regression_probe_test.py"],
    deps = [
        ":regression_probe",
        "@pip//pytest",
    ],
)

py_library(
    name = "oci_push_layout_lib",
    srcs = ["oci_push_layout.py"],
    imports = ["."],
)

py_test(
    name = "oci_push_layout_test",
    srcs = ["oci_push_layout_test.py"],
    deps = [
        ":oci_push_layout_lib",
        "@pip//pytest",
    ],
)

py_library(
    name = "attest",
    srcs = ["attest.py"],
    imports = ["."],
)

py_test(
    name = "attest_test",
    srcs = ["attest_test.py"],
    data = ["ci"],
    target_compatible_with = ["@platforms//os:linux"],
    deps = [
        ":attest",
        "@pip//pytest",
    ],
)

py_test(
    name = "complete_validation_test",
    srcs = ["complete_validation_test.py"],
    data = [
        "ci",
        "//bazel/tools/format/invariants:check_invariants.py",
    ],
    target_compatible_with = ["@platforms//os:linux"],
    deps = ["@pip//pytest"],
)

py_library(
    name = "chart_version_guard_lib",
    srcs = ["chart_version_guard.py"],
    imports = ["."],
)

py_test(
    name = "chart_version_guard_test",
    srcs = ["chart_version_guard_test.py"],
    deps = [
        ":chart_version_guard_lib",
        "@pip//pytest",
    ],
)

py_library(
    name = "source_ratchet_lib",
    srcs = ["source_ratchet.py"],
    imports = ["."],
)

py_test(
    name = "source_ratchet_test",
    srcs = ["source_ratchet_test.py"],
    deps = [
        ":source_ratchet_lib",
        "@pip//pytest",
    ],
)

py_library(
    name = "test_source_reachability_lib",
    srcs = ["test_source_reachability.py"],
    imports = ["."],
)

py_test(
    # Keep the target name distinct from the test module. rules_python creates
    # a <target>.pytest_main package, which otherwise collides with a top-level
    # module named <target>.py during collection.
    name = "python_test_source_reachability_test",
    srcs = ["test_source_reachability_test.py"],
    deps = [
        ":test_source_reachability_lib",
        "@pip//pytest",
    ],
)

py_test(
    name = "shadow_checks_test",
    srcs = ["shadow_checks_test.py"],
    data = [
        "ate-remote-test.sh",
        "//:.github/workflows/pr-checks.yml",
        "//projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh:bazel-warm.sh",
        "//projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh:prune_external.py",
    ],
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

sh_test(
    name = "ci_test",
    srcs = ["ci_test.sh"],
    data = [
        "affected-targets.sh",
        "ci",
        "local-affected-test.sh",
        "ratchets.sh",
        "runner-resources.env",
        "//:buildbuddy.yaml",
        "//bazel/tools/git:check-commit-msg-ascii.sh",
    ],
)

sh_test(
    name = "ate_remote_test_test",
    srcs = ["ate_remote_test_test.sh"],
    data = ["ate-remote-test.sh"],
)

sh_test(
    name = "affected_targets_test",
    srcs = ["affected_targets_test.sh"],
    data = ["affected-targets.sh"],
)

sh_test(
    name = "registry_login_test",
    srcs = ["registry_login_test.sh"],
    data = [
        "registry-login.sh",
        "//:buildbuddy.yaml",
    ],
)

# Lives here because every chart release reads bazel/helm/BUILD.
sh_test(
    name = "mirror_cilium_images_test",
    srcs = ["mirror_cilium_images_test.sh"],
    data = ["//bazel/helm:mirror-cilium-images.sh"],
)

sh_test(
    name = "local_affected_test_test",
    srcs = ["local_affected_test_test.sh"],
    data = ["local-affected-test.sh"],
)

sh_test(
    name = "shared_runners_test",
    srcs = ["shared_runners_test.sh"],
    data = ["ratchets.sh"],
)

py_test(
    name = "pr_content_scan_test",
    srcs = ["pr_content_scan_test.py"],
    data = [
        "pr_content_scan.py",
        "//projects/jomcgi-site/posts:public_content.py",
    ],
    deps = ["@pip//pytest"],
)

py_library(
    name = "ci_profile_digest",
    srcs = ["ci_profile_digest.py"],
    imports = ["."],
)

py_test(
    name = "ci_profile_digest_test",
    srcs = ["ci_profile_digest_test.py"],
    data = [
        "ci_profile_files.txt",
        "ratchets.sh",
        "//:.github/workflows/pr-checks.yml",
    ],
    deps = [
        ":ci_profile_digest",
        "@pip//pytest",
    ],
)

py_test(
    name = "run_options_test",
    srcs = ["run_options_test.py"],
    data = ["//:bazel/remote.bazelrc"],
    env = {"REMOTE_BAZELRC": "$(rootpath //:bazel/remote.bazelrc)"},
    deps = ["@pip//pytest"],
)

py_test(
    name = "check_state_machines_test",
    srcs = [
        "check_state_machines.py",
        "check_state_machines_test.py",
    ],
    deps = ["@pip//pytest"],
)

# Reads the checkout index, including scripts outside Bazel packages.
sh_test(
    name = "shellcheck_test",
    srcs = ["shellcheck_test.sh"],
    args = [
        "$(rootpath shellcheck_test.sh)",
        "$(rootpath @multitool//tools/shellcheck)",
    ],
    data = ["@multitool//tools/shellcheck"],
    tags = [
        "external",
        "local",
    ],
)

sh_test(
    name = "shellcheck_test_test",
    srcs = ["shellcheck_test_test.sh"],
    args = [
        "$(rootpath shellcheck_test.sh)",
        "$(rootpath @multitool//tools/shellcheck)",
    ],
    data = [
        "shellcheck_test.sh",
        "@multitool//tools/shellcheck",
    ],
)
