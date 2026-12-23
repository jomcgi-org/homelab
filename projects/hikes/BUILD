load("@rules_go//go:def.bzl", "go_test")
load("//bazel/tools/oci:go_image.bzl", "go_image")
load(":writer_test.bzl", "writer_test_library")

# The test source belongs to the writer's main package.
# gazelle:exclude testdata
# gazelle:exclude writer_test.bzl

go_image(
    name = "image",
    binary = "//projects/scotland-connector/cmd/hikes-writer",
)

writer_test_library(
    name = "writer_test_lib",
    testonly = True,
    binary = "//projects/scotland-connector/cmd/hikes-writer",
)

# Run the same tests with Go from the repository root.
# go test -overlay=projects/hikes/writer_overlay.json ./projects/scotland-connector/cmd/hikes-writer -run '^TestHikes'
go_test(
    name = "writer_test",
    srcs = ["testdata/writer_test.go"],
    embed = [":writer_test_lib"],
)
