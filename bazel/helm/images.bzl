"""Rule to generate a Helm values YAML fragment from OciImageInfo providers."""

load("//bazel/tools/oci:providers.bzl", "OciImageInfo")

def _emit_yaml_tree(tree, out_path, cmd_lines):
    """Iteratively emit deduplicated YAML blocks for nested image paths."""

    # Starlark disallows recursion and while loops; bound iterations generously
    # (supports arbitrary nesting depths up to hundreds of keys).
    stack = [(0, key, tree[key]) for key in reversed(sorted(tree.keys()))]
    for _ in range(4096):
        if not stack:
            break
        depth, key, val = stack.pop()
        indent = "  " * depth
        cmd_lines.append(
            "echo '{indent}{key}:' >> {out}".format(
                indent = indent,
                key = key,
                out = out_path,
            ),
        )
        if type(val) == "dict":
            for child_key in reversed(sorted(val.keys())):
                stack.append((depth + 1, child_key, val[child_key]))
        else:
            leaf_indent = "  " * (depth + 1)

            # Read repo, primary tag, and content-addressed digest from files at execution time.
            # The concatenation of a single-quoted literal and a double-quoted
            # command substitution is standard POSIX shell.
            cmd_lines.append(
                "echo '{leaf_indent}repository: '\"$(cat {repo})\" >> {out}".format(
                    leaf_indent = leaf_indent,
                    repo = val.repository.path,
                    out = out_path,
                ),
            )
            cmd_lines.append(
                "echo '{leaf_indent}tag: '\"$(head -1 {tags})\" >> {out}".format(
                    leaf_indent = leaf_indent,
                    tags = val.image_tags.path,
                    out = out_path,
                ),
            )

            # Content-addressed digest (sha256:...) from the image's rules_oci
            # :{name}.digest target. Charts reference the image as
            # `repository@digest` so an unchanged image renders an identical
            # Deployment (no spurious rollout on a chart republish); only a real
            # content change moves the digest. `tag` above is for people and any
            # label use. It is not the deployed ref, and release-digest.py leaves
            # it out.
            cmd_lines.append(
                "echo '{leaf_indent}digest: '\"$(head -1 {digest})\" >> {out}".format(
                    leaf_indent = leaf_indent,
                    digest = val.digest.path,
                    out = out_path,
                ),
            )
    if stack:
        fail("helm_images_values exceeded maximum YAML tree size (4096 nodes)")

def _helm_images_values_impl(ctx):
    """Generate a Helm values YAML fragment mapping image keys to repository + tag.

    For each entry in ctx.attr.images (label → yaml_path_string), reads the
    OciImageInfo provider from the label and emits:

        <yaml_path>:
          repository: <repo>
          tag: <primary_tag>

    Dot-notation in yaml_path is expanded to nested YAML keys and merged into a
    single tree so sibling keys sharing a prefix (e.g. "v2.temporal.image" and
    "v2.artifacts.image") never emit duplicate YAML mapping keys.
    """
    output = ctx.actions.declare_file(ctx.label.name + ".yaml")

    all_inputs = []
    tree = {}

    for target, yaml_path in ctx.attr.images.items():
        info = target[OciImageInfo]
        all_inputs.append(info.repository)
        all_inputs.append(info.image_tags)
        all_inputs.append(info.digest)

        parts = yaml_path.split(".")
        cursor = tree
        for part in parts[:-1]:
            if part not in cursor:
                cursor[part] = {}
            elif type(cursor[part]) != "dict":
                fail("Conflicting image YAML paths at '{}'".format(yaml_path))
            cursor = cursor[part]
        leaf = parts[-1]
        if leaf in cursor:
            fail("Duplicate or conflicting image YAML path '{}'".format(yaml_path))
        cursor[leaf] = info

    cmd_lines = [
        "set -euo pipefail",
        # Initialise (truncate) the output file
        "> " + output.path,
    ]
    _emit_yaml_tree(tree, output.path, cmd_lines)

    ctx.actions.run_shell(
        outputs = [output],
        inputs = all_inputs,
        command = "\n".join(cmd_lines),
        mnemonic = "HelmImagesValues",
        progress_message = "Generating Helm image values for %s" % ctx.label.name,
    )

    return [DefaultInfo(files = depset([output]))]

helm_images_values = rule(
    implementation = _helm_images_values_impl,
    attrs = {
        # Keys are image labels (carrying OciImageInfo); values are YAML path strings.
        # Using label_keyed_string_dict because Bazel resolves dict keys as labels,
        # allowing provider access.  The helm_chart macro inverts the user-supplied
        # {yaml_path: label} dict before calling this rule.
        "images": attr.label_keyed_string_dict(
            mandatory = True,
            allow_files = False,
            providers = [OciImageInfo],
            doc = "Map of image labels → YAML path strings (dot-notation supported).",
        ),
    },
    doc = "Generates a Helm values YAML fragment from OciImageInfo providers.",
)
