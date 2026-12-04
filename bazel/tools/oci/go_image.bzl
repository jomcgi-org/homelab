"go_image macro for single-platform OCI containers"

load("@aspect_bazel_lib//lib:expand_template.bzl", "expand_template")
load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("@rules_oci//oci:defs.bzl", "oci_image", "oci_load", "oci_push")
load("//bazel/tools/oci:providers.bzl", "oci_image_info")

def go_image(name, binary, base = "@distroless_base", repository = None, extra_tars = [], visibility = ["//bazel/images:__pkg__"]):
    """Create a single-platform Go OCI image from a Go binary.

    Args:
        name: The name of the image.
        binary: The Go binary target to package.
        base: The base image to use. Defaults to distroless base.
        repository: The container registry repository (e.g., "ghcr.io/jomcgi/homelab/my-app").
                   Defaults to "ghcr.io/jomcgi/homelab/{package_name}".
        extra_tars: Platform-independent tar layers to include in the image (e.g., static
                   assets). These are added AFTER the platform transition so they are not
                   cross-compiled. Defaults to [].
        visibility: Visibility of the generated .push target. Defaults to ["//bazel/images:__pkg__"]
                   to allow access from the auto-generated //images:push_all multirun.

    Creates:
        :{name} - The image for the caller's CPU (amd64 in Linux CI)
        :{name}.load - Target to load image into local Docker
        :{name}.push - Target to push image to registry
    """
    tar(
        name = name + "_app_layer",
        srcs = [binary],
        # Set every stat field: bsdtar fills a missing one from the input
        # file, whose mtime differs per executor, so the digest would change
        # on each cache miss (HOME-1518).
        mtree = [
            "./opt/app type=file content=$(execpath {}) mode=0755 uid=0 gid=0 time=1672560000".format(binary),
        ],
    )
    oci_image(
        name = name + "_bin",
        base = base,
        tars = [name + "_app_layer"],
        entrypoint = ["/opt/app"],
        user = "65532",  # nonroot user in distroless
    )
    platform_transition_filegroup(
        name = name + "_bin_platform",
        srcs = [name + "_bin"],
        target_platform = select({
            "@platforms//cpu:arm64": "@rules_go//go/toolchain:linux_arm64",
            "@platforms//cpu:x86_64": "@rules_go//go/toolchain:linux_amd64",
        }),
    )
    if extra_tars:
        # Layer extra tars after the transition, without cross-compiling them.
        # An oci_image declares `:{name}.digest` itself.
        oci_image(
            name = name,
            base = name + "_bin_platform",
            tars = extra_tars,
        )
    else:
        native.alias(
            name = name,
            actual = name + "_bin_platform",
        )

        # An alias has no `.digest` output. Use the push target's transition.
        platform_transition_filegroup(
            name = name + ".digest",
            srcs = [name + "_bin.digest"],
            target_platform = select({
                "@platforms//cpu:arm64": "@rules_go//go/toolchain:linux_arm64",
                "@platforms//cpu:x86_64": "@rules_go//go/toolchain:linux_amd64",
            }),
        )
    native.alias(
        name = name + "_platform",
        actual = name,
    )
    oci_load(
        name = name + ".load",
        image = name + "_platform",
        repo_tags = [native.package_name() + ":latest"],
    )

    # One tag per push: the timestamped build tag, which is also what helm
    # values read via `head -1`. A second branch-name tag used to be applied
    # under --define=CI=true; its only documented consumer was ArgoCD Image
    # Updater filtering, and this cluster has no Image Updater. Charts deploy by
    # repository@digest (bazel/helm/images.bzl), so a tag is never the deployed
    # reference.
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

    # Push the same platform-specific image used by .load.
    _repository = repository if repository else "ghcr.io/jomcgi/homelab/" + native.package_name()
    oci_push(
        name = name + ".push",
        image = name + "_platform",
        repository = _repository,
        remote_tags = name + "_stamped_tags",
        visibility = visibility,
    )

    # Expose OciImageInfo provider for use by helm_chart(images = {...}).
    # image is referenced so the chart-version bot's dependency closure reaches
    # the application sources layered into the image (parity with apko_image);
    # without it a go-only code change is invisible to both the PR auto-bump
    # and the main-branch missed-bump guard.
    oci_image_info(
        name = name + ".info",
        repository = _repository,
        image_tags = name + "_stamped.tags.txt",
        image_digest = ":" + name + ".digest",
        image = ":" + name,
        visibility = ["//visibility:public"],
    )
