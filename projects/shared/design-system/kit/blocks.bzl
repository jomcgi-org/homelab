"""The test of a CSS file that holds a marked block of the kit."""

load("@aspect_rules_js//js:defs.bzl", "js_test")

_BLOCKS = Label("//projects/shared/design-system/kit:blocks")

def kit_block_test(name, src, **kwargs):
    """Fails when a block of a CSS file differs from the sources of the kit.

    Args:
      name: The name of the test.
      src: The CSS file, of this package or of another one that exports it.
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
        ],
        entry_point = _BLOCKS,
        # The file can be in another package.
        no_copy_to_bin = [src],
        **kwargs
    )
