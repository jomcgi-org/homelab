load("@bazel_skylib//:bzl_library.bzl", "bzl_library")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# gazelle:exclude python_deps.py

load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_image_index", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load(":gazelle_tar.bzl", "gazelle_tar")
load(":multitool_tar.bzl", "multitool_tar")
load(":node_tar.bzl", "node_tar")
load(":python_tar.bzl", "python_tar")

# No bare `gazelle` from multitool here on purpose: multitool's gazelle is
# aspect-gazelle, which rewrites external Go deps to :go_default_library targets
# that do not exist in this repo. Instead, :gazelle_tar cross-compiles the
# repo's pure-Go //:gazelle_binary and ships it as /usr/bin/homelab-gazelle
# for bazel/sync/sync-all.sh (used with -repo_config generated from go.mod).
multitool_tar(
    name = "tools_tar",
    tools = [
        "argocd",
        "bb",
        "buildifier",
        "buildozer",
        "claude",
        "crane",
        "gh",
        "gofumpt",
        "helm",
        "kind",
        "op",
        "ruff",
        "shellcheck",
        "shfmt",
    ],
)

# Per-platform pure-Go homelab-gazelle binary tars.
# Creates :gazelle_tar_linux_amd64, :gazelle_tar_linux_arm64, :gazelle_tar_darwin_arm64
# each containing /usr/bin/homelab-gazelle for the target platform.
gazelle_tar(
    name = "gazelle_tar",
)

# Per-platform Node.js binary tars.
# Creates :node_tar_linux_amd64, :node_tar_linux_arm64, :node_tar_darwin_arm64
# each containing /usr/bin/node for the target platform.
node_tar(
    name = "node_tar",
    visibility = ["//:__subpackages__"],
)

# The pnpm and prettier layers set every time, owner, mode and the order, as
# layer_tar does: a layer that differs at each cache miss is pushed again.

# Package pnpm from the aspect_rules_js-managed @pnpm repo.
# pnpm is a JS script (cross-platform) that runs on Node.js.
# Places the package at /usr/local/lib/node_modules/pnpm/
# with a symlink at /usr/bin/pnpm for PATH discovery.
# pnpm is self-contained, not a single JS module
genrule(
    name = "pnpm_tar",
    srcs = ["@pnpm//:pkg"],
    outs = ["pnpm.tar"],
    cmd = """
        set -e
        WORK=$$(mktemp -d)
        DEST="$$WORK/usr/local/lib/node_modules/pnpm"
        mkdir -p "$$DEST"
        SRC_DIR=$$(echo '$(location @pnpm//:pkg)' | tr ' ' '\\n' | head -1)
        cp -rL "$$SRC_DIR/." "$$DEST/"
        chmod 755 "$$DEST/bin/pnpm.cjs"
        mkdir -p "$$WORK/usr/bin"
        ln -s "../local/lib/node_modules/pnpm/bin/pnpm.cjs" "$$WORK/usr/bin/pnpm"
        # One mode for all: a remote executor marks each input executable, and
        # a local run does not.
        tar --sort=name --mtime=@1672560000 --owner=0 --group=0 --numeric-owner \
            --mode=00755 --format=gnu -I "gzip -n" -cf $@ -C "$$WORK" .
        rm -rf "$$WORK"
    """,
)

# Package prettier + prettier-plugin-svelte (+ peer svelte) from the pnpm
# lockfile-managed npm packages. Plugins live next to prettier under
# /usr/local/lib/node_modules/; /usr/bin/prettier is a wrapper that sets
# NODE_PATH so require("prettier-plugin-svelte") from the repo config resolves
# without a full workspace node_modules tree (bootstrap / ci lint path). The
# wrapper derives the extraction root from argv[0], so it works
# from ~/.cache/homelab-tools-v2 rather than assuming installation at /.
# intentional multi-package node_modules for PATH prettier plugins
genrule(
    name = "prettier_tar",
    srcs = [
        "//:node_modules/prettier",
        "//:node_modules/prettier-plugin-svelte",
        "//:node_modules/svelte",
    ],
    outs = ["prettier.tar"],
    cmd = """
        set -e
        WORK=$$(mktemp -d)
        NM="$$WORK/usr/local/lib/node_modules"
        mkdir -p "$$NM" "$$WORK/usr/bin"

        copy_pkg() {
            local name="$$1"
            local locations="$$2"
            local dest="$$NM/$$name"
            mkdir -p "$$dest"
            local src
            src=$$(echo "$$locations" | tr ' ' '\\n' | grep "/$${name}$$" | head -1)
            if [[ -z "$$src" ]]; then
                src=$$(echo "$$locations" | tr ' ' '\\n' | grep "$${name}$$" | head -1)
            fi
            if [[ -z "$$src" || ! -d "$$src" ]]; then
                echo "ERROR: could not locate package dir for $$name in: $$locations" >&2
                exit 1
            fi
            cp -rL "$$src/." "$$dest/"
        }

        copy_pkg prettier '$(locations //:node_modules/prettier)'
        copy_pkg prettier-plugin-svelte '$(locations //:node_modules/prettier-plugin-svelte)'
        copy_pkg svelte '$(locations //:node_modules/svelte)'

        chmod 755 "$$NM/prettier/bin/prettier.cjs"
        cat > "$$WORK/usr/bin/prettier" << 'WRAPPER'
#!/usr/bin/env bash
# Resolve the extraction root from argv[0] so this
# works from ~/.cache/homelab-tools-v2 as well as from an image rooted at /.
ROOT="$$(cd "$$(dirname "$$0")/../.." && pwd)"
# Ensure plugins packaged next to prettier resolve from any config require().
export NODE_PATH="$$ROOT/usr/local/lib/node_modules$${NODE_PATH:+:$$NODE_PATH}"
if [[ -x "$$ROOT/usr/bin/node" ]]; then
  exec "$$ROOT/usr/bin/node" "$$ROOT/usr/local/lib/node_modules/prettier/bin/prettier.cjs" "$$@"
fi
exec "$$ROOT/usr/local/lib/node_modules/prettier/bin/prettier.cjs" "$$@"
WRAPPER
        chmod 755 "$$WORK/usr/bin/prettier"
        # One mode for all: a remote executor marks each input executable, and
        # a local run does not.
        tar --sort=name --mtime=@1672560000 --owner=0 --group=0 --numeric-owner \
            --mode=00755 --format=gnu -I "gzip -n" -cf $@ -C "$$WORK" .
        rm -rf "$$WORK"
    """,
    visibility = ["//projects/factory/v2/seeds:__pkg__"],
)

# Shim py_venv_binary that declares all monorepo pip deps.
# The binary itself does nothing — it exists solely so py_image_layer can
# package its transitive dependency tree (interpreter + stdlib + pip packages).
# Platform-conditional packages (e.g. pyobjc on macOS, dbus_fast on Linux)
# are handled by rules_python's platform-aware wheel resolution.
py_venv_binary(
    name = "python_deps",
    main = "python_deps.py",
    deps = [
        # keep
        "@pip//pyyaml",  # keep
    ],
)

# Per-platform Python runtime + pip deps tars.
# Creates :python_tar_linux_amd64, :python_tar_linux_arm64, :python_tar_darwin_arm64
# each containing py_image_layer tars (interpreter + stdlib + pip packages)
# for the target platform.
#
# NOTE: darwin_arm64 is experimental — py_image_layer was designed for Linux
# OCI container images and may not produce valid tars for macOS. If the
# darwin variant fails to build, the Linux variants are still usable.
python_tar(
    name = "python_tar",
    binary = ":python_deps",
)

oci_image(
    name = "image_linux_amd64",
    architecture = "amd64",
    os = "linux",
    tars = [
        ":tools_tar_linux_amd64",
        ":gazelle_tar_linux_amd64",
        ":node_tar_linux_amd64",
        ":python_tar_linux_amd64",
        ":pnpm_tar",
        ":prettier_tar",
    ],
)

oci_image(
    name = "image_linux_arm64",
    architecture = "arm64",
    os = "linux",
    tars = [
        ":tools_tar_linux_arm64",
        ":gazelle_tar_linux_arm64",
        ":node_tar_linux_arm64",
        ":python_tar_linux_arm64",
        ":pnpm_tar",
        ":prettier_tar",
    ],
)

oci_image(
    name = "image_darwin_arm64",
    architecture = "arm64",
    os = "darwin",
    tars = [
        ":tools_tar_darwin_arm64",
        ":gazelle_tar_darwin_arm64",
        ":node_tar_darwin_arm64",
        ":python_tar_darwin_arm64",
        ":pnpm_tar",
        ":prettier_tar",
    ],
)

oci_image_index(
    name = "image",
    images = [
        ":image_linux_amd64",
        ":image_linux_arm64",
        ":image_darwin_arm64",
    ],
)

# One tag per push: the timestamped build tag. The branch-name tag this used to
# carry under --define=CI=true is gone (see bazel/tools/oci/apko_image.bzl); it
# was also listed FIRST here, so head -1 handed helm values a branch name for
# this one image while every macro-built image got the timestamp.
expand_template(
    name = "image_stamped_tags",
    out = "image_stamped.tags.txt",
    stamp_substitutions = {
        "{STABLE_IMAGE_TAG}": "{{STABLE_IMAGE_TAG}}",
    },
    template = ["{STABLE_IMAGE_TAG}"],
)

oci_push(
    name = "image.push",
    image = ":image",
    remote_tags = "image_stamped_tags",
    repository = "ghcr.io/jomcgi/homelab/bazel/tools/image",
    visibility = ["//bazel/images:__pkg__"],
)

# The macros (go_image, apko_image, ...) emit a `.info` next to every `.push`.
# This is the one raw oci_push in the repo, so it needs one written out. No
# chart pins this image, but //bazel/images/digests:manifest requires an
# OciImageInfo for every pushable image: without it main's deploy could not
# tell whether this image changed, and would have to push it on every commit.
oci_image_info(
    name = "image.info",
    image = ":image",
    image_digest = ":image.digest",
    image_tags = "image_stamped.tags.txt",
    repository = "ghcr.io/jomcgi/homelab/bazel/tools/image",
    visibility = ["//visibility:public"],
)

# Unit tests verifying that the pip deps declared in python_deps.py are
# importable and the key public APIs are constructible.
py_test(
    name = "python_deps_test",
    srcs = ["python_deps_test.py"],
    deps = ["@pip//pyyaml"],
)

py_test(
    name = "tools_image_test",
    srcs = ["tools_image_test.py"],
    data = [
        ":gazelle_tar_darwin_arm64",
        ":gazelle_tar_linux_amd64",
        ":gazelle_tar_linux_arm64",
        ":node_tar_darwin_arm64",
        ":node_tar_linux_amd64",
        ":node_tar_linux_arm64",
        ":pnpm_tar",
        ":prettier_tar",
        ":tools_tar_darwin_arm64",
        ":tools_tar_linux_amd64",
        ":tools_tar_linux_arm64",
    ],
    deps = ["@pip//pytest"],
)

# These targets are selected explicitly by matching native CI hosts. Keeping
# their data platform-specific ensures the runtime smoke cannot accidentally
# execute the amd64 layer while claiming ARM64 coverage.
py_test(
    name = "tools_image_linux_arm64_test",
    srcs = ["tools_image_test.py"],
    data = [
        ":gazelle_tar_linux_arm64",
        ":node_tar_linux_arm64",
        ":pnpm_tar",
        ":prettier_tar",
        ":tools_tar_linux_arm64",
    ],
    env = {"TOOLS_IMAGE_RUNTIME_PLATFORM": "linux_arm64"},
    exec_properties = {"Arch": "arm64"},
    target_compatible_with = [
        "@platforms//cpu:aarch64",
        "@platforms//os:linux",
    ],
    deps = ["@pip//pytest"],
)

py_test(
    name = "tools_image_darwin_arm64_test",
    srcs = ["tools_image_test.py"],
    data = [
        ":gazelle_tar_darwin_arm64",
        ":node_tar_darwin_arm64",
        ":pnpm_tar",
        ":prettier_tar",
        ":tools_tar_darwin_arm64",
    ],
    env = {"TOOLS_IMAGE_RUNTIME_PLATFORM": "darwin_arm64"},
    target_compatible_with = [
        "@platforms//cpu:aarch64",
        "@platforms//os:macos",
    ],
    deps = ["@pip//pytest"],
)

bzl_library(
    name = "layer_tar",
    srcs = ["layer_tar.bzl"],
    visibility = ["//visibility:public"],
    deps = ["@aspect_bazel_lib//lib:tar"],
)

bzl_library(
    name = "multitool_tar",
    srcs = ["multitool_tar.bzl"],
    visibility = ["//visibility:public"],
    deps = [":layer_tar"],
)
