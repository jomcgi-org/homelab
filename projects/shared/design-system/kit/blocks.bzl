"""The test of a CSS file or a JS file that holds a marked part of the kit."""

load("@aspect_rules_js//js:defs.bzl", "js_test")

_BLOCKS = Label("//projects/shared/design-system/kit:blocks")

def kit_block_test(name, src, marks = [], **kwargs):
    """Fails when a block of a CSS file, or a JS file with scripts of the kit,
    differs from the sources of the kit.

    With `mark-files` in its marker, the mark files beside it are a part of the
    test.

    Args:
      name: The name of the test.
      src: The CSS file or the JS file, of this package or of another one that exports it.
      marks: The mark files beside the CSS file: each `mark-*.svg`.
      **kwargs: More arguments of js_test.
    """
    js_test(
        name = name,
        args = [
            "--check",
            "$(rootpath %s)" % src,
        ],
        data = [
            src,
            _BLOCKS,
        ] + marks,
        entry_point = _BLOCKS,
        # The files can be in another package.
        no_copy_to_bin = [src] + marks,
        **kwargs
    )
