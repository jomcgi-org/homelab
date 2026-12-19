"""Unit tests for the bazel-sync CLI and generators."""

from __future__ import annotations

import io
import os
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

from bazel.sync import GENERATED_HEADER
from bazel.sync.config import ConfigError, _parse_toml_fallback, load_config, parse_toml
from bazel.sync.engine import (
    format_report,
    has_generated_header,
    main,
    sync_workspace,
)
from bazel.sync.images_gen import (
    DIGESTS_BUILD_PATH,
    IMAGES_BUILD_PATH,
    render_digests_build,
    render_images_build,
)
from bazel.sync.module_gen import render_generated_module
from bazel.sync.starlark import (
    DiscoveredTargets,
    ImageTarget,
    StarlarkParseError,
    discover_push_targets,
    parse_build_file,
)


def _write(root: Path, rel: str, content: str) -> Path:
    path = root / rel
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")
    return path


class ConfigTest(unittest.TestCase):
    def test_load_valid_config(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "bazel.toml",
                """
[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = [
    "projects/app/BUILD",
    "BUILD",
]

[apko_locks]
z_lock = "//projects/z:apko.lock.json"
a_lock = "//projects/a:apko.lock.json"
""",
            )
            cfg = load_config(root)
            self.assertEqual(cfg.generated_module, "bazel/generated.MODULE.bazel")
            self.assertEqual(
                cfg.allow_manual_build_files,
                ("BUILD", "projects/app/BUILD"),
            )
            self.assertEqual(list(cfg.apko_locks.keys()), ["a_lock", "z_lock"])
            self.assertEqual(cfg.apko_locks["a_lock"], "//projects/a:apko.lock.json")

    def test_load_defaults(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(root, "bazel.toml", "[sync]\n")
            cfg = load_config(root)
            self.assertEqual(cfg.generated_module, "bazel/generated.MODULE.bazel")
            self.assertEqual(cfg.allow_manual_build_files, ())
            self.assertEqual(cfg.apko_locks, {})

    def test_toml_fallback_matches_stdlib_tomllib(self) -> None:
        sample = """
# Leading comment
[sync]
generated_module = "bazel/generated.MODULE.bazel"  # inline comment
allow_manual_build_files = [
    "BUILD",
    "projects/app/BUILD",  # item comment
]

[apko_locks]
a_lock = "//projects/a:apko.lock.json"
b_lock = '//projects/b:apko.lock.json'
"""
        self.assertEqual(_parse_toml_fallback(sample), parse_toml(sample))
        repo_toml = Path(__file__).resolve().parents[2] / "bazel.toml"
        if repo_toml.is_file():
            raw = repo_toml.read_text(encoding="utf-8")
            self.assertEqual(_parse_toml_fallback(raw), parse_toml(raw))

    def test_rejects_missing_config(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(ConfigError):
                load_config(Path(tmp))

    def test_rejects_invalid_entries(self) -> None:
        cases = [
            ("unknown top key", "[extra]\nx = 1\n"),
            ("unknown sync key", "[sync]\nunknown = true\n"),
            (
                "non-build allowlist path",
                '[sync]\nallow_manual_build_files = ["a/foo.py"]\n',
            ),
            (
                "duplicate allowlist",
                '[sync]\nallow_manual_build_files = ["BUILD", "BUILD"]\n',
            ),
            ("parent traversal", '[sync]\ngenerated_module = "../out.MODULE.bazel"\n'),
            ("absolute path", '[sync]\ngenerated_module = "/tmp/out.MODULE.bazel"\n'),
            ("invalid lock label", '[apko_locks]\nfoo = "not-a-label"\n'),
            ("invalid repo name", '[apko_locks]\n"1bad" = "//a:apko.lock.json"\n'),
        ]
        for label, toml_text in cases:
            with self.subTest(case=label):
                with tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    _write(root, "bazel.toml", toml_text)
                    with self.assertRaises(ConfigError):
                        load_config(root)


class StarlarkTest(unittest.TestCase):
    def test_parses_image_macros_raw_oci_push_and_charts(self) -> None:
        src = """
# Comment mentioning go_image(name = "ignored_comment")
DESCRIPTION = 'apko_image(name = "ignored_string")'

go_image(
    name = "api",
    binary = ":api_bin",
)

py3_image(
    name = "worker",
    binary = ":worker_bin",
)

apko_image(
    name = "base",
)

oci_push(
    name = "custom.push",
    image = ":custom",
)

oci_push(
    name = "raw_target",
    image = ":raw",
)

helm_chart(
    name = "published",
    publish = True,
)

helm_chart(
    name = "unpublished",
    publish = False,
)

helm_chart(
    name = "default_chart",
)
"""
        images, charts = parse_build_file("projects/demo/BUILD", src)
        self.assertEqual(
            images,
            [
                ImageTarget(
                    push_label="//projects/demo:api.push",
                    info_label="//projects/demo:api.info",
                ),
                ImageTarget(
                    push_label="//projects/demo:worker.push",
                    info_label="//projects/demo:worker.info",
                ),
                ImageTarget(
                    push_label="//projects/demo:base.push",
                    info_label="//projects/demo:base.info",
                ),
                ImageTarget(
                    push_label="//projects/demo:custom.push",
                    info_label="//projects/demo:custom.info",
                ),
                ImageTarget(
                    push_label="//projects/demo:raw_target",
                    info_label="//projects/demo:raw_target.info",
                ),
            ],
        )
        self.assertEqual(charts, ["//projects/demo:published.push"])

    def test_root_build_file_package_prefix(self) -> None:
        images, charts = parse_build_file(
            "BUILD",
            'go_image(name = "rootimg")\nhelm_chart(name = "rootchart", publish = True)\n',
        )
        self.assertEqual(
            images,
            [ImageTarget(push_label="//:rootimg.push", info_label="//:rootimg.info")],
        )
        self.assertEqual(charts, ["//:rootchart.push"])

    def test_syntax_error_raises_starlark_parse_error(self) -> None:
        with self.assertRaises(StarlarkParseError):
            parse_build_file("projects/bad/BUILD", "go_image(name = \n")

    def test_discover_push_targets_sorts_deterministically(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(root, "projects/b/BUILD", 'go_image(name = "image")\n')
            _write(
                root,
                "projects/a/BUILD.bazel",
                'apko_image(name = "image")\nhelm_chart(name = "chart", publish = True)\n',
            )
            targets = discover_push_targets(
                root,
                ["projects/b/BUILD", "projects/a/BUILD.bazel"],
            )
            self.assertEqual(
                [img.push_label for img in targets.images],
                ["//projects/a:image.push", "//projects/b:image.push"],
            )
            self.assertEqual(targets.charts, ("//projects/a:chart.push",))


class ModuleGenTest(unittest.TestCase):
    def test_render_sorted_apko_locks(self) -> None:
        rendered = render_generated_module(
            {
                "b_lock": "//projects/b:apko.lock.json",
                "a_lock": "//projects/a:apko.lock.json",
            }
        )
        expected = """# Generated by bazel-sync. DO NOT EDIT.

apko = use_extension("@rules_apko//apko:extensions.bzl", "apko")
apko.translate_lock(
    name = "a_lock",
    lock = "//projects/a:apko.lock.json",
)
apko.translate_lock(
    name = "b_lock",
    lock = "//projects/b:apko.lock.json",
)
use_repo(
    apko,
    "a_lock",
    "b_lock",
)
"""
        self.assertEqual(rendered, expected)

    def test_render_empty_apko_locks(self) -> None:
        self.assertEqual(render_generated_module({}), f"{GENERATED_HEADER}\n")


class ImagesGenTest(unittest.TestCase):
    def test_render_images_and_digests_builds(self) -> None:
        targets = DiscoveredTargets(
            images=(
                ImageTarget(
                    push_label="//bazel/tools/image:image.push",
                    info_label="//bazel/tools/image:image.info",
                ),
                ImageTarget(
                    push_label="//projects/demo:image.push",
                    info_label="//projects/demo:image.info",
                ),
            ),
            charts=("//projects/demo/chart:chart.push",),
        )
        images_build = render_images_build(targets)
        self.assertIn(GENERATED_HEADER, images_build)
        self.assertNotIn("sh_binary", images_build)
        self.assertNotIn("generate-push-all", images_build)
        self.assertEqual(
            images_build,
            """# Generated by bazel-sync. DO NOT EDIT.

load("@rules_multirun//:defs.bzl", "multirun")

multirun(
    name = "push_all",
    commands = [
        "//bazel/tools/image:image.push",
        "//projects/demo/chart:chart.push",
        "//projects/demo:image.push",
    ],
    jobs = 0,
    visibility = ["//visibility:public"],
)

multirun(
    name = "push_charts",
    commands = [
        "//projects/demo/chart:chart.push",
    ],
    jobs = 0,
    visibility = ["//visibility:public"],
)
""",
        )

        digests_build = render_digests_build(targets)
        self.assertEqual(
            digests_build,
            """# Generated by bazel-sync. DO NOT EDIT.

load("//bazel/tools/oci:digest_manifest.bzl", "oci_digest_manifest")

oci_digest_manifest(
    name = "manifest",
    images = {
        "//bazel/tools/image:image.info": "//bazel/tools/image:image.push",
        "//projects/demo:image.info": "//projects/demo:image.push",
    },
    visibility = ["//visibility:public"],
)
""",
        )

    def test_render_empty_targets(self) -> None:
        empty = DiscoveredTargets(images=(), charts=())
        self.assertIn("commands = [],", render_images_build(empty))
        self.assertIn("images = {},", render_digests_build(empty))


class EngineTest(unittest.TestCase):
    def _make_workspace(self, root: Path) -> None:
        _write(
            root,
            "bazel.toml",
            """
[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = [
    "projects/app/BUILD",
    "projects/app/chart/BUILD",
]

[apko_locks]
app_lock = "//projects/app:apko.lock.json"
""",
        )
        _write(root, "projects/app/BUILD", 'apko_image(name = "image")\n')
        _write(
            root,
            "projects/app/chart/BUILD",
            'helm_chart(name = "chart", publish = True)\n',
        )

    def test_sync_creates_preserves_mtimes_and_passes_check(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)

            check_before = sync_workspace(root, check=True)
            self.assertFalse(check_before.ok)
            self.assertEqual(
                check_before.created,
                (
                    "bazel/generated.MODULE.bazel",
                    IMAGES_BUILD_PATH,
                    DIGESTS_BUILD_PATH,
                ),
            )
            self.assertFalse((root / IMAGES_BUILD_PATH).exists())

            first_sync = sync_workspace(root, check=False)
            self.assertTrue(first_sync.ok)
            self.assertEqual(len(first_sync.created), 3)
            self.assertTrue(has_generated_header(root / IMAGES_BUILD_PATH))

            # Pin an old mtime and verify unchanged sync preserves it.
            target = root / IMAGES_BUILD_PATH
            old_mtime = 1_700_000_000
            os.utime(target, (old_mtime, old_mtime))

            second_sync = sync_workspace(root, check=False)
            self.assertTrue(second_sync.ok)
            self.assertTrue(second_sync.up_to_date)
            self.assertEqual(len(second_sync.unchanged), 3)
            self.assertEqual(int(target.stat().st_mtime), old_mtime)

            check_after = sync_workspace(root, check=True)
            self.assertTrue(check_after.ok)
            self.assertIn("ok", format_report(check_after))

    def test_deletes_stale_generated_files(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)
            sync_workspace(root, check=False)

            stale = _write(
                root,
                "projects/legacy/BUILD",
                f"{GENERATED_HEADER}\n# leftover from previous branch\n",
            )
            check_res = sync_workspace(root, check=True)
            self.assertFalse(check_res.ok)
            self.assertEqual(check_res.deleted, ("projects/legacy/BUILD",))
            self.assertEqual(check_res.unlisted_build_files, ())
            self.assertTrue(stale.exists())

            sync_res = sync_workspace(root, check=False)
            self.assertTrue(sync_res.ok)
            self.assertEqual(sync_res.deleted, ("projects/legacy/BUILD",))
            self.assertFalse(stale.exists())

    def test_closed_world_rejects_unlisted_manual_build_without_mutating(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)
            _write(root, "projects/rogue/BUILD", "# hand written\n")

            res = sync_workspace(root, check=False)
            self.assertFalse(res.ok)
            self.assertEqual(res.unlisted_build_files, ("projects/rogue/BUILD",))
            self.assertFalse((root / IMAGES_BUILD_PATH).exists())
            self.assertIn("projects/rogue/BUILD", format_report(res))

    def test_closed_world_rejects_missing_allowlist_entry(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)
            (root / "projects/app/chart/BUILD").unlink()

            res = sync_workspace(root, check=True)
            self.assertFalse(res.ok)
            self.assertEqual(
                res.missing_allowlist_entries,
                ("projects/app/chart/BUILD",),
            )

    def test_closed_world_rejects_overlap_with_generated_files(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "bazel.toml",
                """
[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = [
    "bazel/images/BUILD",
]
""",
            )
            _write(root, IMAGES_BUILD_PATH, "# manual\n")

            res = sync_workspace(root, check=True)
            self.assertFalse(res.ok)
            self.assertEqual(res.overlapping_allowlist_entries, (IMAGES_BUILD_PATH,))

    def test_skips_ignored_directories(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)
            for ignored_dir in (
                ".git",
                "bazel-bin",
                "bazel-out",
                "node_modules",
                ".claude",
                ".ruff_cache",
                "bb-out",
                "service.venv",
                "__pycache__",
            ):
                _write(root, f"{ignored_dir}/pkg/BUILD", 'go_image(name = "ignored")\n')

            res = sync_workspace(root, check=False)
            self.assertTrue(res.ok)
            self.assertEqual(res.unlisted_build_files, ())
            self.assertNotIn("ignored", (root / IMAGES_BUILD_PATH).read_text())

    def test_cli_flags_and_executable_entrypoint(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)

            stdout = io.StringIO()
            stderr = io.StringIO()
            with redirect_stdout(stdout), redirect_stderr(stderr):
                rc = main(["--workspace", str(root), "--seed-go", "--post-gazelle"])
            self.assertEqual(rc, 0, stderr.getvalue())

            stdout = io.StringIO()
            stderr = io.StringIO()
            with redirect_stdout(stdout), redirect_stderr(stderr):
                rc = main(["--workspace", str(root), "--check"])
            self.assertEqual(rc, 0, stderr.getvalue())

            cli_path = Path(__file__).resolve().parent / "bazel-sync"
            proc = subprocess.run(
                [sys.executable, str(cli_path), "--workspace", str(root), "--check"],
                check=False,
                capture_output=True,
                text=True,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)


if __name__ == "__main__":
    unittest.main()
