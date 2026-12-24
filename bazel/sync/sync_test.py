"""Unit tests for the bazel-sync CLI and generators."""

from __future__ import annotations

import io
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from collections.abc import Sequence
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

from bazel.sync import GAZELLE_GO_HEADER, GENERATED_HEADER
from bazel.sync.config import ConfigError, _parse_toml_fallback, load_config, parse_toml
from bazel.sync.engine import (
    GO_SYNC_STAMP_PATH,
    WorkspaceScan,
    compute_go_sync_stamp,
    format_report,
    go_sync_stamp_matches,
    has_gazelle_go_header,
    has_generated_header,
    main,
    scan_workspace,
    sync_workspace,
)
from bazel.sync.go_overrides import (
    GO_OVERRIDES_SENTINEL,
    GoOverrideError,
    apply_go_overrides,
    parse_go_package_override,
)
from bazel.sync.go_repo_config import (
    GO_REPO_CONFIG_PATH,
    importpath_to_bazel_repo_name,
    parse_go_mod,
    render_go_repo_config,
)
from bazel.sync.image_toml import (
    ImageTomlError,
    default_lock_repo,
    load_image_manifest,
    parse_image_manifest,
    render_image_build,
)
from bazel.sync.images_gen import (
    DIGESTS_BUILD_PATH,
    IMAGES_BUILD_PATH,
    render_digests_build,
    render_images_build,
)
from bazel.sync.module_gen import render_generated_module
from bazel.sync.python_gen import (
    IMPORT_TO_DIST_ALIASES,
    PyTomlError,
    extract_imported_modules,
    load_py_package,
    load_uv_lock_packages,
    normalize_pip_name,
    parse_py_manifest,
    parse_uv_lock_packages,
    render_py_build,
    resolve_pip_deps,
)
from bazel.sync.starlark import (
    HELM_CHART_RULE_NAME,
    IMAGE_MACRO_NAMES,
    RAW_PUSH_RULE_NAMES,
    DiscoveredTargets,
    ImageTarget,
    StarlarkParseError,
    discover_push_targets,
    is_pure_go_build,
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

    def test_toml_fallback_array_of_tables_and_nested_sections_parity(self) -> None:
        sample = """
# Top-level keys before tables
name = "image"
base = "busybox"
build_test = true
flags = [true, false, 42]
entrypoint = ["/usr/local/bin/app"]
cmd = [
    "--listen=:8080",
    "--verbose",  # inline comment
]
digest_visibility = ["//projects/demo:__pkg__"]

[env]
PATH = "/usr/local/bin:/usr/bin:/bin"
"FOO.BAR" = "baz=1"
LITERAL = 'raw\\path'

[system]
packages = [
    "git",
    "ca-certificates",
]

[system.nested]
enabled = false
retries = 3

[[binaries]]
target = "//projects/demo/cmd/server"
dest = "/usr/local/bin/server"
mode = "0755"

[[binaries]]
target = "//projects/demo/cmd/worker"
dest = "/usr/local/bin/worker"

[binaries.meta]
arch = "amd64"

[[files]]
target = "//projects/demo:hook"
dest = "/usr/local/libexec/demo/hook"
mode = "0555"

[[nested.items]]
key = "a"
inline = { x = 1, y = "two" }

[[nested.items]]
key = "b"
"""
        self.assertEqual(_parse_toml_fallback(sample), parse_toml(sample))

    def test_toml_fallback_rejects_malformed_tables(self) -> None:
        bad_cases = [
            "[]\n",
            "[[]]\n",
            "a = 1\n[a]\nb = 2\n",
            "a = 1\n[[a]]\nb = 2\n",
            'x = ["unterminated"\n',
            "dup = 1\ndup = 2\n",
        ]
        for raw in bad_cases:
            with self.subTest(raw=raw):
                with self.assertRaises(ConfigError):
                    _parse_toml_fallback(raw)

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

wolfi_image(
    name = "wolfi_app",
    base = "//bazel/images/bases:static",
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
                    push_label="//projects/demo:wolfi_app.push",
                    info_label="//projects/demo:wolfi_app.info",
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

    def test_finds_each_push_rule_when_it_is_the_only_one(self) -> None:
        for rule in (*IMAGE_MACRO_NAMES, *RAW_PUSH_RULE_NAMES, HELM_CHART_RULE_NAME):
            with self.subTest(rule):
                images, charts = parse_build_file(
                    "projects/demo/BUILD",
                    f'[{rule}(name = "one", publish = True) for _ in range(1)]\n',
                )
                self.assertEqual(len(images) + len(charts), 1)

    def test_syntax_error_raises_starlark_parse_error(self) -> None:
        for source in ("go_image(name = \n", "filegroup(name = \n"):
            with self.subTest(source), self.assertRaises(StarlarkParseError):
                parse_build_file("projects/bad/BUILD", source)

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

    def test_is_pure_go_build(self) -> None:
        pure_cases = {
            "library_only": """
load("@rules_go//go:def.bzl", "go_library")

go_library(
    name = "demo",
    srcs = ["demo.go"],
    importpath = "github.com/jomcgi/homelab/projects/demo",
    visibility = ["//visibility:public"],
)
""",
            "library_binary_and_test": """
# Generated by bazel-sync (gazelle:go). DO NOT EDIT.
load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "demo_lib",
    srcs = ["main.go"],
    importpath = "github.com/jomcgi/homelab/projects/demo",
    visibility = ["//visibility:private"],
)

go_binary(
    name = "demo",
    embed = [":demo_lib"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "demo_test",
    srcs = ["main_test.go"],
    embed = [":demo_lib"],
)
""",
        }
        for label, src in pure_cases.items():
            with self.subTest(pure=label):
                self.assertTrue(is_pure_go_build(src))

        non_pure_cases = {
            "empty": "",
            "comments_only": "# just a comment\n",
            "load_without_rules": 'load("@rules_go//go:def.bzl", "go_library")\n',
            "mixed_with_py_test": """
load("//bazel/tools/pytest:defs.bzl", "py_test")
load("@rules_go//go:def.bzl", "go_library")

go_library(name = "demo", srcs = ["demo.go"])
py_test(name = "check_test", srcs = ["check_test.py"])
""",
            "mixed_with_exports_files": """
load("@rules_go//go:def.bzl", "go_library")

exports_files(["schema.sql"])
go_library(name = "demo", srcs = ["demo.go"])
""",
            "mixed_with_filegroup": """
load("@rules_go//go:def.bzl", "go_library")

filegroup(name = "assets", srcs = ["a.txt"])
go_library(name = "demo", srcs = ["demo.go"])
""",
            "py_test_only": """
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_test(name = "check_test", srcs = ["check_test.py"])
""",
            "exports_files_only": 'exports_files(["README.md"])\n',
            "other_load_source": """
load("//custom:defs.bzl", "go_library")

go_library(name = "demo", srcs = ["demo.go"])
""",
            "top_level_assignment": """
load("@rules_go//go:def.bzl", "go_library")

SRCS = ["demo.go"]
go_library(name = "demo", srcs = SRCS)
""",
            "syntax_error": 'go_library(name = "unterminated\n',
        }
        for label, src in non_pure_cases.items():
            with self.subTest(non_pure=label):
                self.assertFalse(is_pure_go_build(src))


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

    def test_scan_sorts_files_by_kind_and_ignores_symlinks(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            generated = _write(root, "BUILD", f"{GENERATED_HEADER}\n")
            _write(root, "main.go", "package main\n")
            _write(root, "a/py.toml", "")
            # The header does not make these files generated.
            _write(root, "a/image.toml", f"{GENERATED_HEADER}\n")
            _write(root, "a/tool.py", f"{GENERATED_HEADER}\n")
            for name in ("rules.bzl", "deps.bazel", "old.WORKSPACE", "README.md"):
                _write(root, f"a/{name}", f"{GENERATED_HEADER}\n")
            _write(root, "a/b/BUILD.bazel", f"{GAZELLE_GO_HEADER}\n")
            _write(root, "a/b/api.proto", "")
            _write(root, "c/BUILD", "filegroup()\n")
            (root / "links").mkdir()
            for name in ("BUILD", "image.toml", "x.go", "x.py", "x.bzl"):
                (root / "links" / name).symlink_to(generated)

            scan = scan_workspace(root)

        self.assertEqual(
            scan,
            WorkspaceScan(
                build_files=frozenset({"BUILD", "a/b/BUILD.bazel", "c/BUILD"}),
                generated_files=frozenset(
                    {"BUILD", "a/rules.bzl", "a/deps.bazel", "a/old.WORKSPACE"}
                ),
                image_manifests=frozenset({"a/image.toml"}),
                py_manifests=frozenset({"a/py.toml"}),
                py_source_dirs=frozenset({"a"}),
                gazelle_go_files=frozenset({"a/b/BUILD.bazel"}),
                go_source_files=frozenset({"main.go", "a/b/api.proto"}),
                go_source_dirs=frozenset({"", "a/b"}),
            ),
        )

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

    def test_image_toml_tier1_and_tier2_end_to_end_sync(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)

            # Tier 1 image manifest
            _write(
                root,
                "projects/factory/alert-relay/image/image.toml",
                """
base = "static"
repository = "ghcr.io/jomcgi/homelab/projects/factory/alert-relay"
entrypoint = ["/usr/local/bin/alert-relay"]
build_test = true
digest_visibility = ["//projects/factory/chart:__pkg__"]

[[binaries]]
target = "//projects/factory/alert-relay"
dest = "/usr/local/bin/alert-relay"
""",
            )

            # Tier 2 image manifest (with custom apko.yaml & apko.lock.json)
            _write(
                root,
                "projects/factory/v2/worker/image/image.toml",
                """
name = "worker_image"
base = "busybox"
repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/worker"
user = "65532"
workdir = "/workspace"

[env]
PATH = "/usr/local/bin:/usr/bin:/bin"

[system]
packages = ["git"]

[[binaries]]
target = "//projects/factory/v2/worker"
dest = "/usr/local/bin/worker"

[[files]]
target = "//projects/factory/v2/worker:hook"
dest = "/usr/local/libexec/worker/hook"
mode = "0555"
""",
            )
            _write(root, "projects/factory/v2/worker/image/apko.yaml", "contents: {}\n")
            _write(root, "projects/factory/v2/worker/image/apko.lock.json", "{}\n")

            check_before = sync_workspace(root, check=True)
            self.assertFalse(check_before.ok)
            self.assertEqual(
                check_before.created,
                (
                    "bazel/generated.MODULE.bazel",
                    IMAGES_BUILD_PATH,
                    DIGESTS_BUILD_PATH,
                    "projects/factory/alert-relay/image/BUILD",
                    "projects/factory/v2/worker/image/BUILD",
                ),
            )

            synced = sync_workspace(root, check=False)
            self.assertTrue(synced.ok)
            self.assertEqual(len(synced.created), 5)

            # Verify generated BUILD files exist and pass --check
            tier1_build = (root / "projects/factory/alert-relay/image/BUILD").read_text(
                encoding="utf-8"
            )
            self.assertIn('base = "//bazel/images/bases:static"', tier1_build)
            self.assertIn("enable_build_test = True,", tier1_build)

            tier2_build = (root / "projects/factory/v2/worker/image/BUILD").read_text(
                encoding="utf-8"
            )
            self.assertIn('config = "apko.yaml",', tier2_build)
            self.assertIn(
                'contents = "@wolfi_projects_factory_v2_worker_image_lock//:contents",',
                tier2_build,
            )

            # Verify bazel/generated.MODULE.bazel merges bazel.toml and Tier 2 locks
            mod_text = (root / "bazel/generated.MODULE.bazel").read_text(
                encoding="utf-8"
            )
            self.assertIn('name = "app_lock",', mod_text)
            self.assertIn(
                'name = "wolfi_projects_factory_v2_worker_image_lock",', mod_text
            )
            self.assertIn(
                'lock = "//projects/factory/v2/worker/image:apko.lock.json",',
                mod_text,
            )

            # Verify bazel/images/BUILD and bazel/images/digests/BUILD include both image.toml targets
            images_text = (root / IMAGES_BUILD_PATH).read_text(encoding="utf-8")
            self.assertIn(
                '"//projects/factory/alert-relay/image:image.push",',
                images_text,
            )
            self.assertIn(
                '"//projects/factory/v2/worker/image:worker_image.push",',
                images_text,
            )
            digests_text = (root / DIGESTS_BUILD_PATH).read_text(encoding="utf-8")
            self.assertIn(
                '"//projects/factory/alert-relay/image:image.info": '
                '"//projects/factory/alert-relay/image:image.push",',
                digests_text,
            )
            self.assertIn(
                '"//projects/factory/v2/worker/image:worker_image.info": '
                '"//projects/factory/v2/worker/image:worker_image.push",',
                digests_text,
            )

            check_after = sync_workspace(root, check=True)
            self.assertTrue(check_after.ok)
            self.assertEqual(len(check_after.unchanged), 5)

            # Removing an image.toml cleans up its generated BUILD, push target, and lock
            (root / "projects/factory/v2/worker/image/image.toml").unlink()
            cleanup = sync_workspace(root, check=False)
            self.assertTrue(cleanup.ok)
            self.assertEqual(
                cleanup.deleted, ("projects/factory/v2/worker/image/BUILD",)
            )
            self.assertFalse((root / "projects/factory/v2/worker/image/BUILD").exists())
            self.assertNotIn(
                "wolfi_projects_factory_v2_worker_image_lock",
                (root / "bazel/generated.MODULE.bazel").read_text(encoding="utf-8"),
            )
            self.assertNotIn(
                "worker_image.push",
                (root / IMAGES_BUILD_PATH).read_text(encoding="utf-8"),
            )

    def test_image_toml_rejects_overlap_with_allow_manual_build_files(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)
            _write(
                root,
                "projects/app/image.toml",
                'base = "static"\n',
            )
            res = sync_workspace(root, check=True)
            self.assertFalse(res.ok)
            self.assertEqual(res.overlapping_allowlist_entries, ("projects/app/BUILD",))

    def test_image_toml_rejects_conflicting_lock_repo(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)
            _write(
                root,
                "projects/other/image.toml",
                """
base = "busybox"

[system]
packages = ["git"]
lock_repo = "app_lock"
""",
            )
            _write(root, "projects/other/apko.yaml", "contents: {}\n")
            _write(root, "projects/other/apko.lock.json", "{}\n")
            with self.assertRaises(ImageTomlError):
                sync_workspace(root, check=True)

            stdout = io.StringIO()
            stderr = io.StringIO()
            with redirect_stdout(stdout), redirect_stderr(stderr):
                rc = main(["--workspace", str(root), "--check"])
            self.assertEqual(rc, 1)
            self.assertIn("conflicts", stderr.getvalue())

    def test_has_gazelle_go_header(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            gazelle_file = _write(root, "a/BUILD", f"{GAZELLE_GO_HEADER}\n")
            generated_file = _write(root, "b/BUILD", f"{GENERATED_HEADER}\n")
            manual_file = _write(root, "c/BUILD", "# manual\n")
            suffix_file = _write(root, "d/BUILD", f"{GAZELLE_GO_HEADER} extra\n")

            self.assertTrue(has_gazelle_go_header(gazelle_file))
            self.assertFalse(has_generated_header(gazelle_file))
            self.assertFalse(has_gazelle_go_header(generated_file))
            self.assertFalse(has_gazelle_go_header(manual_file))
            self.assertFalse(has_gazelle_go_header(suffix_file))
            self.assertFalse(has_gazelle_go_header(root / "missing/BUILD"))

    def test_seed_go_deletes_stale_keeps_valid_and_enforces_closed_world(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)

            # Valid ephemeral Go BUILD (directory has a .go file)
            _write(root, "projects/goapp/main.go", "package main\n")
            valid_build = _write(
                root,
                "projects/goapp/BUILD",
                f'{GAZELLE_GO_HEADER}\nload("@rules_go//go:def.bzl", "go_library")\n',
            )
            old_mtime = 1_700_000_000
            os.utime(valid_build, (old_mtime, old_mtime))

            # Stale ephemeral Go BUILD (no .go files in directory)
            stale_build = _write(
                root,
                "projects/removed/BUILD",
                f'{GAZELLE_GO_HEADER}\nload("@rules_go//go:def.bzl", "go_library")\n',
            )

            res = sync_workspace(root, seed_go=True)
            self.assertTrue(res.ok)
            self.assertEqual(res.deleted, ("projects/removed/BUILD",))
            self.assertFalse(stale_build.exists())
            self.assertTrue(valid_build.exists())
            self.assertEqual(int(valid_build.stat().st_mtime), old_mtime)

            # Unlisted non-Go manual BUILD still fails closed-world under --seed-go
            _write(root, "projects/rogue/BUILD", 'exports_files(["a.txt"])\n')
            rogue_res = sync_workspace(root, seed_go=True)
            self.assertFalse(rogue_res.ok)
            self.assertEqual(rogue_res.unlisted_build_files, ("projects/rogue/BUILD",))

    def test_post_gazelle_stamps_pure_go_idempotently_and_rejects_unlisted(
        self,
    ) -> None:
        pure_go_content = (
            'load("@rules_go//go:def.bzl", "go_library")\n'
            "\n"
            "go_library(\n"
            '    name = "svc",\n'
            '    srcs = ["svc.go"],\n'
            '    importpath = "github.com/jomcgi/homelab/projects/svc",\n'
            '    visibility = ["//visibility:public"],\n'
            ")\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)

            # Newly generated Go BUILD without header yet
            _write(root, "projects/svc/svc.go", "package svc\n")
            svc_build = _write(root, "projects/svc/BUILD", pure_go_content)

            # Stale stamped Go BUILD in a directory without .go files
            stale_build = _write(
                root,
                "projects/oldsvc/BUILD",
                f"{GAZELLE_GO_HEADER}\n{pure_go_content}",
            )

            first = sync_workspace(root, post_gazelle=True)
            self.assertTrue(first.ok)
            self.assertIn("projects/svc/BUILD", first.updated)
            self.assertEqual(first.deleted, ("projects/oldsvc/BUILD",))
            self.assertFalse(stale_build.exists())
            self.assertEqual(
                svc_build.read_text(encoding="utf-8"),
                f"{GAZELLE_GO_HEADER}\n{pure_go_content}",
            )

            # Second --post-gazelle run is idempotent and preserves mtime
            old_mtime = 1_700_000_000
            os.utime(svc_build, (old_mtime, old_mtime))
            second = sync_workspace(root, post_gazelle=True)
            self.assertTrue(second.ok)
            self.assertTrue(second.up_to_date)
            self.assertEqual(int(svc_build.stat().st_mtime), old_mtime)

            # Unlisted mixed BUILD in a dir WITH .go files is rejected without stamping
            _write(root, "projects/mixed/main.go", "package main\n")
            mixed_content = (
                'load("@rules_go//go:def.bzl", "go_library")\n'
                'load("//bazel/tools/pytest:defs.bzl", "py_test")\n'
                'go_library(name = "mixed", srcs = ["main.go"])\n'
                'py_test(name = "mixed_test", srcs = ["mixed_test.py"])\n'
            )
            mixed_build = _write(root, "projects/mixed/BUILD", mixed_content)
            mixed_res = sync_workspace(root, post_gazelle=True)
            self.assertFalse(mixed_res.ok)
            self.assertEqual(mixed_res.unlisted_build_files, ("projects/mixed/BUILD",))
            self.assertEqual(mixed_build.read_text(encoding="utf-8"), mixed_content)
            mixed_build.unlink()

            # Unlisted pure Go BUILD in a dir with NO .go files is rejected without stamping
            nogo_build = _write(root, "projects/nogo/BUILD", pure_go_content)
            nogo_res = sync_workspace(root, post_gazelle=True)
            self.assertFalse(nogo_res.ok)
            self.assertEqual(nogo_res.unlisted_build_files, ("projects/nogo/BUILD",))
            self.assertEqual(nogo_build.read_text(encoding="utf-8"), pure_go_content)

    def test_check_accepts_valid_ephemeral_go_and_flags_stale_or_overlap(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)

            go_src = _write(root, "projects/goapp/app.go", "package goapp\n")
            go_build = _write(
                root,
                "projects/goapp/BUILD",
                f'{GAZELLE_GO_HEADER}\nload("@rules_go//go:def.bzl", "go_library")\n'
                'go_library(name = "goapp", srcs = ["app.go"])\n',
            )
            self.assertTrue(sync_workspace(root, check=False).ok)

            # Valid stamped Go BUILD passes --check
            ok_check = sync_workspace(root, check=True)
            self.assertTrue(ok_check.ok)
            self.assertEqual(ok_check.unlisted_build_files, ())
            self.assertEqual(ok_check.deleted, ())

            # Deleting all .go files makes it stale -> --check fails without deleting
            go_src.unlink()
            stale_check = sync_workspace(root, check=True)
            self.assertFalse(stale_check.ok)
            self.assertEqual(stale_check.deleted, ("projects/goapp/BUILD",))
            self.assertTrue(go_build.exists())

            # Default sync deletes the stale ephemeral Go BUILD
            cleanup = sync_workspace(root, check=False)
            self.assertTrue(cleanup.ok)
            self.assertEqual(cleanup.deleted, ("projects/goapp/BUILD",))
            self.assertFalse(go_build.exists())

            # Stamped Go BUILD overlapping allow_manual_build_files fails closed-world
            _write(root, "projects/app/main.go", "package app\n")
            _write(
                root,
                "projects/app/BUILD",
                f'{GAZELLE_GO_HEADER}\nload("@rules_go//go:def.bzl", "go_library")\n',
            )
            overlap = sync_workspace(root, check=True)
            self.assertFalse(overlap.ok)
            self.assertEqual(
                overlap.overlapping_allowlist_entries, ("projects/app/BUILD",)
            )

    def test_check_flag_rejects_mutating_go_flags(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_workspace(root)

            with self.assertRaises(ValueError):
                sync_workspace(root, check=True, seed_go=True)
            with self.assertRaises(ValueError):
                sync_workspace(root, check=True, post_gazelle=True)

            for flags in (["--check", "--seed-go"], ["--check", "--post-gazelle"]):
                with self.subTest(flags=flags):
                    stdout = io.StringIO()
                    stderr = io.StringIO()
                    with redirect_stdout(stdout), redirect_stderr(stderr):
                        rc = main(["--workspace", str(root), *flags])
                    self.assertEqual(rc, 2)
                    self.assertIn("--check", stderr.getvalue())


def _find_buildifier() -> str | None:
    candidate = Path.home() / ".cache/homelab-tools-v2/usr/bin/buildifier"
    if candidate.is_file():
        return str(candidate)
    return shutil.which("buildifier")


class ImageTomlTest(unittest.TestCase):
    def test_default_lock_repo_derivation(self) -> None:
        self.assertEqual(
            default_lock_repo("projects/factory/v2/worker/image"),
            "wolfi_projects_factory_v2_worker_image_lock",
        )
        self.assertEqual(
            default_lock_repo("projects/factory/alert-relay/image"),
            "wolfi_projects_factory_alert_relay_image_lock",
        )
        self.assertEqual(default_lock_repo(""), "wolfi_root_lock")

    def test_tier1_minimal_no_binaries_or_files(self) -> None:
        manifest = parse_image_manifest(
            'base = "static"\n',
            "projects/demo/image/image.toml",
        )
        self.assertFalse(manifest.is_tier2)
        self.assertIsNone(manifest.lock_repo)
        self.assertIsNone(manifest.apko_lock_label)
        self.assertEqual(manifest.build_relpath, "projects/demo/image/BUILD")
        self.assertEqual(
            render_image_build(manifest),
            """# Generated by bazel-sync. DO NOT EDIT.
# gazelle:ignore

load("//bazel/tools/oci:wolfi_image.bzl", "wolfi_image")

wolfi_image(
    name = "image",
    base = "//bazel/images/bases:static",
)
""",
        )

    def test_tier1_full_options_binaries_and_files(self) -> None:
        raw = """
name = "relay"
base = "busybox"
repository = "ghcr.io/jomcgi/homelab/projects/factory/alert-relay"
entrypoint = ["/usr/local/bin/alert-relay"]
cmd = ["--port=8080", "--log-format=json"]
workdir = "/var/run/relay"
user = "65532"
build_test = true
digest_visibility = ["//projects/factory/chart:__pkg__"]

[env]
Z_VAR = "last"
PATH = "/usr/local/bin:/usr/bin:/bin"

[[binaries]]
target = "//projects/factory/alert-relay:alert-relay"
dest = "/usr/local/bin/alert-relay"

[[files]]
target = "//projects/factory/push-guard:pre-receive"
dest = "/usr/local/libexec/factory-push-guard/pre-receive"
mode = "0555"

[[files]]
target = "seed.sh"
dest = "/usr/local/libexec/factory-push-guard/seed.sh"
"""
        manifest = parse_image_manifest(
            raw, "projects/factory/alert-relay/image/image.toml"
        )
        rendered = render_image_build(manifest)
        self.assertEqual(
            rendered,
            """# Generated by bazel-sync. DO NOT EDIT.
# gazelle:ignore

load("@aspect_bazel_lib//lib:tar.bzl", "tar")
load("@aspect_bazel_lib//lib:transitions.bzl", "platform_transition_filegroup")
load("//bazel/tools/oci:wolfi_image.bzl", "wolfi_image")

platform_transition_filegroup(
    name = "alert_relay_amd64_bin",
    srcs = ["//projects/factory/alert-relay"],
    target_platform = "@rules_go//go/toolchain:linux_amd64",
)

tar(
    name = "relay_layer_amd64",
    srcs = [
        "seed.sh",
        ":alert_relay_amd64_bin",
        "//projects/factory/push-guard:pre-receive",
    ],
    mtree = [
        "./usr/local/bin/alert-relay type=file content=$(execpath :alert_relay_amd64_bin) mode=0755 uid=0 gid=0 time=1672560000",
        "./usr/local/libexec/factory-push-guard/pre-receive type=file content=$(execpath //projects/factory/push-guard:pre-receive) mode=0555 uid=0 gid=0 time=1672560000",
        "./usr/local/libexec/factory-push-guard/seed.sh type=file content=$(execpath seed.sh) mode=0644 uid=0 gid=0 time=1672560000",
    ],
)

wolfi_image(
    name = "relay",
    base = "//bazel/images/bases:busybox",
    cmd = [
        "--port=8080",
        "--log-format=json",
    ],
    digest_visibility = ["//projects/factory/chart:__pkg__"],
    enable_build_test = True,
    entrypoint = ["/usr/local/bin/alert-relay"],
    env = {
        "PATH": "/usr/local/bin:/usr/bin:/bin",
        "Z_VAR": "last",
    },
    repository = "ghcr.io/jomcgi/homelab/projects/factory/alert-relay",
    tars = [":relay_layer_amd64"],
    user = "65532",
    workdir = "/var/run/relay",
)
""",
        )

    def test_files_only_omits_transition_load_and_deduplicates_srcs(self) -> None:
        raw = """
base = "python3.13"

[[files]]
target = "//projects/demo:config.yaml"
dest = "/etc/demo/config.yaml"

[[files]]
target = "//projects/demo:config.yaml"
dest = "/etc/demo/config.bak.yaml"
mode = "0444"
"""
        manifest = parse_image_manifest(raw, "projects/demo/image.toml")
        rendered = render_image_build(manifest)
        self.assertIn('load("@aspect_bazel_lib//lib:tar.bzl", "tar")', rendered)
        self.assertNotIn("platform_transition_filegroup", rendered)
        self.assertIn('srcs = ["//projects/demo:config.yaml"],', rendered)
        self.assertIn('base = "//bazel/images/bases:python3.13",', rendered)

    def test_duplicate_binary_basenames_deduplicated_deterministically(self) -> None:
        raw = """
base = "static"

[[binaries]]
target = "//projects/a:tool"
dest = "/usr/local/bin/my-tool"

[[binaries]]
target = "//projects/b:tool"
dest = "/usr/local/libexec/my-tool"
mode = "0555"
"""
        manifest = parse_image_manifest(raw, "projects/demo/image.toml")
        rendered = render_image_build(manifest)
        self.assertIn('name = "my_tool_amd64_bin",', rendered)
        self.assertIn('name = "my_tool_2_amd64_bin",', rendered)
        self.assertIn(
            "content=$(execpath :my_tool_amd64_bin) mode=0755",
            rendered,
        )
        self.assertIn(
            "content=$(execpath :my_tool_2_amd64_bin) mode=0555",
            rendered,
        )

    def test_tier2_default_and_custom_lock_repo_and_disk_validation(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            rel = "projects/factory/v2/worker/image/image.toml"
            _write(
                root,
                rel,
                """
base = "busybox"

[system]
packages = ["git"]

[[binaries]]
target = "//projects/factory/v2/worker"
dest = "/usr/local/bin/worker"
""",
            )
            # Missing both apko.yaml and apko.lock.json
            with self.assertRaises(ImageTomlError) as ctx:
                load_image_manifest(root, rel)
            self.assertIn("apko.yaml", str(ctx.exception))
            self.assertIn("apko.lock.json", str(ctx.exception))

            # Add apko.yaml only -> still fails on apko.lock.json
            _write(root, "projects/factory/v2/worker/image/apko.yaml", "contents: {}\n")
            with self.assertRaises(ImageTomlError) as ctx:
                load_image_manifest(root, rel)
            self.assertIn("apko.lock.json", str(ctx.exception))

            # Add apko.lock.json -> succeeds with default lock repo
            _write(root, "projects/factory/v2/worker/image/apko.lock.json", "{}\n")
            manifest = load_image_manifest(root, rel)
            self.assertTrue(manifest.is_tier2)
            self.assertEqual(
                manifest.lock_repo,
                "wolfi_projects_factory_v2_worker_image_lock",
            )
            self.assertEqual(
                manifest.apko_lock_label,
                "//projects/factory/v2/worker/image:apko.lock.json",
            )
            rendered = render_image_build(manifest)
            self.assertIn('config = "apko.yaml",', rendered)
            self.assertIn(
                'contents = "@wolfi_projects_factory_v2_worker_image_lock//:contents",',
                rendered,
            )
            self.assertNotIn("base =", rendered)

            # Custom lock_repo override
            _write(
                root,
                rel,
                """
base = "busybox"

[system]
packages = ["git"]
lock_repo = "custom_worker_lock"
""",
            )
            custom = load_image_manifest(root, rel)
            self.assertEqual(custom.lock_repo, "custom_worker_lock")
            self.assertIn(
                'contents = "@custom_worker_lock//:contents",',
                render_image_build(custom),
            )

            # Empty packages stays Tier 1 even without apko files
            _write(
                root,
                "projects/tier1/image.toml",
                'base = "static"\n\n[system]\npackages = []\n',
            )
            tier1 = load_image_manifest(root, "projects/tier1/image.toml")
            self.assertFalse(tier1.is_tier2)
            self.assertIsNone(tier1.lock_repo)

    def test_rejects_invalid_image_toml_schemas(self) -> None:
        cases = [
            ("missing base", 'name = "image"\n'),
            ("invalid base", 'base = "ubuntu"\n'),
            ("unknown top key", 'base = "static"\nunknown = true\n'),
            ("invalid target name", 'name = "bad/name"\nbase = "static"\n'),
            ("non-bool build_test", 'base = "static"\nbuild_test = "yes"\n'),
            ("non-str env value", 'base = "static"\n[env]\nPORT = 8080\n'),
            (
                "unknown system key",
                'base = "static"\n[system]\npackages = ["git"]\nextra = 1\n',
            ),
            (
                "lock_repo without packages",
                'base = "static"\n[system]\nlock_repo = "unused_lock"\n',
            ),
            (
                "invalid lock_repo name",
                'base = "static"\n[system]\npackages = ["git"]\nlock_repo = "1bad"\n',
            ),
            (
                "relative dest",
                'base = "static"\n[[binaries]]\ntarget = "//a:b"\ndest = "usr/bin/b"\n',
            ),
            (
                "dest with parent traversal",
                'base = "static"\n[[binaries]]\ntarget = "//a:b"\ndest = "/usr/../bin/b"\n',
            ),
            (
                "invalid mode",
                'base = "static"\n[[binaries]]\ntarget = "//a:b"\ndest = "/bin/b"\nmode = "999"\n',
            ),
            (
                "duplicate dest across binaries and files",
                (
                    'base = "static"\n'
                    '[[binaries]]\ntarget = "//a:b"\ndest = "/bin/x"\n'
                    '[[files]]\ntarget = "//a:c"\ndest = "/bin/x"\n'
                ),
            ),
            (
                "missing binary target",
                'base = "static"\n[[binaries]]\ndest = "/bin/b"\n',
            ),
            (
                "unknown binary key",
                'base = "static"\n[[binaries]]\ntarget = "//a:b"\ndest = "/bin/b"\nfoo = "bar"\n',
            ),
        ]
        for label, raw in cases:
            with self.subTest(case=label):
                with self.assertRaises(ImageTomlError):
                    parse_image_manifest(raw, "projects/demo/image.toml")

    def test_generated_builds_pass_buildifier_check(self) -> None:
        buildifier = _find_buildifier()
        if buildifier is None:
            self.skipTest("buildifier binary not found")

        samples = {
            "tier1_minimal": 'base = "static"\n',
            "tier1_single_binary": """
base = "static"
repository = "ghcr.io/jomcgi/homelab/projects/demo"
entrypoint = ["/usr/local/bin/demo"]
build_test = true

[[binaries]]
target = "//projects/demo:demo"
dest = "/usr/local/bin/demo"
""",
            "tier1_files_only": """
base = "python3.13"
cmd = ["python3", "/app/main.py"]
workdir = "/app"
user = "65532"

[env]
PYTHONDONTWRITEBYTECODE = "1"

[[files]]
target = "//projects/demo:main.py"
dest = "/app/main.py"
""",
            "tier2_multi_binary_and_files": """
name = "worker"
base = "busybox"
repository = "ghcr.io/jomcgi/homelab/projects/factory/v2/worker"
entrypoint = ["/usr/local/bin/worker", "--run"]
cmd = ["--workers=4"]
digest_visibility = [
    "//projects/factory/chart:__pkg__",
    "//projects/factory/deploy:__pkg__",
]
build_test = true
user = "65532"
workdir = "/workspace"

[env]
HOME = "/tmp"
PATH = "/usr/local/bin:/usr/bin:/bin"

[system]
packages = ["git", "openssh-client"]

[[binaries]]
target = "//projects/factory/v2/worker:worker"
dest = "/usr/local/bin/worker"

[[binaries]]
target = "//projects/factory/v2/helper"
dest = "/usr/local/libexec/worker/worker"
mode = "0555"

[[files]]
target = "seed.sh"
dest = "/usr/local/libexec/worker/seed.sh"
mode = "0555"

[[files]]
target = "@ext//pkg:tool"
dest = "/usr/local/bin/ext-tool"
mode = "0755"
""",
        }

        for case_name, raw in samples.items():
            with self.subTest(case=case_name):
                manifest = parse_image_manifest(
                    raw, f"projects/{case_name}/image/image.toml"
                )
                rendered = render_image_build(manifest)
                proc = subprocess.run(
                    [buildifier, "--mode=check", "-type=build"],
                    input=rendered,
                    check=False,
                    capture_output=True,
                    text=True,
                )
                self.assertEqual(
                    proc.returncode,
                    0,
                    f"buildifier --mode=check failed for {case_name}:\n"
                    f"stdout={proc.stdout}\nstderr={proc.stderr}\n"
                    f"rendered:\n{rendered}",
                )


class PythonGenTest(unittest.TestCase):
    def test_normalize_pip_name_and_uv_lock_parsing(self) -> None:
        self.assertEqual(normalize_pip_name("PyYAML"), "pyyaml")
        self.assertEqual(normalize_pip_name("markdown-it-py"), "markdown_it_py")
        self.assertEqual(normalize_pip_name("zope.interface"), "zope_interface")
        self.assertEqual(normalize_pip_name("foo--bar__baz"), "foo_bar_baz")

        sample_lock = """
version = 1

[[package]]
name = "homelab"
version = "0.1.0"
source = { virtual = "." }

[[package]]
name = "PyYAML"
version = "6.0.2"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "markdown-it-py"
version = "3.0.0"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "local-editable"
version = "0.1.0"
source = { editable = "../local" }
"""
        pkgs = parse_uv_lock_packages(sample_lock)
        self.assertEqual(pkgs, frozenset({"pyyaml", "markdown_it_py"}))
        self.assertNotIn("homelab", pkgs)
        self.assertNotIn("local_editable", pkgs)

        repo_root = Path(__file__).resolve().parents[2]
        if (repo_root / "uv.lock").is_file():
            repo_pkgs = load_uv_lock_packages(repo_root)
            self.assertIn("pytest", repo_pkgs)
            self.assertIn("pyyaml", repo_pkgs)
            self.assertNotIn("homelab", repo_pkgs)

    def test_extract_imports_and_resolve_aliases_stdlib_and_siblings(self) -> None:
        src = """
from __future__ import annotations

import json
import os.path
import yaml
import PIL.Image
import jwt
from google.protobuf import message
import grpc
from markdown_it import MarkdownIt
from dateutil import parser
import multipart
from dotenv import load_dotenv
from bs4 import BeautifulSoup
import cv2
from sklearn.linear_model import LinearRegression
import httpx
import local_helper
from . import sibling_rel
from ..parent import ignored_rel
from projects.shared import thing
"""
        imported = extract_imported_modules(src, filename="sample.py")
        self.assertNotIn("sibling_rel", imported)
        self.assertNotIn("parent", imported)
        self.assertIn("yaml", imported)
        self.assertIn("PIL", imported)

        uv_packages = frozenset(
            {
                "httpx",
                "local_helper",
                *IMPORT_TO_DIST_ALIASES.values(),
            }
        )
        resolved = resolve_pip_deps(
            imported,
            uv_packages=uv_packages,
            local_modules=frozenset({"local_helper"}),
        )
        self.assertEqual(
            resolved,
            (
                "@pip//beautifulsoup4",
                "@pip//grpcio",
                "@pip//httpx",
                "@pip//markdown_it_py",
                "@pip//opencv_python",
                "@pip//pillow",
                "@pip//protobuf",
                "@pip//pyjwt",
                "@pip//python_dateutil",
                "@pip//python_dotenv",
                "@pip//python_multipart",
                "@pip//pyyaml",
                "@pip//scikit_learn",
            ),
        )

    def test_extract_imports_from_every_kind_of_block(self) -> None:
        src = """
if x:
    import m_if
elif y:
    import m_elif
else:
    import m_else
for i in x:
    import m_for
else:
    import m_for_else
while x:
    import m_while
try:
    import m_try
except A:
    import m_except
else:
    import m_try_else
finally:
    import m_finally
with a as b:
    import m_with
class C:
    import m_class
    async def f(self):
        async with a:
            from m_deep.sub import name
def g():
    match x:
        case [1, *_]:
            import m_case
"""
        self.assertEqual(
            extract_imported_modules(src),
            {word.split(".")[0] for word in src.split() if word.startswith("m_")},
        )

    def test_extract_imports_syntax_error_raises_py_toml_error(self) -> None:
        with self.assertRaises(PyTomlError):
            extract_imported_modules("def broken(:\n", filename="broken.py")

    def test_parse_py_manifest_defaults_full_and_fallback_parity(self) -> None:
        default_manifest = parse_py_manifest("", "projects/bosun/hermes/py.toml")
        self.assertEqual(default_manifest.name, "hermes")
        self.assertEqual(default_manifest.visibility, ("//visibility:public",))
        self.assertEqual(default_manifest.build_relpath, "projects/bosun/hermes/BUILD")

        full_raw = """
name = "custom_pkg"
visibility = ["//projects/demo:__subpackages__"]
imports = ["."]
extra_deps = ["//projects/shared:lib"]
test_deps = ["//projects/shared:fixtures"]
test_data = ["testdata.json"]
exclude = ["scratch.py"]

[test_env]
Z_KEY = "last"
A_KEY = "first"

[[binaries]]
name = "cli"
main = "cli.py"
deps = ["//projects/shared:cli_helper"]
data = ["config.yaml"]
"""
        self.assertEqual(_parse_toml_fallback(full_raw), parse_toml(full_raw))
        manifest = parse_py_manifest(full_raw, "projects/demo/py.toml")
        self.assertEqual(manifest.name, "custom_pkg")
        self.assertEqual(manifest.imports, (".",))
        self.assertEqual(manifest.extra_deps, ("//projects/shared:lib",))
        self.assertEqual(manifest.test_deps, ("//projects/shared:fixtures",))
        self.assertEqual(manifest.test_data, ("testdata.json",))
        self.assertEqual(manifest.test_env, (("A_KEY", "first"), ("Z_KEY", "last")))
        self.assertEqual(manifest.exclude, ("scratch.py",))
        self.assertEqual(len(manifest.binaries), 1)
        self.assertEqual(manifest.binaries[0].name, "cli")
        self.assertEqual(manifest.binaries[0].main, "cli.py")

    def test_parse_py_manifest_rejects_invalid_schemas(self) -> None:
        cases = [
            ("unknown key", "unknown = true\n"),
            ("invalid target name", 'name = "bad/name"\n'),
            ("non-list visibility", 'visibility = "//visibility:public"\n'),
            ("non-str test_env value", "[test_env]\nPORT = 8080\n"),
            ("path in exclude", 'exclude = ["sub/file.py"]\n'),
            ("missing binary name", '[[binaries]]\nmain = "tool.py"\n'),
            ("missing binary main", '[[binaries]]\nname = "tool"\n'),
            ("non-py binary main", '[[binaries]]\nname = "tool"\nmain = "tool.sh"\n'),
            (
                "duplicate binary name",
                (
                    '[[binaries]]\nname = "tool"\nmain = "a.py"\n'
                    '[[binaries]]\nname = "tool"\nmain = "b.py"\n'
                ),
            ),
            (
                "unknown binary key",
                '[[binaries]]\nname = "tool"\nmain = "a.py"\nextra = 1\n',
            ),
        ]
        for label, raw in cases:
            with self.subTest(case=label):
                with self.assertRaises(PyTomlError):
                    parse_py_manifest(raw, "projects/demo/py.toml")

    def test_load_and_render_library_binary_and_tests(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "projects/demo/py.toml",
                """
visibility = ["//:__subpackages__"]
imports = ["."]
extra_deps = ["//projects/shared:shared"]
test_deps = ["//projects/shared:testutil"]
test_data = ["fixture.json"]
test_env = { MODE = "test", ALPHA = "1" }
exclude = ["scratch.py"]

[[binaries]]
name = "tool"
main = "tool.py"
deps = ["//projects/shared:cli_lib"]
data = ["banner.txt"]
""",
            )
            _write(root, "projects/demo/__init__.py", "")
            _write(root, "projects/demo/core.py", "import yaml\nimport json\n")
            _write(root, "projects/demo/scratch.py", "import httpx\n")
            _write(root, "projects/demo/tool.py", "import click\nimport core\n")
            _write(
                root,
                "projects/demo/core_test.py",
                "import pytest\nimport httpx\nfrom projects.demo import core\n",
            )

            uv_pkgs = frozenset({"click", "httpx", "pytest", "pyyaml"})
            pkg = load_py_package(root, "projects/demo/py.toml", uv_packages=uv_pkgs)
            rendered = render_py_build(pkg)
            self.assertEqual(
                rendered,
                """# Generated by bazel-sync. DO NOT EDIT.
# gazelle:ignore

load("@aspect_rules_py//py:defs.bzl", "py_library")
load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")
load("//bazel/tools/pytest:defs.bzl", "py_test")

py_library(
    name = "demo",
    srcs = [
        "__init__.py",
        "core.py",
    ],
    imports = ["."],
    visibility = ["//:__subpackages__"],
    deps = [
        "//projects/shared",
        "@pip//pyyaml",
    ],
)

py_venv_binary(
    name = "tool",
    srcs = ["tool.py"],
    data = ["banner.txt"],
    main = "tool.py",
    visibility = ["//:__subpackages__"],
    deps = [
        ":demo",
        "//projects/shared:cli_lib",
        "@pip//click",
    ],
)

py_test(
    name = "core_test",
    srcs = ["core_test.py"],
    data = ["fixture.json"],
    env = {
        "ALPHA": "1",
        "MODE": "test",
    },
    deps = [
        ":demo",
        "//projects/shared:testutil",
        "@pip//httpx",
        "@pip//pytest",
    ],
)
""",
            )

    def test_load_binary_only_test_only_and_validation_errors(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            uv_pkgs = frozenset({"click", "pytest"})

            # Binary-only package omits py_library and py_test loads
            _write(
                root,
                "projects/binonly/py.toml",
                '[[binaries]]\nname = "binonly"\nmain = "main.py"\n',
            )
            _write(root, "projects/binonly/main.py", "import click\n")
            bin_rendered = render_py_build(
                load_py_package(root, "projects/binonly/py.toml", uv_packages=uv_pkgs)
            )
            self.assertNotIn("py_library", bin_rendered)
            self.assertNotIn("py_test", bin_rendered)
            self.assertIn(
                'load("//bazel/tools/py_binary:defs.bzl", "py_venv_binary")',
                bin_rendered,
            )
            self.assertIn('deps = ["@pip//click"],', bin_rendered)

            # Test-only package omits py_library and propagates imports to py_test
            _write(root, "projects/testonly/py.toml", 'imports = ["."]\n')
            _write(root, "projects/testonly/smoke_test.py", "import pytest\n")
            test_rendered = render_py_build(
                load_py_package(root, "projects/testonly/py.toml", uv_packages=uv_pkgs)
            )
            self.assertNotIn("py_library", test_rendered)
            self.assertIn('imports = ["."],', test_rendered)
            self.assertIn('deps = ["@pip//pytest"],', test_rendered)

            # Missing binary main raises PyTomlError
            _write(
                root,
                "projects/missing_main/py.toml",
                '[[binaries]]\nname = "cli"\nmain = "absent.py"\n',
            )
            with self.assertRaises(PyTomlError):
                load_py_package(
                    root, "projects/missing_main/py.toml", uv_packages=uv_pkgs
                )

            # Empty directory raises PyTomlError
            _write(root, "projects/empty/py.toml", "")
            with self.assertRaises(PyTomlError):
                load_py_package(root, "projects/empty/py.toml", uv_packages=uv_pkgs)

            # Target name collision between library and binary raises PyTomlError
            _write(
                root,
                "projects/collide/py.toml",
                '[[binaries]]\nname = "collide"\nmain = "cli.py"\n',
            )
            _write(root, "projects/collide/lib.py", "x = 1\n")
            _write(root, "projects/collide/cli.py", "x = 2\n")
            with self.assertRaises(PyTomlError):
                load_py_package(root, "projects/collide/py.toml", uv_packages=uv_pkgs)

    def test_generated_python_builds_pass_buildifier_check(self) -> None:
        buildifier = _find_buildifier()
        if buildifier is None:
            self.skipTest("buildifier binary not found")

        uv_pkgs = frozenset({"click", "httpx", "pytest", "pyyaml"})
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cases = {
                "hermes_like": {
                    "py.toml": 'name = "hermes"\nvisibility = ["//:__subpackages__"]\n',
                    "__init__.py": "",
                    "checkpoint.py": "import sqlite3\n",
                    "checkpoint_test.py": "import pytest\n",
                },
                "full_featured": {
                    "py.toml": """
imports = ["."]
extra_deps = ["//projects/shared:shared"]
test_deps = ["//projects/shared:fixtures"]
test_data = ["b.json", "a.json"]
test_env = { B = "2", A = "1" }

[[binaries]]
name = "runner"
main = "runner.py"
deps = ["//projects/shared:cli"]
data = ["cfg.yaml"]
""",
                    "__init__.py": "",
                    "app.py": "import yaml\n",
                    "runner.py": "import click\n",
                    "app_test.py": "import pytest\nimport httpx\n",
                },
                "binary_only": {
                    "py.toml": '[[binaries]]\nname = "tool"\nmain = "tool.py"\n',
                    "tool.py": "import click\n",
                },
                "test_only": {
                    "py.toml": 'imports = ["."]\n',
                    "unit_test.py": "import pytest\n",
                },
            }

            for case_name, files in cases.items():
                with self.subTest(case=case_name):
                    for rel_name, content in files.items():
                        _write(root, f"projects/{case_name}/{rel_name}", content)
                    pkg = load_py_package(
                        root, f"projects/{case_name}/py.toml", uv_packages=uv_pkgs
                    )
                    rendered = render_py_build(pkg)
                    proc = subprocess.run(
                        [buildifier, "--mode=check", "-type=build"],
                        input=rendered,
                        check=False,
                        capture_output=True,
                        text=True,
                    )
                    self.assertEqual(
                        proc.returncode,
                        0,
                        f"buildifier --mode=check failed for {case_name}:\n"
                        f"stdout={proc.stdout}\nstderr={proc.stderr}\n"
                        f"rendered:\n{rendered}",
                    )

    def test_py_toml_end_to_end_sync_cleanup_and_collisions(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "bazel.toml",
                '[sync]\ngenerated_module = "bazel/generated.MODULE.bazel"\n',
            )
            _write(
                root,
                "uv.lock",
                """
version = 1

[[package]]
name = "pytest"
version = "8.0.0"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "pyyaml"
version = "6.0.2"
source = { registry = "https://pypi.org/simple" }
""",
            )
            _write(
                root,
                "projects/pyapp/py.toml",
                'visibility = ["//:__subpackages__"]\n',
            )
            _write(root, "projects/pyapp/__init__.py", "")
            _write(root, "projects/pyapp/app.py", "import yaml\n")
            _write(root, "projects/pyapp/app_test.py", "import pytest\n")

            check_before = sync_workspace(root, check=True)
            self.assertFalse(check_before.ok)
            self.assertIn("projects/pyapp/BUILD", check_before.created)

            synced = sync_workspace(root, check=False)
            self.assertTrue(synced.ok)
            build_path = root / "projects/pyapp/BUILD"
            self.assertTrue(has_generated_header(build_path))
            build_text = build_path.read_text(encoding="utf-8")
            self.assertIn('deps = ["@pip//pyyaml"],', build_text)
            self.assertIn('":pyapp",', build_text)
            self.assertIn('"@pip//pytest",', build_text)

            # Second sync preserves mtime and passes --check
            old_mtime = 1_700_000_000
            os.utime(build_path, (old_mtime, old_mtime))
            second = sync_workspace(root, check=False)
            self.assertTrue(second.ok)
            self.assertTrue(second.up_to_date)
            self.assertEqual(int(build_path.stat().st_mtime), old_mtime)
            self.assertTrue(sync_workspace(root, check=True).ok)

            # Collision with image.toml in the same directory fails with PyTomlError
            _write(root, "projects/pyapp/image.toml", 'base = "static"\n')
            with self.assertRaises(PyTomlError):
                sync_workspace(root, check=True)
            stdout = io.StringIO()
            stderr = io.StringIO()
            with redirect_stdout(stdout), redirect_stderr(stderr):
                rc = main(["--workspace", str(root), "--check"])
            self.assertEqual(rc, 1)
            self.assertIn("collides", stderr.getvalue())
            (root / "projects/pyapp/image.toml").unlink()

            # Removing py.toml keeps projects/pyapp/BUILD via zero-manifest auto-discovery
            (root / "projects/pyapp/py.toml").unlink()
            auto = sync_workspace(root, check=False)
            self.assertTrue(auto.ok)
            self.assertTrue(build_path.exists())

            # Adding the directory to [python].exclude_dirs deletes stale generated BUILD
            _write(
                root,
                "bazel.toml",
                '[sync]\ngenerated_module = "bazel/generated.MODULE.bazel"\n'
                "allow_manual_build_files = []\n\n"
                '[python]\nexclude_dirs = ["projects/pyapp"]\n',
            )
            cleanup = sync_workspace(root, check=False)
            self.assertTrue(cleanup.ok)
            self.assertEqual(cleanup.deleted, ("projects/pyapp/BUILD",))
            self.assertFalse(build_path.exists())

    def test_zero_manifest_and_bazel_toml_python_packages(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "uv.lock",
                '[[package]]\nname = "pytest"\nversion = "9.1.1"\n\n'
                '[[package]]\nname = "pyyaml"\nversion = "6.0.3"\n',
            )
            _write(
                root,
                "bazel.toml",
                """[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = []

[python]
exclude_dirs = ["projects/ignored"]

[python.packages."projects/override"]
exclude = ["helper.py"]
exports_files = ["config.yaml"]
exports_files_visibility = ["//projects/other:__pkg__"]
filegroups = [
    { name = "inputs", glob = ["*.yaml"], exclude = ["BUILD"], visibility = ["//projects:__pkg__"] },
]
test_size = "medium"
test_args = ["$(rootpath check_test.py)"]
test_data_glob = ["*.yaml"]
test_data = ["@multitool//tools/kustomize"]
test_env = { KUSTOMIZE_BIN = "$(rootpath @multitool//tools/kustomize)" }
target_compatible_with = ["@platforms//cpu:x86_64", "@platforms//os:linux"]
""",
            )
            # Zero-manifest package
            _write(root, "projects/zero/__init__.py", "")
            _write(root, "projects/zero/lib.py", "import yaml\n")
            _write(root, "projects/zero/lib_test.py", "import pytest\nimport lib\n")
            # Excluded directory
            _write(root, "projects/ignored/sub/script.py", "print(1)\n")
            # Override package in bazel.toml
            _write(root, "projects/override/helper.py", "print(2)\n")
            _write(
                root,
                "projects/override/check_test.py",
                "import pytest\nimport yaml\n",
            )

            raw_cfg = (root / "bazel.toml").read_text(encoding="utf-8")
            self.assertEqual(_parse_toml_fallback(raw_cfg), parse_toml(raw_cfg))

            synced = sync_workspace(root, check=False)
            self.assertTrue(synced.ok)
            self.assertTrue((root / "projects/zero/BUILD").is_file())
            self.assertFalse((root / "projects/ignored/sub/BUILD").exists())
            override_build = (root / "projects/override/BUILD").read_text(
                encoding="utf-8"
            )
            self.assertIn("exports_files(", override_build)
            self.assertIn('name = "inputs",', override_build)
            self.assertIn('size = "medium",', override_build)
            self.assertIn('args = ["$(rootpath check_test.py)"],', override_build)
            self.assertIn(
                'glob(["*.yaml"]) + ["@multitool//tools/kustomize"]', override_build
            )
            self.assertIn("target_compatible_with = [", override_build)
            self.assertNotIn("py_library(", override_build)
            self.assertTrue(sync_workspace(root, check=True).ok)

            # Conflict between py.toml and [python.packages."..."] fails closed
            _write(root, "projects/override/py.toml", 'name = "dup"\n')
            with self.assertRaises(PyTomlError):
                sync_workspace(root, check=True)


class GoOverridesTest(unittest.TestCase):
    def test_parse_and_apply_go_overrides_idempotently(self) -> None:
        raw_gazelle = """load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "demo",
    srcs = ["demo.go"],
    importpath = "github.com/example/demo",
    visibility = ["//visibility:public"],
)

go_test(
    name = "demo_test",
    srcs = ["demo_test.go"],
    embed = [":demo"],
)
"""
        spec = parse_go_package_override(
            {
                "lib_testonly": True,
                "lib_visibility": ["//projects/foo:__subpackages__"],
                "test_data": ["@postgres_test//:postgres"],
                "test_data_glob": ["testdata/**"],
                "test_env": {"MODE": "test"},
                "test_tags": ["integration"],
                "test_size": "medium",
                "test_timeout": "moderate",
                "test_shard_count": 2,
                "test_args": ["-v"],
                "test_visibility": ["//projects/other:__pkg__"],
                "exports_files": ["demo.go"],
                "exports_files_visibility": ["//projects/specs:__pkg__"],
                "filegroups": [
                    {
                        "name": "fixtures",
                        "srcs": ["demo.go"],
                        "visibility": ["//projects/other:__pkg__"],
                    }
                ],
            },
            "projects/demo",
        )
        patched = apply_go_overrides(raw_gazelle, spec)
        self.assertTrue(patched.startswith(f"{GAZELLE_GO_HEADER}\n"))
        self.assertIn("    testonly = True,", patched)
        self.assertIn('    visibility = ["//projects/foo:__subpackages__"],', patched)
        self.assertIn('    size = "medium",', patched)
        self.assertIn('    timeout = "moderate",', patched)
        self.assertIn("    shard_count = 2,", patched)
        self.assertIn('    args = ["-v"],', patched)
        self.assertIn('glob(["testdata/**"]) + ["@postgres_test//:postgres"]', patched)
        self.assertIn('"MODE": "test",', patched)
        self.assertIn('    tags = ["integration"],', patched)
        self.assertIn('    visibility = ["//projects/other:__pkg__"],', patched)
        self.assertIn(GO_OVERRIDES_SENTINEL, patched)
        self.assertIn("exports_files(", patched)
        self.assertIn('    name = "fixtures",', patched)

        # Idempotent when applied a second time
        self.assertEqual(apply_go_overrides(patched, spec), patched)

    def test_post_gazelle_seed_and_check_lifecycle_for_go_overrides(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "bazel.toml",
                """[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = []

[go.packages."projects/demo"]
lib_testonly = true
test_data = ["@postgres_test//:postgres"]
exports_files = ["demo.go"]
""",
            )
            _write(root, "projects/demo/demo.go", "package demo\n")
            _write(root, "projects/demo/demo_test.go", "package demo\n")
            raw_gazelle = """load("@rules_go//go:def.bzl", "go_library", "go_test")

go_library(
    name = "demo",
    srcs = ["demo.go"],
    importpath = "github.com/example/demo",
    visibility = ["//visibility:public"],
)

go_test(
    name = "demo_test",
    srcs = ["demo_test.go"],
    embed = [":demo"],
)
"""
            _write(root, "projects/demo/BUILD", raw_gazelle)
            # Before --post-gazelle, --check rejects unstamped BUILD
            self.assertFalse(sync_workspace(root, check=True).ok)

            # --post-gazelle patches and stamps the Go BUILD file
            post = sync_workspace(root, post_gazelle=True)
            self.assertTrue(post.ok)
            self.assertIn("projects/demo/BUILD", post.updated)
            build_text = (root / "projects/demo/BUILD").read_text(encoding="utf-8")
            self.assertIn("testonly = True,", build_text)
            self.assertIn('data = ["@postgres_test//:postgres"],', build_text)
            self.assertIn('exports_files(["demo.go"])', build_text)

            # --check passes once patched
            self.assertTrue(sync_workspace(root, check=True).ok)

            # Updating bazel.toml makes --check fail until re-synced
            _write(
                root,
                "bazel.toml",
                """[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = []

[go.packages."projects/demo"]
lib_testonly = true
test_data = ["@postgres_test//:postgres", "fixture.sql"]
exports_files = ["demo.go"]
""",
            )
            stale_check = sync_workspace(root, check=True)
            self.assertFalse(stale_check.ok)
            self.assertIn("projects/demo/BUILD", stale_check.updated)

            # --seed-go removes overridden Go BUILD so Gazelle regenerates clean before --post-gazelle
            seeded = sync_workspace(root, seed_go=True)
            self.assertTrue(seeded.ok)
            self.assertIn("projects/demo/BUILD", seeded.deleted)
            self.assertFalse((root / "projects/demo/BUILD").exists())

            # Validation rejects invalid override keys
            with self.assertRaises(GoOverrideError):
                parse_go_package_override({"bad_key": 1}, "projects/demo")


class GoRepoConfigTest(unittest.TestCase):
    def test_importpath_to_bazel_repo_name(self) -> None:
        cases = {
            "github.com/google/uuid": "com_github_google_uuid",
            "github.com/google/cel-go": "com_github_google_cel_go",
            "gopkg.in/yaml.v3": "in_gopkg_yaml_v3",
            "k8s.io/client-go": "io_k8s_client_go",
            "go.opentelemetry.io/otel/trace": "io_opentelemetry_go_otel_trace",
            "dario.cat/mergo": "cat_dario_mergo",
            "golang.org/x/sync": "org_golang_x_sync",
            "github.com/antlr4-go/antlr/v4": "com_github_antlr4_go_antlr_v4",
        }
        for importpath, expected in cases.items():
            with self.subTest(importpath=importpath):
                self.assertEqual(importpath_to_bazel_repo_name(importpath), expected)

    def test_parse_go_mod_and_render_repo_config(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.assertIsNone(render_go_repo_config(root))
            _write(
                root,
                "go.mod",
                """module github.com/example/demo

go 1.24

require (
\tgithub.com/google/cel-go v0.20.0
\tgithub.com/google/uuid v1.6.0 // indirect
\tgithub.com/bazelbuild/bazel-gazelle v0.45.0
)

require k8s.io/apimachinery v0.31.0
""",
            )
            _write(
                root,
                "MODULE.bazel",
                """module(name = "demo")
bazel_dep(name = "gazelle", version = "0.47.0")
bazel_dep(name = "rules_go", version = "0.59.0")
""",
            )
            mod, reqs = parse_go_mod(root / "go.mod")
            self.assertEqual(mod, "github.com/example/demo")
            self.assertEqual(
                reqs,
                [
                    "github.com/google/cel-go",
                    "github.com/google/uuid",
                    "k8s.io/apimachinery",
                ],
            )
            rendered = render_go_repo_config(
                root,
                naming_conventions={"github.com/google/cel-go": "go_default_library"},
            )
            assert rendered is not None
            self.assertTrue(rendered.startswith(f"{GENERATED_HEADER}\n"))
            self.assertIn('name = "@demo"', rendered)
            self.assertIn('importpath = "github.com/example/demo"', rendered)
            self.assertIn('name = "@gazelle+"', rendered)
            self.assertIn('name = "@rules_go+"', rendered)
            self.assertIn('name = "com_github_google_cel_go"', rendered)
            self.assertIn('build_naming_convention = "go_default_library"', rendered)
            self.assertIn('name = "com_github_google_uuid"', rendered)
            self.assertIn('name = "io_k8s_apimachinery"', rendered)

    def test_sync_emits_go_repo_config_and_validates_config_section(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "bazel.toml",
                """[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = []

[go.repo_naming_conventions]
"github.com/google/cel-go" = "go_default_library"
""",
            )
            _write(
                root,
                "go.mod",
                "module github.com/example/demo\n\nrequire github.com/google/cel-go v0.20.0\n",
            )
            _write(root, "MODULE.bazel", 'module(name = "demo")\n')

            cfg = load_config(root)
            self.assertEqual(
                cfg.go_repo_naming_conventions,
                {"github.com/google/cel-go": "go_default_library"},
            )
            # Verify fallback TOML parser parity for [go.repo_naming_conventions]
            raw = (root / "bazel.toml").read_text(encoding="utf-8")
            self.assertEqual(_parse_toml_fallback(raw), parse_toml(raw))

            synced = sync_workspace(root, check=False)
            self.assertTrue(synced.ok)
            self.assertIn(GO_REPO_CONFIG_PATH, synced.created)
            self.assertTrue((root / GO_REPO_CONFIG_PATH).is_file())
            self.assertTrue(sync_workspace(root, check=True).ok)

            # Invalid convention value fails config validation
            _write(
                root,
                "bazel.toml",
                '[go.repo_naming_conventions]\n"github.com/google/cel-go" = "bad"\n',
            )
            with self.assertRaises(ConfigError):
                load_config(root)


class GoSyncStampTest(unittest.TestCase):
    def _make_go_workspace(self, root: Path) -> Path:
        _write(
            root,
            "bazel.toml",
            """[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = ["BUILD"]

[go.packages."projects/demo"]
lib_testonly = true
""",
        )
        _write(root, "BUILD", "# gazelle:prefix github.com/example/demo\n")
        _write(root, "MODULE.bazel", 'module(name = "demo")\n')
        _write(
            root,
            "go.mod",
            "module github.com/example/demo\n\nrequire github.com/google/uuid v1.6.0\n",
        )
        _write(root, "projects/demo/demo.go", "package demo\n")
        _write(
            root,
            "projects/demo/BUILD",
            """load("@rules_go//go:def.bzl", "go_library")

go_library(
    name = "demo",
    srcs = ["demo.go"],
    importpath = "github.com/example/demo/projects/demo",
    visibility = ["//visibility:public"],
)
""",
        )
        return root / "projects/demo/BUILD"

    def test_go_stamp_skips_churn_when_unchanged_and_invalidates_on_inputs(
        self,
    ) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            go_build = self._make_go_workspace(root)

            # Without a stamp file, --check-go-stamp misses.
            buf = io.StringIO()
            with redirect_stdout(buf), redirect_stderr(buf):
                self.assertEqual(
                    main(["--workspace", str(root), "--check-go-stamp"]), 1
                )

            # --post-gazelle --write-go-stamp patches, stamps, and writes the Go stamp.
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        [
                            "--workspace",
                            str(root),
                            "--post-gazelle",
                            "--write-go-stamp",
                        ]
                    ),
                    0,
                )
            self.assertTrue((root / GO_SYNC_STAMP_PATH).is_file())
            self.assertTrue(go_sync_stamp_matches(root))

            # Repeat --check-go-stamp hits and leaves Go BUILD inode + mtime untouched.
            before = go_build.stat()
            out = io.StringIO()
            with redirect_stdout(out), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(["--workspace", str(root), "--check-go-stamp"]), 0
                )
            after = go_build.stat()
            self.assertEqual(after.st_ino, before.st_ino)
            self.assertEqual(after.st_mtime_ns, before.st_mtime_ns)

            # Editing a non-Go file keeps the Go stamp valid.
            _write(root, "docs/note.md", "hello\n")
            self.assertTrue(go_sync_stamp_matches(root))
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(["--workspace", str(root), "--check-go-stamp"]), 0
                )

            # Editing a .go file invalidates the stamp.
            orig_go = (root / "projects/demo/demo.go").read_text(encoding="utf-8")
            _write(root, "projects/demo/demo.go", "package demo\n// changed\n")
            self.assertFalse(go_sync_stamp_matches(root))
            _write(root, "projects/demo/demo.go", orig_go)
            self.assertTrue(go_sync_stamp_matches(root))

            # Adding a .proto file invalidates the stamp.
            _write(root, "projects/demo/api.proto", 'syntax = "proto3";\n')
            self.assertFalse(go_sync_stamp_matches(root))
            (root / "projects/demo/api.proto").unlink()
            self.assertTrue(go_sync_stamp_matches(root))

            # Editing a # gazelle: directive in root BUILD invalidates the stamp.
            _write(root, "BUILD", "# gazelle:prefix github.com/example/other\n")
            self.assertFalse(go_sync_stamp_matches(root))
            _write(root, "BUILD", "# gazelle:prefix github.com/example/demo\n")
            self.assertTrue(go_sync_stamp_matches(root))

            # Editing or deleting go.mod invalidates the stamp.
            orig_mod = (root / "go.mod").read_text(encoding="utf-8")
            _write(
                root,
                "go.mod",
                "module github.com/example/demo\n\nrequire github.com/google/uuid v1.7.0\n",
            )
            self.assertFalse(go_sync_stamp_matches(root))
            (root / "go.mod").unlink()
            self.assertFalse(go_sync_stamp_matches(root))
            _write(root, "go.mod", orig_mod)
            self.assertTrue(go_sync_stamp_matches(root))

            # Editing [go.packages] override in bazel.toml invalidates the stamp.
            orig_toml = (root / "bazel.toml").read_text(encoding="utf-8")
            _write(
                root,
                "bazel.toml",
                orig_toml.replace("lib_testonly = true", "lib_testonly = false"),
            )
            self.assertFalse(go_sync_stamp_matches(root))
            _write(root, "bazel.toml", orig_toml)
            self.assertTrue(go_sync_stamp_matches(root))

            # So does a naming convention, which Gazelle reads from the repo config.
            _write(
                root,
                "bazel.toml",
                f"{orig_toml}\n[go.repo_naming_conventions]\n"
                '"github.com/google/uuid" = "go_default_library"\n',
            )
            self.assertFalse(go_sync_stamp_matches(root))
            _write(root, "bazel.toml", orig_toml)
            self.assertTrue(go_sync_stamp_matches(root))

            # Deleting or mutating an ephemeral Go BUILD invalidates the stamp.
            orig_build = go_build.read_bytes()
            go_build.write_bytes(orig_build + b"# tampered\n")
            self.assertFalse(go_sync_stamp_matches(root))
            go_build.write_bytes(orig_build)
            self.assertTrue(go_sync_stamp_matches(root))

            # Stamp computation is deterministic.
            self.assertEqual(compute_go_sync_stamp(root), compute_go_sync_stamp(root))

            # Conflicting CLI flag combinations exit 2.
            for bad_flags in (
                ["--check", "--check-go-stamp"],
                ["--check", "--write-go-stamp"],
                ["--check", "--print-gazelle-dirs"],
                ["--check-go-stamp", "--seed-go"],
                ["--check-go-stamp", "--post-gazelle"],
                ["--check-go-stamp", "--print-gazelle-dirs"],
                ["--print-gazelle-dirs"],
                ["--seed-go", "--post-gazelle", "--print-gazelle-dirs"],
            ):
                with redirect_stderr(io.StringIO()):
                    self.assertEqual(main(["--workspace", str(root), *bad_flags]), 2)

    def test_seed_go_preserves_unchanged_overridden_go_builds_end_to_end(self) -> None:
        def raw_go_build(pkg: str, srcs: Sequence[str]) -> str:
            srcs_rendered = ", ".join(f'"{src}"' for src in srcs)
            return (
                'load("@rules_go//go:def.bzl", "go_library")\n'
                "\n"
                "go_library(\n"
                f'    name = "{pkg}",\n'
                f"    srcs = [{srcs_rendered}],\n"
                f'    importpath = "github.com/example/demo/projects/{pkg}",\n'
                '    visibility = ["//visibility:public"],\n'
                ")\n"
            )

        def simulate_gazelle(root: Path, mode: str, dirs: Sequence[str]) -> None:
            targets = (
                sorted(
                    p.parent.relative_to(root).as_posix()
                    for p in root.rglob("*.go")
                    if not p.relative_to(root)
                    .as_posix()
                    .startswith("bazel/tla/testdata/")
                    and p.parent.relative_to(root).as_posix() != "projects/ignored"
                )
                if mode == "full"
                else list(dirs)
            )
            for rel_dir in sorted(set(targets)):
                go_files = sorted(
                    p.name for p in (root / rel_dir).glob("*.go") if p.is_file()
                )
                if not go_files:
                    continue
                pkg = Path(rel_dir).name
                build_path = root / rel_dir / "BUILD"
                raw = raw_go_build(pkg, go_files)
                if not build_path.is_file() or not build_path.read_text(
                    encoding="utf-8"
                ).endswith(raw):
                    build_path.write_text(raw, encoding="utf-8")

        def run_seed_with_plan(root: Path) -> tuple[str, list[str]]:
            out = io.StringIO()
            err = io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                rc = main(
                    ["--workspace", str(root), "--seed-go", "--print-gazelle-dirs"]
                )
            self.assertEqual(rc, 0, err.getvalue())
            lines = out.getvalue().splitlines()
            self.assertTrue(lines)
            return lines[0], lines[1:]

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write(
                root,
                "bazel.toml",
                """[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = ["BUILD", "bazel/tla/BUILD", "projects/ignored/BUILD"]

[go.packages."projects/alpha"]
lib_testonly = true

[go.packages."projects/beta"]
lib_testonly = true
exports_files = ["beta.go"]
""",
            )
            _write(root, "BUILD", "# gazelle:prefix github.com/example/demo\n")
            _write(root, "MODULE.bazel", 'module(name = "demo")\n')
            _write(root, "go.mod", "module github.com/example/demo\n")
            _write(root, "bazel/tla/BUILD", "# gazelle:exclude testdata\n")
            _write(root, "bazel/tla/testdata/anchors/sample.go", "package anchors\n")
            _write(root, "projects/ignored/BUILD", "# gazelle:ignore\n")
            _write(root, "projects/ignored/ignored.go", "package ignored\n")
            _write(root, "projects/alpha/alpha.go", "package alpha\n")
            _write(root, "projects/beta/beta.go", "package beta\n")
            _write(root, "projects/plain/plain.go", "package plain\n")

            # Cold sync: no stamp yet -> full Gazelle mode, patches and writes v2 stamp.
            mode, dirs = run_seed_with_plan(root)
            self.assertEqual(mode, "full")
            self.assertEqual(dirs, [])
            simulate_gazelle(root, mode, dirs)
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            self.assertTrue(sync_workspace(root, check=True).ok)

            alpha_build = root / "projects/alpha/BUILD"
            beta_build = root / "projects/beta/BUILD"
            old_ns = 1_700_000_000_000_000_000
            os.utime(alpha_build, ns=(old_ns, old_ns))
            os.utime(beta_build, ns=(old_ns, old_ns))
            alpha_before = alpha_build.stat()
            beta_before = beta_build.stat()

            # 1. Editing an unrelated Go package keeps all overridden Go BUILD files
            #    untouched (same inode, ctime, and mtime).
            _write(root, "projects/plain/plain.go", "package plain\n// edited\n")
            mode, dirs = run_seed_with_plan(root)
            self.assertEqual(mode, "dirs")
            self.assertEqual(dirs, ["projects/plain"])
            self.assertTrue(alpha_build.is_file())
            self.assertTrue(beta_build.is_file())
            simulate_gazelle(root, mode, dirs)
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            self.assertEqual(alpha_build.stat().st_ino, alpha_before.st_ino)
            self.assertEqual(alpha_build.stat().st_ctime_ns, alpha_before.st_ctime_ns)
            self.assertEqual(alpha_build.stat().st_mtime_ns, alpha_before.st_mtime_ns)
            self.assertEqual(beta_build.stat().st_ino, beta_before.st_ino)
            self.assertEqual(beta_build.stat().st_ctime_ns, beta_before.st_ctime_ns)
            self.assertEqual(beta_build.stat().st_mtime_ns, beta_before.st_mtime_ns)
            self.assertTrue(sync_workspace(root, check=True).ok)

            # 2. Editing one overridden package regenerates ONLY that package with an
            #    updated mtime while keeping sibling overridden BUILD untouched.
            _write(root, "projects/beta/extra.go", "package beta\n")
            mode, dirs = run_seed_with_plan(root)
            self.assertEqual(mode, "dirs")
            self.assertEqual(dirs, ["projects/beta", "projects/plain"])
            self.assertTrue(alpha_build.is_file())
            self.assertFalse(beta_build.exists())
            simulate_gazelle(root, mode, dirs)
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            self.assertIn('"extra.go"', beta_build.read_text(encoding="utf-8"))
            self.assertGreater(beta_build.stat().st_mtime_ns, old_ns)
            self.assertEqual(alpha_build.stat().st_ino, alpha_before.st_ino)
            self.assertEqual(alpha_build.stat().st_ctime_ns, alpha_before.st_ctime_ns)
            self.assertEqual(alpha_build.stat().st_mtime_ns, alpha_before.st_mtime_ns)
            self.assertTrue(sync_workspace(root, check=True).ok)

            # 3. Removing one [go.packages] override deletes and regenerates ONLY that
            #    BUILD without stale overrides, while keeping alpha untouched.
            _write(
                root,
                "bazel.toml",
                """[sync]
generated_module = "bazel/generated.MODULE.bazel"
allow_manual_build_files = ["BUILD", "bazel/tla/BUILD", "projects/ignored/BUILD"]

[go.packages."projects/alpha"]
lib_testonly = true
""",
            )
            mode, dirs = run_seed_with_plan(root)
            self.assertEqual(mode, "dirs")
            self.assertEqual(dirs, ["projects/beta", "projects/plain"])
            self.assertTrue(alpha_build.is_file())
            self.assertFalse(beta_build.exists())
            simulate_gazelle(root, mode, dirs)
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            beta_text = beta_build.read_text(encoding="utf-8")
            self.assertNotIn("testonly = True", beta_text)
            self.assertNotIn("exports_files(", beta_text)
            self.assertEqual(alpha_build.stat().st_ino, alpha_before.st_ino)
            self.assertEqual(alpha_build.stat().st_ctime_ns, alpha_before.st_ctime_ns)
            self.assertEqual(alpha_build.stat().st_mtime_ns, alpha_before.st_mtime_ns)
            self.assertTrue(sync_workspace(root, check=True).ok)

            # 4. Adding a new Go package and a *_test.go (package plain_test) file keeps
            #    clean overridden BUILD untouched and targets the new directory.
            _write(root, "projects/fresh/fresh.go", "package fresh\n")
            _write(root, "projects/plain/plain_test.go", "package plain_test\n")
            mode, dirs = run_seed_with_plan(root)
            self.assertEqual(mode, "dirs")
            self.assertEqual(
                dirs, ["projects/beta", "projects/fresh", "projects/plain"]
            )
            simulate_gazelle(root, mode, dirs)
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            self.assertTrue((root / "projects/fresh/BUILD").is_file())
            self.assertEqual(alpha_build.stat().st_ino, alpha_before.st_ino)
            self.assertEqual(alpha_build.stat().st_ctime_ns, alpha_before.st_ctime_ns)
            self.assertEqual(alpha_build.stat().st_mtime_ns, alpha_before.st_mtime_ns)
            self.assertTrue(sync_workspace(root, check=True).ok)

            # 5. Removing all *.go files deletes the stale Go BUILD and closed-world
            #    checks still pass after sync.
            (root / "projects/fresh/fresh.go").unlink()
            mode, dirs = run_seed_with_plan(root)
            self.assertEqual(mode, "full")
            self.assertFalse((root / "projects/fresh/BUILD").exists())
            simulate_gazelle(root, mode, dirs)
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            self.assertTrue(sync_workspace(root, check=True).ok)
            # Only the gitignored stamp lives under bazel/ besides generated outputs.
            hidden_bazel = sorted(
                p.relative_to(root).as_posix()
                for p in (root / "bazel").iterdir()
                if p.name.startswith(".")
            )
            self.assertEqual(hidden_bazel, [GO_SYNC_STAMP_PATH])

    def test_seed_go_global_invalidation_skip_mode_and_v1_stamp_fallback(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            go_build = self._make_go_workspace(root)

            # Initial sync writes v2 stamp.
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )

            # When the only Go directory is a clean overridden package, --seed-go emits
            # skip mode and leaves the BUILD untouched.
            before = go_build.stat()
            seeded = sync_workspace(root, seed_go=True)
            self.assertTrue(seeded.ok)
            self.assertEqual(seeded.deleted, ())
            self.assertEqual(seeded.gazelle_mode, "skip")
            self.assertEqual(seeded.gazelle_dirs, ())
            self.assertEqual(go_build.stat().st_ino, before.st_ino)
            self.assertEqual(go_build.stat().st_mtime_ns, before.st_mtime_ns)

            # A legacy v1 plain-text stamp misses and triggers full re-seeding.
            (root / GO_SYNC_STAMP_PATH).write_text("deadbeef\n", encoding="utf-8")
            self.assertFalse(go_sync_stamp_matches(root))
            v1_seed = sync_workspace(root, seed_go=True)
            self.assertTrue(v1_seed.ok)
            self.assertEqual(v1_seed.gazelle_mode, "full")
            self.assertIn("projects/demo/BUILD", v1_seed.deleted)
            self.assertFalse(go_build.exists())

            # Restore and re-stamp, then verify a global go.mod change falls back to full.
            self._make_go_workspace(root)
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            _write(
                root,
                "go.mod",
                "module github.com/example/demo\n\nrequire github.com/google/uuid v1.7.0\n",
            )
            mod_seed = sync_workspace(root, seed_go=True)
            self.assertTrue(mod_seed.ok)
            self.assertEqual(mod_seed.gazelle_mode, "full")
            self.assertIn("projects/demo/BUILD", mod_seed.deleted)

            # Restore and re-stamp, then verify .bazelignore excludes directories from dirs.
            self._make_go_workspace(root)
            _write(root, ".bazelignore", "vendor_ignored\n")
            _write(root, "vendor_ignored/sub/x.go", "package sub\n")
            _write(root, "projects/other/other.go", "package other\n")
            _write(
                root,
                "projects/other/BUILD",
                f'{GAZELLE_GO_HEADER}\nload("@rules_go//go:def.bzl", "go_library")\n',
            )
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            _write(root, "projects/other/other.go", "package other\n// changed\n")
            ignore_seed = sync_workspace(root, seed_go=True)
            self.assertTrue(ignore_seed.ok)
            self.assertEqual(ignore_seed.gazelle_mode, "dirs")
            self.assertEqual(ignore_seed.gazelle_dirs, ("projects/other",))

            # Renaming a Go package declaration invalidates global and falls back to full.
            _write(root, "projects/other/other.go", "package renamed\n")
            rename_seed = sync_workspace(root, seed_go=True)
            self.assertTrue(rename_seed.ok)
            self.assertEqual(rename_seed.gazelle_mode, "full")
            self.assertIn("projects/demo/BUILD", rename_seed.deleted)

            # Tampering with an overridden Go BUILD on disk forces ONLY that package to re-seed.
            self._make_go_workspace(root)
            _write(root, "projects/other/other.go", "package other\n")
            _write(
                root,
                "projects/other/BUILD",
                f'{GAZELLE_GO_HEADER}\nload("@rules_go//go:def.bzl", "go_library")\n',
            )
            with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(
                    main(
                        ["--workspace", str(root), "--post-gazelle", "--write-go-stamp"]
                    ),
                    0,
                )
            go_build.write_bytes(go_build.read_bytes() + b"# tampered\n")
            tamper_seed = sync_workspace(root, seed_go=True)
            self.assertTrue(tamper_seed.ok)
            self.assertIn("projects/demo/BUILD", tamper_seed.deleted)
            self.assertFalse(go_build.exists())


if __name__ == "__main__":
    unittest.main()
