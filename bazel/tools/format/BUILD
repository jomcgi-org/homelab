"""BUILD definition for the formatter binary

This is in its own package because it has so many loading-time symbols,
we don't want to trigger eager fetches of these for builds that don't want to run format.
"""

load("@aspect_rules_js//js:defs.bzl", "js_library")
load("@aspect_rules_lint//format:defs.bzl", "format_multirun")
load("@npm//:prettier/package_json.bzl", prettier = "bin")
load("@rules_multirun//:defs.bzl", "multirun")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("@rules_shell//shell:sh_test.bzl", "sh_test")

# gazelle:exclude
package(default_visibility = ["//:__subpackages__"])

# Hermetic tests for the migration-ordering guard (no git; base versions are
# overridden via MIGRATION_BASE_VERSIONS inside the test).
sh_test(
    name = "check_migration_ordering_test",
    srcs = ["check-migration-ordering_test.sh"],
    data = ["check-migration-ordering.sh"],
)

js_library(
    name = "prettierrc",
    srcs = ["prettier.config.cjs"],
    # Plugin + peer must be in runfiles so require("prettier-plugin-svelte")
    # from the config resolves under the hermetic prettier binary.
    deps = [
        "//:node_modules/prettier-plugin-svelte",
        "//:node_modules/svelte",
    ],
)

prettier.prettier_binary(
    name = "prettier",
    # Include this js_library and its dependencies in the runfiles (runtime dependencies)
    data = [":prettierrc"],
    # Allow the binary to be run outside bazel
    env = {"BAZEL_BINDIR": "."},
    fixed_args = [
        # `require` statements in the config file will be resolved relative to its location
        # Therefore to make it hermetic, prettier must be pointed at the copy of the config file
        # in the runfiles folder rather than the one in the source folder.
        "--config=\"$$JS_BINARY__RUNFILES\"/$(rlocationpath :prettierrc)",
        # default log level is "log" which spams on success
        # https://prettier.io/docs/en/cli.html#--log-level
        "--log-level=warn",
    ],
)

sh_binary(
    name = "prettier_parallel",
    srcs = ["prettier-parallel.sh"],
    data = [":prettier"],
)

sh_test(
    name = "prettier_parallel_test",
    srcs = ["prettier-parallel_test.sh"],
    args = ["$(rootpath prettier-parallel.sh)"],
    data = ["prettier-parallel.sh"],
)

# No Rust formatter here (#7082): omitting rust disables that language.
format_multirun(
    name = "format_code",
    go = "@aspect_rules_lint//format:gofumpt",
    javascript = ":prettier_parallel",
    python = "@aspect_rules_lint//format:ruff",
    shell = "@aspect_rules_lint//format:shfmt",
    starlark = "@buildifier_prebuilt//:buildifier",
)

sh_test(
    name = "format_code_test",
    srcs = ["format-code_test.sh"],
    args = ["$(rootpath :format_code.check)"],
    data = [":format_code.check"],
)

# aspect_rules_lint has no Svelte dialect; format tracked *.svelte via the same
# hermetic prettier (plugin loaded from :prettierrc).
sh_binary(
    name = "format_svelte",
    srcs = ["format-svelte.sh"],
    data = [":prettier_parallel"],
)

# Pure-script doc/config generators share one list with ci regen.
# Bazel-backed Go stub copies run separately after this parallel format batch.
sh_binary(
    name = "run_generators",
    srcs = ["run-generators.sh"],
)

multirun(
    name = "format",
    commands = [
        ":run_generators",
        ":format_code",
        ":format_svelte",
        "//:gazelle",
    ],
    jobs = 10,
)

# Atlas migration checksum validator — used by sh_test targets in chart BUILD files
exports_files(["validate-atlas-sum.sh"])

# Real-helper regression coverage in helm_deps/check_helm_deps_test.py.
exports_files(["sync-helm-deps.sh"])
