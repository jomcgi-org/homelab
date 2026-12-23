# Hand-written: two tests import the grimoire package, which gazelle cannot
# resolve from here.
# gazelle:ignore
load("//bazel/helm:defs.bzl", "helm_chart")
load("//bazel/tools/pytest:defs.bzl", "py_test")

helm_chart(
    name = "chart",
    images = {"image": "//projects/grimoire/campaign:image.info"},
    # Strict digest validation needs the build-time image values below.
    lint = False,  # keep
    publish = True,
    visibility = ["//visibility:public"],
)

filegroup(
    name = "image_values",
    srcs = [":chart.images_values"],
    visibility = ["//projects/grimoire/campaign/deploy:__pkg__"],
)

_CHART_DATA = [
    "Chart.yaml",
    "values.yaml",
    "@multitool//tools/helm",
] + glob([
    "templates/**",
    "charts/**",
])

_CHART_ENV = {"HELM_BIN": "$(rootpath @multitool//tools/helm)"}

py_test(
    name = "campaign_chart_test",
    srcs = ["campaign_chart_test.py"],
    data = _CHART_DATA + [
        "//projects/grimoire/campaign/deploy:application.yaml",
        "//projects/grimoire/data/resources:database.yaml",
        "//projects/grimoire/data/resources:namespace-policy.yaml",
        "//projects/grimoire/data/resources:policy.yaml",
        "//projects/grimoire/data/resources:runtime.yaml",
        "//projects/grimoire/data/resources:storage.yaml",
        "//projects/home-cluster/platform/onepassword:admission.yaml",
    ],
    env = _CHART_ENV,
    deps = [
        "//projects/grimoire/api/grimoire",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

# The friends lane's routes and login policy are in the edge chart.
_EDGE_DATA = [
    "//projects/home-cluster/platform/edge:application.yaml",
    "//projects/home-cluster/platform/edge/chart",
]

py_test(
    name = "grimoire_browser_lane_test",
    srcs = ["grimoire_browser_lane_test.py"],
    # The edge chart carries its own tests; collect only this file.
    args = ["$(rootpath grimoire_browser_lane_test.py)"],
    data = _CHART_DATA + _EDGE_DATA + [
        "//projects/grimoire/campaign/deploy:application.yaml",
    ],
    env = _CHART_ENV,
    deps = [
        "//projects/grimoire/api/grimoire",
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

py_test(
    name = "grimoire_session_auth_test",
    srcs = ["grimoire_session_auth_test.py"],
    # The edge chart carries its own tests; collect only this file.
    args = ["$(rootpath grimoire_session_auth_test.py)"],
    data = _CHART_DATA + _EDGE_DATA,
    env = _CHART_ENV,
    deps = [
        "@pip//pytest",
        "@pip//pyyaml",
    ],
)

[
    py_test(
        name = name,
        srcs = [name + ".py"],
        data = _CHART_DATA,
        env = _CHART_ENV,
        deps = [
            "@pip//pytest",
            "@pip//pyyaml",
        ],
    )
    for name in [
        "grimoire_join_links_test",
        "grimoire_play_test",
    ]
]
