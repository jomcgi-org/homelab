"""The Go SDK of the registered rules_go toolchain, as test data.

The pipeline test runs a planted `go test` reproduction, so it needs a `go`
binary with its GOROOT. The default output is the `go` binary. Its runfiles
hold the SDK sources and tools, so GOROOT is two directories up.
"""

def _go_sdk_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    files = depset(
        [sdk.go, sdk.root_file],
        transitive = [sdk.srcs, sdk.tools, sdk.headers, sdk.libs],
    )
    return [DefaultInfo(
        files = depset([sdk.go]),
        runfiles = ctx.runfiles(transitive_files = files),
    )]

go_sdk = rule(
    implementation = _go_sdk_impl,
    toolchains = ["@rules_go//go:toolchain"],
)
