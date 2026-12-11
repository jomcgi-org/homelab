"""Validate the pinned tuya-local installer, lockfile and manifest wiring."""

import hashlib
import importlib.util
import io
import json
import zipfile
from pathlib import Path

import pytest
import yaml

HERE = Path(__file__).parent


def load_installer():
    spec = importlib.util.spec_from_file_location(
        "install_tuya_local", HERE / "install-tuya-local.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def build_zip(files: dict[str, bytes]) -> bytes:
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as archive:
        for name, content in files.items():
            archive.writestr(name, content)
    return buf.getvalue()


def test_extract_integration_strips_requirements_and_ignores_other_files(tmp_path):
    installer = load_installer()
    prefix = installer.PREFIX
    data = build_zip(
        {
            f"{prefix}manifest.json": json.dumps(
                {
                    "domain": "tuya_local",
                    "requirements": [
                        "tinytuya==1.21.2",
                        "tuya-device-sharing-sdk~=0.2.15",
                    ],
                }
            ).encode(),
            f"{prefix}devices/meaco_aretetwo_dehumidifier.yaml": b"name: Meaco\n",
            "tuya-local-other/README.md": b"ignored\n",
        }
    )
    digest = hashlib.sha256(data).hexdigest()

    staging = tmp_path / "staging"
    staging.mkdir()
    installer.extract_integration(data, staging, expected_sha256=digest)

    manifest = json.loads((staging / "manifest.json").read_text())
    assert manifest["requirements"] == []
    assert (
        staging / "devices" / "meaco_aretetwo_dehumidifier.yaml"
    ).read_text() == "name: Meaco\n"
    assert not (staging / "README.md").exists()


def test_extract_integration_rejects_bad_sha256(tmp_path):
    installer = load_installer()
    data = build_zip({f"{installer.PREFIX}manifest.json": b"{}"})
    with pytest.raises(SystemExit, match="sha256"):
        installer.extract_integration(data, tmp_path, expected_sha256="0" * 64)


def test_extract_integration_rejects_path_traversal(tmp_path):
    installer = load_installer()
    data = build_zip({f"{installer.PREFIX}../escape.txt": b"nope"})
    digest = hashlib.sha256(data).hexdigest()
    with pytest.raises(SystemExit, match="escapes target"):
        installer.extract_integration(data, tmp_path, expected_sha256=digest)


def test_extract_integration_rejects_empty_prefix(tmp_path):
    installer = load_installer()
    data = build_zip({"unrelated/file.txt": b"hello"})
    digest = hashlib.sha256(data).hexdigest()
    with pytest.raises(SystemExit, match="no files under"):
        installer.extract_integration(data, tmp_path, expected_sha256=digest)


def test_replace_writes_lock_marker_and_installed_matches(tmp_path):
    installer = load_installer()
    target = tmp_path / "tuya_local"
    assert not installer.installed(target, "abc")

    installer.replace(
        target,
        lambda staging: (staging / "marker.txt").write_text("ok"),
        "abc",
    )
    assert installer.installed(target, "abc")
    assert not installer.installed(target, "def")
    assert (target / "marker.txt").read_text() == "ok"


def test_home_assistant_ships_and_wires_tuya_local():
    docs = [
        doc
        for doc in yaml.safe_load_all((HERE / "home-assistant.yaml").read_text())
        if doc
    ]
    pod = next(doc for doc in docs if doc["kind"] == "Deployment")["spec"]["template"][
        "spec"
    ]
    main_container = next(c for c in pod["containers"] if c["name"] == "home-assistant")
    tuya_init = next(c for c in pod["initContainers"] if c["name"] == "tuya-local")

    assert tuya_init["image"] == main_container["image"]
    assert tuya_init["command"] == ["python3", "-I", "/seed/install-tuya-local.py"]
    mounts = {m["mountPath"]: m for m in tuya_init["volumeMounts"]}
    assert mounts["/seed/install-tuya-local.py"]["subPath"] == "install-tuya-local.py"
    assert (
        mounts["/seed/tuya-local-requirements.lock"]["subPath"]
        == "tuya-local-requirements.lock"
    )

    env = {e["name"]: e["value"] for e in main_container["env"]}
    pythonpath = env["PYTHONPATH"].split(":")
    assert "/config/deps/auth_oidc" in pythonpath
    assert "/config/deps/tuya_local" in pythonpath

    kustomization = yaml.safe_load((HERE / "kustomization.yaml").read_text())
    ha_cm = next(
        g for g in kustomization["configMapGenerator"] if g["name"] == "home-assistant"
    )
    assert "install-tuya-local.py" in ha_cm["files"]
    assert "tuya-local-requirements.lock" in ha_cm["files"]

    policy = next(doc for doc in docs if doc["kind"] == "CiliumNetworkPolicy")["spec"]
    tuya_rules = [
        rule
        for rule in policy["egress"]
        if rule.get("toPorts") == [{"ports": [{"port": "6668", "protocol": "TCP"}]}]
    ]
    assert len(tuya_rules) == 1
    assert len(tuya_rules[0]["toCIDR"]) == 1
    assert tuya_rules[0]["toCIDR"][0].endswith("/32")

    lock = (HERE / "tuya-local-requirements.lock").read_text()
    assert "tinytuya==1.21.2" in lock
    assert "colorama==0.4.6" in lock
    assert "--hash=sha256:" in lock
