load("@rules_go//go:def.bzl", "go_test")
load("//bazel/tools/oci:go_image.bzl", "go_image")

# The tests belong to the writer's main package. Keep them out of the
# standalone packages that Gazelle and go test ./... discover.
# gazelle:exclude testdata

go_image(
    name = "image",
    binary = "//projects/scotland-connector/cmd/hikes-writer",
)

# With the Go CLI, run from the repository root:
# go test -overlay=projects/hikes/writer_overlay.json ./projects/scotland-connector/cmd/hikes-writer -run '^TestHikes'
go_test(
    name = "writer_test",
    srcs = ["testdata/writer_test.go"],
    embed = ["//projects/scotland-connector/cmd/hikes-writer"],
)
