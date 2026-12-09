"""Exercise sync-internal-auth.sh rendering, multi-node apply, idempotency, and revert."""

import os
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "sync-internal-auth.sh"
AUTH_CONFIG = HERE / "authentication-config.yaml"
BOOTSTRAP = HERE / "bootstrap-nodes.sh"

CA_PEM_1 = (
    "-----BEGIN CERTIFICATE-----\n"
    "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAtestcaone\n"
    "-----END CERTIFICATE-----\n"
)
CA_PEM_2 = (
    "-----BEGIN CERTIFICATE-----\n"
    "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAtestcatwo\n"
    "-----END CERTIFICATE-----\n"
    "-----BEGIN CERTIFICATE-----\n"
    "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAtestcathree\n"
    "-----END CERTIFICATE-----\n"
)


def make_fakes(
    tmp_path,
    *,
    cluster_ip="198.51.100.34",
    ca_pem=CA_PEM_1,
    nodes=("server-a", "server-b", "server-c"),
):
    """Create fake kubectl and ssh binaries that operate on per-node directories."""
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir(exist_ok=True)
    nodes_root = tmp_path / "nodes"
    nodes_root.mkdir(exist_ok=True)

    (tmp_path / "cluster_ip").write_text(cluster_ip, encoding="utf-8")
    (tmp_path / "ca.pem").write_text(ca_pem, encoding="utf-8")
    (tmp_path / "nodes_list").write_text(" ".join(nodes), encoding="utf-8")

    fake_kubectl = bin_dir / "kubectl"
    fake_kubectl.write_text(
        f"""#!{sys.executable}
import sys
from pathlib import Path

args = sys.argv[1:]
root = Path({str(tmp_path)!r})
if args == ["-n", "edge", "get", "svc", "edge-proxy", "-o", "jsonpath={{.spec.clusterIP}}"]:
    sys.stdout.write((root / "cluster_ip").read_text(encoding="utf-8"))
elif args == ["get", "clustertrustbundle", "factory-auth-internal", "-o", "jsonpath={{.spec.trustBundle}}"]:
    sys.stdout.write((root / "ca.pem").read_text(encoding="utf-8"))
elif args == ["get", "nodes", "-l", "node-role.kubernetes.io/control-plane", "-o", "jsonpath={{.items[*].metadata.name}}"]:
    sys.stdout.write((root / "nodes_list").read_text(encoding="utf-8"))
else:
    sys.exit(f"unexpected kubectl invocation: {{args!r}}")
""",
        encoding="utf-8",
    )
    fake_kubectl.chmod(0o700)

    # Fake ssh redirects AUTH_CONFIG_DEST and HOSTS_FILE paths into a per-node
    # root under tmp_path/nodes/<node>/... while executing the real remote python
    # script piped over stdin.
    fake_ssh = bin_dir / "ssh"
    fake_ssh.write_text(
        f"""#!{sys.executable}
import json
import subprocess
import sys
from pathlib import Path

node = sys.argv[1]
remote_cmd = sys.argv[2:]
assert remote_cmd == ["sudo", "python3", "-"], f"unexpected ssh command: {{remote_cmd!r}}"

script = sys.stdin.read()
node_dir = Path({str(nodes_root)!r}) / node
node_dir.mkdir(parents=True, exist_ok=True)

# Rewrite the embedded paths to point inside this node's isolated test root.
marker = "PAYLOAD = json.loads("
start = script.index(marker) + len(marker)
end = script.index(")\\n", start)
raw_json_str = json.loads(script[start:end])
payload = json.loads(raw_json_str)
payload["config_dest"] = str(node_dir / payload["config_dest"].lstrip("/"))
payload["hosts_file"] = str(node_dir / payload["hosts_file"].lstrip("/"))
patched = (
    script[:start]
    + json.dumps(json.dumps(payload))
    + script[end:]
)

done = subprocess.run([sys.executable, "-"], input=patched, text=True, check=False)
sys.exit(done.returncode)
""",
        encoding="utf-8",
    )
    fake_ssh.chmod(0o700)

    env = {
        **os.environ,
        "PATH": f"{bin_dir}:{os.environ['PATH']}",
        "PYTHON": sys.executable,
    }
    env.pop("NODES", None)
    return nodes_root, env


def run_sync(env, *args):
    return subprocess.run(
        ["bash", str(SCRIPT), *args],
        env=env,
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )


def test_render_injects_certificate_authority_and_preserves_other_fields(tmp_path):
    ca_file = tmp_path / "ca.pem"
    ca_file.write_text(CA_PEM_2, encoding="utf-8")
    done = subprocess.run(
        ["bash", str(SCRIPT), "--render", str(ca_file)],
        env={**os.environ, "PYTHON": sys.executable},
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )
    assert done.returncode == 0, done.stderr

    original = yaml.safe_load(AUTH_CONFIG.read_text(encoding="utf-8"))
    rendered = yaml.safe_load(done.stdout)
    assert rendered["jwt"][0]["issuer"]["certificateAuthority"] == CA_PEM_2
    del rendered["jwt"][0]["issuer"]["certificateAuthority"]
    assert rendered == original

    # Re-rendering an already-rendered file replaces certificateAuthority cleanly.
    already = tmp_path / "already.yaml"
    already.write_text(done.stdout, encoding="utf-8")
    ca_file.write_text(CA_PEM_1, encoding="utf-8")
    again = subprocess.run(
        ["bash", str(SCRIPT), "--render", str(ca_file)],
        env={
            **os.environ,
            "PYTHON": sys.executable,
            "AUTH_CONFIG_SRC": str(already),
        },
        capture_output=True,
        text=True,
        timeout=30,
        check=False,
    )
    assert again.returncode == 0, again.stderr
    rerendered = yaml.safe_load(again.stdout)
    assert rerendered["jwt"][0]["issuer"]["certificateAuthority"] == CA_PEM_1
    del rerendered["jwt"][0]["issuer"]["certificateAuthority"]
    assert rerendered == original


def test_apply_updates_all_nodes_idempotently_and_rotates_cleanly(tmp_path):
    servers = ("server-a", "server-b", "server-c")
    nodes_root, env = make_fakes(
        tmp_path, cluster_ip="198.51.100.34", ca_pem=CA_PEM_1, nodes=servers
    )
    base_hosts = "127.0.0.1 localhost\n::1 localhost\n203.0.113.10 server-a\n"
    for node in servers:
        hosts = nodes_root / node / "etc/hosts"
        hosts.parent.mkdir(parents=True, exist_ok=True)
        hosts.write_text(base_hosts, encoding="utf-8")

    first = run_sync(env)
    assert first.returncode == 0, first.stderr
    for node in servers:
        assert f"{node}: authentication-config=updated hosts=updated" in first.stdout
        cfg = yaml.safe_load(
            (
                nodes_root / node / "etc/rancher/k3s/authentication-config.yaml"
            ).read_text(encoding="utf-8")
        )
        assert cfg["jwt"][0]["issuer"]["certificateAuthority"] == CA_PEM_1
        assert (nodes_root / node / "etc/hosts").read_text(encoding="utf-8") == (
            base_hosts
            + "198.51.100.34 factory-auth.jomcgi.dev # factory-auth-internal\n"
        )

    # Second run with identical inputs changes nothing.
    second = run_sync(env)
    assert second.returncode == 0, second.stderr
    for node in servers:
        assert (
            f"{node}: authentication-config=unchanged hosts=unchanged" in second.stdout
        )

    # Rotation of IP and CA replaces both without duplicating /etc/hosts lines.
    (tmp_path / "cluster_ip").write_text("198.51.100.88", encoding="utf-8")
    (tmp_path / "ca.pem").write_text(CA_PEM_2, encoding="utf-8")
    rotated = run_sync(env)
    assert rotated.returncode == 0, rotated.stderr
    for node in servers:
        assert f"{node}: authentication-config=updated hosts=updated" in rotated.stdout
        cfg = yaml.safe_load(
            (
                nodes_root / node / "etc/rancher/k3s/authentication-config.yaml"
            ).read_text(encoding="utf-8")
        )
        assert cfg["jwt"][0]["issuer"]["certificateAuthority"] == CA_PEM_2
        assert (nodes_root / node / "etc/hosts").read_text(encoding="utf-8") == (
            base_hosts
            + "198.51.100.88 factory-auth.jomcgi.dev # factory-auth-internal\n"
        )

    # Revert restores stock authentication-config.yaml and removes only the managed line.
    reverted = run_sync(env, "--revert")
    assert reverted.returncode == 0, reverted.stderr
    stock_text = AUTH_CONFIG.read_text(encoding="utf-8")
    for node in servers:
        assert f"{node}: authentication-config=updated hosts=updated" in reverted.stdout
        assert (
            nodes_root / node / "etc/rancher/k3s/authentication-config.yaml"
        ).read_text(encoding="utf-8") == stock_text
        assert (nodes_root / node / "etc/hosts").read_text(
            encoding="utf-8"
        ) == base_hosts


@pytest.mark.parametrize(
    ("cluster_ip", "ca_pem"),
    [
        ("", CA_PEM_1),
        ("None", CA_PEM_1),
        ("not-an-ip", CA_PEM_1),
        ("198.51.100.34", ""),
        ("198.51.100.34", "not a pem certificate"),
    ],
)
def test_invalid_cluster_inputs_fail_before_touching_nodes(
    tmp_path, cluster_ip, ca_pem
):
    nodes_root, env = make_fakes(tmp_path, cluster_ip=cluster_ip, ca_pem=ca_pem)
    done = run_sync(env)
    assert done.returncode != 0
    assert list(nodes_root.iterdir()) == []


def test_bootstrap_reapplies_internal_auth_when_cluster_resources_exist():
    bootstrap = BOOTSTRAP.read_text(encoding="utf-8")
    assert "sync-internal-auth.sh" in bootstrap
    assert "clustertrustbundle factory-auth-internal" in bootstrap
