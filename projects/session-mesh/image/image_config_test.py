"""Check the OTP runtime and release settings used by the control plane."""

from pathlib import Path

import yaml


def test_release_image():
    config = yaml.safe_load(Path(__file__).with_name("apko.yaml").read_text())
    assert "erlang-27=27.3.4.16-r0" in config["contents"]["packages"]
    assert config["archs"] == ["x86_64"]
    assert config["accounts"]["run-as"] == 65532
    assert config["environment"]["ERL_CRASH_DUMP_BYTES"] == "0"
    assert config["environment"]["RELEASE_TMP"] == "/tmp/reltmp"
    assert config["entrypoint"]["command"] == "/opt/session_mesh/bin/session_mesh start"
