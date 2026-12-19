"wolfi_image - single-platform amd64 Wolfi OCI images (Tier 1 shared base or Tier 2 per-image apko)"

load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@bazel_skylib//rules:build_test.bzl", "build_test")
load("@rules_apko//apko:defs.bzl", _apko_image = "apko_image")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_push")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/oci:oci_run.bzl", "oci_run")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")

def wolfi_image(
        name = "image",
        base = None,
        config = None,
        contents = None,
        tars = [],
        entrypoint = None,
        cmd = None,
        env = None,
        workdir = None,
        user = None,
        repository = None,
        visibility = ["//bazel/images:__pkg__"],
        enable_build_test = False,
        digest_visibility = None):
    """Create a single-platform amd64 Wolfi OCI image.

    Supports two tiers:
    - Tier 1 (`base`): layer `tars` and OCI config onto a shared pre-transitioned
      Wolfi base target (e.g. `//bazel/images/bases:static`, `:busybox`, `:python3.13`).
    - Tier 2 (`config` + `contents`): build a per-image amd64 apko base, transition
      it to `linux_amd64`, layer `tars` and OCI config on top, and register a lock
      verification test.

    Args:
        name: Target name of the image. Defaults to `"image"`.
        base: Tier 1 shared base target (mutually exclusive with `config`/`contents`).
        config: Tier 2 per-image apko YAML config file.
        contents: Tier 2 per-image apko lock contents target (e.g. `@my_lock//:contents`).
        tars: Optional list of tar layers to add on top of the base.
        entrypoint: Optional OCI entrypoint list. Omit (`None`) to inherit from base.
        cmd: Optional OCI cmd list. Omit (`None`) to inherit from base.
        env: Optional OCI environment dict. Omit (`None`) to inherit from base.
        workdir: Optional OCI working directory. Omit (`None`) to inherit from base.
        user: Optional OCI user string. Omit (`None`) to inherit from base (e.g. `"65532"`).
        repository: Container registry repository. Defaults to
            `"ghcr.io/jomcgi/homelab/" + native.package_name()`.
        visibility: Visibility of `:{name}.push`. Defaults to `["//bazel/images:__pkg__"]`.
        enable_build_test: When True, emits `build_test(name = name + "_build_test")`.
        digest_visibility: When set, emits `filegroup(name = name + "_digest")` exposing
            `:{name}.digest` with this visibility.

    Creates:
        :{name} - The amd64 oci_image target (and :{name}.digest)
        :{name}.push - Target to push image to registry
        :{name}.info - OciImageInfo provider for helm_chart(images = {...})
        :{name}.run - Target to run image locally
        :{name}_lock_test - (Tier 2 only) Verifies apko lock matches config
        :{name}_build_test - (when enable_build_test = True) Build test for :{name}
        :{name}_digest - (when digest_visibility is set) Filegroup for :{name}.digest
    """
    has_base = base != None
    has_config = config != None
    has_contents = contents != None

    if has_base and (has_config or has_contents):
        fail("wolfi_image: pass either 'base' (Tier 1) or 'config' + 'contents' (Tier 2), not both.")
    if not has_base and not (has_config and has_contents):
        fail("wolfi_image: pass either 'base' (Tier 1) or both 'config' and 'contents' (Tier 2).")

    image_kwargs = {}
    if entrypoint != None:
        image_kwargs["entrypoint"] = entrypoint
    if cmd != None:
        image_kwargs["cmd"] = cmd
    if env != None:
        image_kwargs["env"] = env
    if workdir != None:
        image_kwargs["workdir"] = workdir
    if user != None:
        image_kwargs["user"] = user

    if has_base:
        _base = base
    else:
        # tags = ["manual"] prevents wildcard builds from building the
        # un-transitioned apko base alongside the transitioned one below.
        _apko_image(
            name = name + "_base_amd64",
            architecture = "x86_64",
            config = config,
            contents = contents,
            tag = "latest",
            tags = ["manual"],
        )

        platform_transition_filegroup(
            name = name + "_base_amd64_transitioned",
            srcs = [":" + name + "_base_amd64"],
            target_platform = "@rules_go//go/toolchain:linux_amd64",
        )
        _base = ":" + name + "_base_amd64_transitioned"

    oci_image(
        name = name,
        base = _base,
        tars = tars if tars != None else [],
        **image_kwargs
    )

    # One tag per push: the timestamped build tag, which is also what helm
    # values read via `head -1`. Charts deploy by repository@digest
    # (bazel/helm/images.bzl), so a tag is never the deployed reference.
    expand_template(
        name = name + "_stamped_tags",
        out = name + "_stamped.tags.txt",
        template = [
            "{STABLE_IMAGE_TAG}",  # Timestamp: YYYY.MM.DD.HH.MM.SS-shortsha
        ],
        stamp_substitutions = {
            "{STABLE_IMAGE_TAG}": "{{STABLE_IMAGE_TAG}}",
        },
    )

    _repository = repository if repository else "ghcr.io/jomcgi/homelab/" + native.package_name()
    oci_push(
        name = name + ".push",
        image = ":" + name,
        repository = _repository,
        remote_tags = name + "_stamped_tags",
        visibility = visibility,
    )

    # Expose OciImageInfo provider for use by helm_chart(images = {...}).
    oci_image_info(
        name = name + ".info",
        repository = _repository,
        image_tags = name + "_stamped.tags.txt",
        image_digest = ":" + name + ".digest",
        image = ":" + name,
        visibility = ["//visibility:public"],
    )

    oci_run(
        name = name + ".run",
        image = ":" + name,
    )

    if not has_base:
        # Verify lock file checksum matches config.
        lock = config.replace(".yaml", ".lock.json")
        sh_test(
            name = name + "_lock_test",
            srcs = ["//bazel/tools/oci:verify-apko-lock.sh"],
            args = [
                "$(location " + config + ")",
                "$(location " + lock + ")",
            ],
            data = [config, lock],
        )

    if enable_build_test:
        build_test(
            name = name + "_build_test",
            targets = [":" + name],
        )

    if digest_visibility != None:
        native.filegroup(
            name = name + "_digest",
            srcs = [":" + name + ".digest"],
            visibility = digest_visibility,
        )
