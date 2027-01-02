# gazelle:ignore
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/lean:defs.bzl", "lean_proof_certificate", "lean_proof_test", "lean_run_test")
load("//bazel/tools/pytest:defs.bzl", "py_test")

filegroup(
    name = "anchors",
    srcs = [
        "//projects/clinical-calc/rust:src/local_anaesthetic.rs",
        "//projects/clinical-calc/rust:src/rational.rs",
    ],
)

sh_test(
    name = "spec_drift_test",
    size = "small",
    srcs = ["//bazel/lean:lean_check.sh"],
    args = ["$(rootpath spec_drift.py)"],
    data = [
        "spec-lock.json",
        "spec_drift.py",
        ":anchors",
    ],
)

py_library(
    name = "spec_drift_lib",
    srcs = ["spec_drift.py"],
    imports = ["."],
)

py_test(
    name = "spec_drift_unit_test",
    size = "small",
    srcs = ["spec_drift_unit_test.py"],
    deps = [":spec_drift_lib"],
)

MODEL = [
    "ClinicalCalc/Rational.lean",
    "ClinicalCalc/LocalAnaesthetic.lean",
]

PROOFS = MODEL + [
    "ClinicalCalc/Overflow.lean",
    "ClinicalCalc/Theorems.lean",
]

THEOREMS = ["ClinicalCalc.LocalAnaesthetic." + symbol for symbol in [
    "conservative_floor_safety",
    "exact_conservation",
    "commutativity",
    "monotonicity",
    "non_negativity",
    "dose_removal",
    "weight_domain",
    "zero_float_exactness",
    "i128_overflow_freedom",
]]

lean_proof_certificate(
    name = "proof_certificate",
    srcs = PROOFS,
    out = "proof-certificate.json",
    metadata_json = "theorems.json",
    root_module = "ClinicalCalc.Theorems",
    theorems = THEOREMS,
    type_lock = "types.json",
    visibility = ["//projects/clinical-calc:__subpackages__"],
)

lean_proof_test(
    name = "proofs_test",
    srcs = PROOFS,
    data = [":proof_certificate"],
    metadata_json = "theorems.json",
    root_module = "ClinicalCalc.Theorems",
    theorems = THEOREMS,
    type_lock = "types.json",
)

lean_run_test(
    name = "lean_wasm_differential_test",
    srcs = MODEL + ["ClinicalCalc/Oracle.lean"],
    driver = [
        "@nodejs_linux_amd64//:node_bin",
        "differential.mjs",
        "//projects/clinical-calc/rust:clinical_calc.wasm",
        "//projects/clinical-calc/rust:verification-bundle.json",
    ],
    main = "ClinicalCalc/Oracle.lean",
)
