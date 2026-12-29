# The deploy image of the calculator page. Hand-written, as //projects/jomcgi-site.
# gazelle:ignore
load("@aspect_rules_js//js:defs.bzl", "js_binary", "js_image_layer", "js_test")
load("@rules_shell//shell:sh_test.bzl", "sh_test")
load("//bazel/tools/js:exec_filegroup.bzl", "exec_filegroup")
load("//bazel/tools/oci:apko_image.bzl", "apko_image")

exec_filegroup(
    name = "web_dist",
    src = "//projects/clinical-calc/web:build",
)

# /app/site holds wrangler.jsonc, run.sh and the built pages at its assets directory.
genrule(
    name = "site_tar",
    srcs = [
        "run.sh",
        "wrangler.jsonc",
        ":web_dist",
    ],
    outs = ["site.tar"],
    cmd = """
        mkdir -p "$(@D)/site-root/app/site/web/dist"
        cp -rL $(location :web_dist)/. "$(@D)/site-root/app/site/web/dist/"
        cp $(location wrangler.jsonc) "$(@D)/site-root/app/site/wrangler.jsonc"
        cp $(location run.sh) "$(@D)/site-root/app/site/run.sh"
        chmod 0755 "$(@D)/site-root/app/site/run.sh"
        tar -C "$(@D)/site-root" --sort=name --mtime=@1672560000 --owner=65532 --group=65532 \
            --numeric-owner --mode=00755 --format=gnu -cf $@ app/site
    """,
)

# The PostSync check, at /app/projects/clinical-calc/check with its own Node.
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
# npm pin serve both sites. The site changes most often, so it comes last.
apko_image(
    name = "image",
    arm64 = False,
    config = "//projects/jomcgi-site:apko.yaml",
    contents = "@jomcgi_site_lock//:contents",
    repository = "ghcr.io/jomcgi/homelab/projects/clinical-calc",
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
        "//projects/clinical-calc/web:build",
    ],
    entry_point = "check_test.mjs",
    env = {"SITE_DIST": "$(rootpath //projects/clinical-calc/web:build)"},
)

# The chart test compares its host with the custom domain.
exports_files(
    ["wrangler.jsonc"],
    visibility = ["//projects/clinical-calc/chart:__pkg__"],
)
