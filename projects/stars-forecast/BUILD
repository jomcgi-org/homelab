load("//bazel/tools/oci:go_image.bzl", "go_image")

# prepare_open_names.py runs offline with host-installed pyproj.
# gazelle:exclude prepare_open_names.py

go_image(
    name = "image",
    binary = "//projects/scotland-connector/cmd/stars-forecast",
)
