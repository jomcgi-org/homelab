# Reusable TLA+ modules for hazards that repeat across the homelab code
# (README.md). A spec in any package names one in `modules`:
#
#   tlc_test(..., modules = ["//bazel/tla/packs:GoSqlAdvisoryLock.tla"])
#
# selftest/ model-checks each pack on its own.
exports_files(
    glob(["*.tla"]),
    visibility = ["//visibility:public"],
)

filegroup(
    name = "packs",
    srcs = glob(["*.tla"]),
    visibility = ["//visibility:public"],
)
