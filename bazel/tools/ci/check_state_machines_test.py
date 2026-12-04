import json
from pathlib import Path
import tempfile
import unittest

from check_state_machines import check


class RegistryTest(unittest.TestCase):
    def test_deleted_owner_path(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            owner = root / "projects/worker.go"
            owner.parent.mkdir()
            owner.touch()
            entry = {
                "name": "Worker",
                "owner_paths": ["projects/worker.go"],
                "spec": None,
                "simulation": None,
                "ticket": "https://factory-plan.jomcgi.dev/factory/issue/HOME-1374",
            }
            (root / "projects/state-machines.json").write_text(json.dumps([entry]))
            check(root)
            owner.unlink()
            with self.assertRaisesRegex(ValueError, "projects/worker.go"):
                check(root)

    def test_empty_registry(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "projects").mkdir()
            for registry in ("[]", "{}"):
                (root / "projects/state-machines.json").write_text(registry)
                with self.assertRaisesRegex(ValueError, "nonempty list"):
                    check(root)

    def test_unregistered_model(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            owner = root / "projects/worker.go"
            owner.parent.mkdir()
            owner.touch()
            entry = {
                "name": "Worker",
                "owner_paths": ["projects/worker.go"],
                "spec": None,
                "simulation": None,
                "ticket": "https://factory-plan.jomcgi.dev/factory/issue/HOME-1374",
            }
            (root / "projects/state-machines.json").write_text(json.dumps([entry]))
            check(root)
            spec = root / "projects/specs/worker.tla"
            spec.parent.mkdir()
            spec.touch()
            with self.assertRaisesRegex(ValueError, "projects/specs/worker.tla"):
                check(root)
            entry["spec"] = "projects/specs/worker.tla"
            (root / "projects/state-machines.json").write_text(json.dumps([entry]))
            check(root)
