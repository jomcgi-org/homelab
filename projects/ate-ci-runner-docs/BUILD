# The deploy image of the documentation site. Hand-written, as //projects/clinical-calc.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/js:exec_filegroup.bzl", "exec_filegroup")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

exec_filegroup(
    name = "site_dist",
    src = "//projects/ate-ci-runner-docs/site:build",
)

# /app/site holds wrangler.jsonc, run.sh and the built pages at its assets directory.
genrule(
    name = "site_tar",
    srcs = [
        "run.sh",
        "wrangler.jsonc",
        ":site_dist",
    ],
    outs = ["site.tar"],
    cmd = """
        mkdir -p "$(@D)/site-root/app/site/dist"
        cp -rL $(location :site_dist)/. "$(@D)/site-root/app/site/dist/"
        cp $(location wrangler.jsonc) "$(@D)/site-root/app/site/wrangler.jsonc"
        cp $(location run.sh) "$(@D)/site-root/app/site/run.sh"
        chmod 0755 "$(@D)/site-root/app/site/run.sh"
        tar -C "$(@D)/site-root" --sort=name --mtime=@1672560000 --owner=65532 --group=65532 \
            --numeric-owner --mode=00755 --format=gnu -cf $@ app/site
    """,
)

# The PostSync check, at /app/projects/ate-ci-runner-docs/check with its own Node.
js_binary(
    name = "check",
    entry_point = "check.mjs",
)

js_image_layer(
    name = "check_layers",
    binary = ":check",
    root = "/app",
)

# The base and the wrangler CLI are those of jomcgi-site, so one lock and one
# npm pin serve each site. The site changes most often, so it comes last.
apko_image(
    name = "image",
    arm64 = False,
    config = "//projects/jomcgi-site:apko.yaml",
    contents = "@jomcgi_site_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/ate-ci-runner-docs",
    tars = [
        "//projects/jomcgi-site/wrangler:layers",
        ":check_layers",
        ":site_tar",
    ],
)

sh_test(
    name = "run_test",
    srcs = ["run_test.sh"],
    data = ["run.sh"],
)

# The check against a local server that serves the real build.
js_test(
    name = "check_test",
    data = [
        "check.mjs",
        "//projects/ate-ci-runner-docs/site:build",
    ],
    entry_point = "check_test.mjs",
    env = {"SITE_DIST": "$(rootpath //projects/ate-ci-runner-docs/site:build)"},
)

# The chart test compares its host with the custom domain.
exports_files(
    ["wrangler.jsonc"],
    visibility = ["//projects/ate-ci-runner-docs/chart:__pkg__"],
)
