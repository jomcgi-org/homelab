load("//bazel/tools/oci:go_image.bzl", "go_image")
load("//bazel/tools/pytest:defs.bzl", "py_test")

# The converter and test inputs are declared explicitly below.
# gazelle:exclude prepare_open_names.py
# gazelle:exclude prepare_open_names_test.py

go_image(
    name = "image",
    binary = "//projects/scotland-connector/cmd/stars-forecast",
)

py_test(
    name = "prepare_open_names_test",
    srcs = ["prepare_open_names_test.py"],
    data = [
        "prepare_open_names.py",
        "testdata/synthetic-open-names.csv",
    ],
    deps = [
        "@pip//pyproj",
        "@pip//pytest",
    ],
)
