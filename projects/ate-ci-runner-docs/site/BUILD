# The static site, from the pinned Markdown files of jomcgi-org/ate-ci-runner.
# Hand-maintained: the build tool is also the library of its test.
# gazelle:ignore
load("@aspect_bazel_lib//lib:run_binary.bzl", "run_binary")
load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

SITE_FONTS = [
    "//projects/jomcgi-site/web:src/assets/fonts/" + name
    for name in [
        "JetBrainsMono-LICENSE.txt",
        "SourceSans3-LICENSE.txt",
        "SourceSerif4-LICENSE.txt",
        "jetbrains-mono-5.3.1-latin-wght-normal.woff2",
        "source-sans-3-5.3.2-latin-wght-normal.woff2",
        "source-serif-4-5.3.2-latin-opsz-normal.woff2",
    ]
]

MERMAID_THEME = "//projects/shared/design-system:tokens/survey/mermaid.json"

ROLES = "//projects/shared/design-system:tokens/survey/roles.css"

# mmdr is a Linux program.
MMDR_PLATFORM = [
    "@platforms//cpu:x86_64",
    "@platforms//os:linux",
]

py_library(
    name = "site_lib",
    srcs = [
        "build_site.py",
        "diagrams.py",
    ],
    imports = ["."],
    deps = ["@pip//markdown_it_py"],
)

py_venv_binary(
    name = "build_site",
    srcs = ["build_site.py"],
    main = "build_site.py",
    deps = [":site_lib"],
)

# dist/ has every file that Cloudflare serves.
run_binary(
    name = "build",
    srcs = SITE_FONTS + [
        MERMAID_THEME,
        ROLES,
        "style.css",
        "@ate_ci_runner_docs_src//:docs",
        "@discord_render_mmdr//:mmdr",
        "@discord_render_source_sans//:fonts",
    ],
    args = [
        "--out",
        "$(@D)",
        "--mmdr",
        "$(execpath @discord_render_mmdr//:mmdr)",
        "--theme",
        "$(execpath %s)" % MERMAID_THEME,
        "--roles",
        "$(execpath %s)" % ROLES,
        "--style",
        "$(execpath style.css)",
        "--docs",
        "$(execpaths @ate_ci_runner_docs_src//:docs)",
        "--label-fonts",
        "$(execpaths @discord_render_source_sans//:fonts)",
        "--fonts",
    ] + ["$(execpath %s)" % font for font in SITE_FONTS],
    exec_compatible_with = MMDR_PLATFORM,
    out_dirs = ["dist"],
    tool = ":build_site",
    visibility = ["//projects/ate-ci-runner-docs:__pkg__"],
)

# The rules of the build, the diagrams of the pinned documents and the files of
# the built site.
py_test(
    name = "site_test",
    srcs = ["site_test.py"],
    data = [
        ":build",
        MERMAID_THEME,
        ROLES,
        "@ate_ci_runner_docs_src//:docs",
        "@discord_render_mmdr//:mmdr",
        "@discord_render_source_sans//:fonts",
    ],
    env = {
        "DOCS": "$(rootpaths @ate_ci_runner_docs_src//:docs)",
        "LABEL_FONTS": "$(rootpaths @discord_render_source_sans//:fonts)",
        "MERMAID_THEME": "$(rootpath %s)" % MERMAID_THEME,
        "MMDR": "$(rootpath @discord_render_mmdr//:mmdr)",
        "ROLES": "$(rootpath %s)" % ROLES,
        "SITE_DIST": "$(rootpath :build)",
    },
    target_compatible_with = MMDR_PLATFORM,
    deps = [
        ":site_lib",
        "@pip//pytest",
    ],
)
