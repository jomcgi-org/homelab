# gazelle:ignore

load("@rules_go//go:def.bzl", "go_library", "go_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//projects/factory/v2/seeds/evaluator:oracle.bzl", "locked_package")
load(":oracle.bzl", "oracle_layer")

# The evaluator of projects/factory/v2 has no network, so it cannot run Bazel. CI
# builds what the gates need, and //projects/factory/v2/seeds/evaluator carries it.

LINUX_AMD64 = [
    "@platforms//os:linux",
    "@platforms//cpu:x86_64",
]

SCAN = "projects/home-cluster/platform/substrate/egress-scan"

SCAN_LABEL = "//" + SCAN

SCAN_IMPORT = "github.com/jomcgi/homelab/" + SCAN

# The tests of CI again, because the layer cannot hold a target that is testonly.
# Bazel builds them and runs only the first ones.
go_library(
    name = "detecttest",
    srcs = [SCAN_LABEL + "/detect/detecttest:oracle_inputs"],
    importpath = SCAN_IMPORT + "/detect/detecttest",
    deps = [SCAN_LABEL + "/detect"],
)

[
    go_test(
        name = name + "_test",
        testonly = False,
        srcs = [package + ":oracle_tests"],
        embed = [lib],
        tags = ["manual"],
        deps = deps,
    )
    for name, package, lib, deps in [
        (
            "betterleaks",
            SCAN_LABEL + "/detect/betterleaks",
            SCAN_LABEL + "/detect/betterleaks",
            [
                ":detecttest",
                SCAN_LABEL + "/detect",
                "@com_github_betterleaks_betterleaks_v2//config",
                "@com_github_betterleaks_betterleaks_v2//scan",
            ],
        ),
        (
            "detect",
            SCAN_LABEL + "/detect",
            SCAN_LABEL + "/detect",
            [],
        ),
        (
            "egress-scan",
            SCAN_LABEL,
            SCAN_LABEL + ":egress-scan_lib",
            [
                ":detecttest",
                SCAN_LABEL + "/detect",
                SCAN_LABEL + "/detect/betterleaks",
                SCAN_LABEL + "/evaluator/cachegrind",
                "@com_github_betterleaks_betterleaks_v2//config",
                "@com_github_betterleaks_betterleaks_v2//report",
                "@com_github_betterleaks_betterleaks_v2//scan",
                "@com_github_envoyproxy_go_control_plane_envoy//config/core/v3:core",
                "@com_github_envoyproxy_go_control_plane_envoy//service/auth/v3:auth",
                "@com_github_envoyproxy_go_control_plane_envoy//type/v3:type",
                "@com_github_prometheus_client_golang//prometheus",
                "@org_golang_google_grpc//:grpc",
                "@org_golang_google_grpc//codes",
                "@org_golang_google_grpc//credentials/insecure",
                "@org_golang_google_protobuf//types/known/structpb",
            ],
        ),
        (
            "gitleaks",
            SCAN_LABEL + "/detect/gitleaks",
            SCAN_LABEL + "/detect/gitleaks",
            [
                ":detecttest",
                SCAN_LABEL + "/detect",
            ],
        ),
    ]
]

NAMES = [
    "betterleaks",
    "detect",
    "egress-scan",
    "gitleaks",
]

# The names of the tests that a candidate must keep.
[
    genrule(
        name = name + "_list",
        testonly = False,
        outs = [name + ".list"],
        cmd = "$(execpath %s_test) -test.list '^Test' | LC_ALL=C sort >$@ && test -s $@" % name,
        target_compatible_with = LINUX_AMD64,
        tools = [name + "_test"],
    )
    for name in NAMES
]

ORACLE_INPUTS = [
    "//projects/factory/v2/evaluation:cg_summary.py",
    SCAN_LABEL + ":oracle_inputs",
    SCAN_LABEL + "/detect:oracle_inputs",
    SCAN_LABEL + "/detect/betterleaks:oracle_inputs",
    SCAN_LABEL + "/detect/detecttest:oracle_inputs",
    SCAN_LABEL + "/detect/gitleaks:oracle_inputs",
    SCAN_LABEL + "/evaluator/cachegrind:oracle_inputs",
]

genrule(
    name = "oracle_sha256",
    srcs = ORACLE_INPUTS,
    outs = ["oracle.sha256"],
    cmd = "sha256sum %s | LC_ALL=C sort -k 2 >$@" % " ".join(["$(execpaths %s)" % i for i in ORACLE_INPUTS]),
)

# The compiled packages belong to these lines of go.mod.
genrule(
    name = "go_mod_pins",
    srcs = ["//:go.mod"],
    outs = ["go.mod.pins"],
    cmd = "grep -E '^go [0-9]|^\t[^ ]*/(betterleaks|gitleaks)/v[0-9]+ v' $< >$@ && test $$(wc -l <$@) = 3",
)

oracle_layer(
    name = "layer",
    candidate = [
        SCAN_IMPORT,
        SCAN_IMPORT + "/detect",
        SCAN_IMPORT + "/detect/betterleaks",
        SCAN_IMPORT + "/detect/detecttest",
        SCAN_IMPORT + "/detect/gitleaks",
    ],
    files = {
        "//projects/factory/v2/evaluation:cg_summary.py": "cg_summary.py",
        "gate": "gate",
        ":go_mod_pins": "go.mod.pins",
        ":oracle_sha256": "oracle.sha256",
    } | {name + "_list": name + ".list" for name in NAMES},
    target_compatible_with = LINUX_AMD64,
    tests = {name + "_test": name for name in NAMES},
    visibility = ["//projects/factory/v2/seeds/evaluator:__pkg__"],
)

# Valgrind as the image has it, so gate_test counts with the same version.
locked_package(
    name = "valgrind",
    contents = "@evaluator_seed_lock//:contents",
    package = "valgrind",
)

# Runs the gates of experiment.yaml on the sources of this commit.
sh_test(
    name = "gate_test",
    size = "large",
    srcs = ["gate_test.sh"],
    args = [
        "$(rootpath :layer)",
        "$(rootpath :valgrind)",
    ],
    data = ORACLE_INPUTS + [
        ":layer",
        ":valgrind",
        "//:go.mod",
        SCAN_LABEL + ":scan.go",
        SCAN_LABEL + "/detect:host.go",
        SCAN_LABEL + "/detect/betterleaks:betterleaks.go",
    ],
    target_compatible_with = LINUX_AMD64,
)
