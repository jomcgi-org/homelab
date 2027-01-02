# gazelle:ignore

load("@aspect_rules_js//js:defs.bzl", "js_test")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@rules_rust//rust:defs.bzl", "rust_binary", "rust_library", "rust_shared_library", "rust_test")
load(":wasm.bzl", "wasm_module")

SPECS = "//projects/clinical-calc/specs"

PROOF_CERTIFICATE = "//projects/clinical-calc/lean:proof_certificate"

SRCS = glob(
    ["src/*.rs"],
    allow_empty = False,
)

# api_docs.rs embeds the example, and local_anaesthetic.rs embeds the schema.
COMPILE_DATA = [
    "src/local_anaesthetic.schema.json",
    "tests/new_calculator_example.rs",
]

# An overflow stops the program in every build. The engine also checks each operation.
RUSTC_FLAGS = ["-Coverflow-checks=on"]

rust_library(
    name = "clinical_calc",
    srcs = SRCS,
    compile_data = COMPILE_DATA,
    edition = "2021",
    # The invariants check about 230,000 cases, which is slow without it.
    rustc_flags = RUSTC_FLAGS + ["-Copt-level=2"],
)

rust_test(
    name = "unit_test",
    size = "small",
    crate = ":clinical_calc",
    rustc_flags = RUSTC_FLAGS + ["-Copt-level=2"],
)

# Runs every scenario of the specifications.
rust_test(
    name = "bdd_test",
    size = "small",
    srcs = ["tests/bdd_test.rs"],
    data = [SPECS],
    edition = "2021",
    env = {"FEATURE_FILES": "$(rootpaths %s)" % SPECS},
    rustc_flags = RUSTC_FLAGS,
    deps = [":clinical_calc"],
)

# Checks every invariant, and that each one finds a broken calculation.
rust_test(
    name = "invariants_test",
    size = "medium",
    srcs = ["tests/invariants_test.rs"],
    edition = "2021",
    rustc_flags = RUSTC_FLAGS,
    deps = [":clinical_calc"],
)

# Sends pseudo-random text, numbers and bytes from fixed seeds to each interface.
rust_test(
    name = "fuzz_test",
    size = "small",
    srcs = ["tests/fuzz_test.rs"],
    edition = "2021",
    rustc_flags = RUSTC_FLAGS + ["-Copt-level=2"],
    deps = [":clinical_calc"],
)

# The worked example of the developer documentation.
rust_test(
    name = "new_calculator_example_test",
    size = "small",
    srcs = ["tests/new_calculator_example.rs"],
    edition = "2021",
    rustc_flags = RUSTC_FLAGS,
    deps = [":clinical_calc"],
)

platform(
    name = "wasm32_unknown_unknown",
    constraint_values = [
        "@platforms//cpu:wasm32",
        "@platforms//os:none",
    ],
)

rust_shared_library(
    name = "clinical_calc_cdylib",
    srcs = SRCS,
    compile_data = COMPILE_DATA,
    crate_name = "clinical_calc",
    crate_root = "src/lib.rs",
    edition = "2021",
    rustc_flags = RUSTC_FLAGS + ["-Cstrip=symbols"],
    target_compatible_with = [
        "@platforms//cpu:wasm32",
        "@platforms//os:none",
    ],
)

# clinical_calc.wasm, for the web page.
wasm_module(
    name = "clinical_calc_wasm",
    src = ":clinical_calc_cdylib",
    out = "clinical_calc.wasm",
    visibility = ["//projects/clinical-calc:__subpackages__"],
)

build_test(
    name = "wasm_build_test",
    targets = [":clinical_calc_wasm"],
)

rust_binary(
    name = "generate_verification_bundle",
    srcs = ["src/bin/generate_verification_bundle.rs"],
    edition = "2021",
    rustc_flags = RUSTC_FLAGS,
    deps = [":clinical_calc"],
)

# A failed scenario, invariant or proof fails this build, so no page can show it as passed.
genrule(
    name = "verification_bundle",
    srcs = [
        PROOF_CERTIFICATE,
        SPECS,
    ],
    outs = ["verification-bundle.json"],
    cmd = "$(execpath :generate_verification_bundle) --proof-certificate $(execpath %s) $@ $(execpaths %s)" % (
        PROOF_CERTIFICATE,
        SPECS,
    ),
    tools = [":generate_verification_bundle"],
    visibility = ["//projects/clinical-calc:__subpackages__"],
)

# Loads clinical_calc.wasm and compares it with the bundle: the exported
# functions, the catalogue, the schemas and the answer for every scenario.
js_test(
    name = "wasm_smoke_test",
    size = "small",
    args = [
        "$(rootpath :clinical_calc.wasm)",
        "$(rootpath :verification-bundle.json)",
    ],
    data = [
        ":clinical_calc.wasm",
        ":verification-bundle.json",
    ],
    entry_point = "tests/wasm_smoke_test.mjs",
)

# Anchored by //projects/clinical-calc/lean:spec_drift_test.
exports_files(
    [
        "src/local_anaesthetic.rs",
        "src/rational.rs",
    ],
    visibility = ["//projects/clinical-calc/lean:__pkg__"],
)
