# gazelle:ignore

genrule(
    name = "layer",
    srcs = [
        "kani-offline",
        "@kani_linux_amd64//file",
        "@kani_rustc_linux_amd64//file",
    ],
    outs = ["layer.tar.gz"],
    cmd = """
set -euo pipefail
stage=$$(mktemp -d)
trap 'rm -rf "$$stage"' EXIT
root=$$stage/opt/kani
release=kani-0.69.0
mkdir -p "$$root/bin" "$$root/$$release/toolchain"
cp -L $(location kani-offline) "$$root/bin/"
tar -xzf $(location @kani_linux_amd64//file) -C "$$root" \
  "$$release"/bin/{kani-driver,kani-compiler,cbmc,goto-cc,goto-instrument,kissat} \
  "$$release"/{lib,library,license-notes.txt,rustc-version,rust-toolchain-version}
tar -xzf $(location @kani_rustc_linux_amd64//file) -C "$$root/$$release/toolchain" \
  --strip-components=2 --wildcards 'rustc-beta-x86_64-unknown-linux-gnu/rustc/lib/libLLVM*' \
  'rustc-beta-x86_64-unknown-linux-gnu/rustc/lib/librustc_driver-*.so'
chmod 0755 "$$root/bin/kani-offline" "$$root/$$release/bin/"*
tar -C "$$stage" --sort=name --mtime=@1672560000 --mode=u=rwX,go=rX --owner=0 --group=0 --numeric-owner -cf - opt | gzip -n -6 >$@
""",
    target_compatible_with = [
        "@platforms//os:linux",
        "@platforms//cpu:x86_64",
    ],
    visibility = ["//visibility:public"],
)
