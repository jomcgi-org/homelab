import os
from pathlib import Path
import subprocess
import sys


def run_scan():
    root = Path(os.environ.get("TEST_SRCDIR", "")) / os.environ.get(
        "TEST_WORKSPACE", ""
    )
    if not os.environ.get("TEST_SRCDIR"):
        root = Path(__file__).resolve().parents[3]
    return subprocess.run(
        [sys.executable, root / "bazel/tools/ci/pr_content_scan.py", "HEAD^", "HEAD"],
        env={
            **os.environ,
            "PYTHONPATH": str(root / "projects/jomcgi-site/posts"),
        },
        capture_output=True,
        text=True,
    )


def test_pr_scope_and_redaction(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    file = tmp_path / "example"
    untouched = "AKIA" + "X" * 16
    file.write_text(untouched + "\n")
    modified = tmp_path / "modified.conf"
    modified.write_text(untouched + "\n", encoding="utf-16")
    git("add", ".")
    git("commit", "-m", untouched)
    token = "ghp_" + "a" * 36
    marker = "service" + ".internal"
    file.write_text(untouched + "\n" + token + "\n")
    modified.write_text(untouched + "\nsafe addition\n", encoding="utf-16")
    (tmp_path / "new.conf").write_text(untouched + "\n" + marker, encoding="utf-16")
    git("add", ".")
    git("commit", "-m", marker, "-m", token)
    result = run_scan()
    assert result.returncode == 1
    output = result.stdout + result.stderr
    assert "'example': GitHub token" in output
    assert "'new.conf': .internal hostname" in output
    commit = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    assert f"'commit {commit}': .internal hostname" in output
    assert f"'commit {commit}': GitHub token" in output
    assert "'new.conf': AWS access key" in output
    assert output.count("AWS access key") == 1
    assert all(value not in output for value in (token, untouched, marker))

    for addition, message, status in (
        ("export GH_" + 'TOKEN="${GHCR_' + 'TOKEN:-}"', "runtime reference", 0),
        ("GH_" + "TOKEN=$GHCR_TOKEN", "unquoted reference", 0),
        ("GH_" + 'TOKEN="${GHCR_' + 'TOKEN:-fixture}"', "literal default", 1),
        ("GH_" + "TOKEN=$GHCR_TOKEN OTHER_" + "SECRET=fixture", "mixed", 1),
        (
            "RENOVATE_" + 'TOKEN="$(cat /var/run/renovate-token/token)"',
            "mounted file",
            0,
        ),
        ("RENOVATE_" + 'TOKEN="$(printf fixture)"', "literal command argument", 1),
        (token, "fixture", 1),
        ("ordinary text", marker, 1),
        ("clean addition", "clean commit", 0),
    ):
        with file.open("a") as stream:
            stream.write(addition + "\n")
        git("add", ".")
        git("commit", "-m", message)
        assert run_scan().returncode == status

    policy = (
        tmp_path
        / "projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy.yaml"
    )
    patch = policy.with_name("gateway-patch.yaml")
    policy.parent.mkdir(parents=True)
    host = "app.ns.svc" + ".cluster.local"
    condition = (
        f'  - condition: destination.hostname == "{host}" && destination.port == '
    )
    for line, status in (
        (condition + "8888", 1),
        (condition + "8889", 0),
        (condition.replace("app.ns", "other.ns") + "8889", 1),
    ):
        policy.write_text(line + "\n")
        patch.write_text(" " * 12 + line + "\n")
        git("add", ".")
        git("commit", "-m", "update route")
        assert run_scan().returncode == status


def test_moves_scan_only_their_edits(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    marker = "node" + "-1"
    body = "".join(f"line {i}\n" for i in range(40))
    (tmp_path / "old").mkdir()
    (tmp_path / "old/pure.yaml").write_text(marker + "\n" + body)
    (tmp_path / "old/edited.yaml").write_text(body)
    git("add", ".")
    git("commit", "-m", "base")
    git("mv", "old", "new")
    (tmp_path / "new/edited.yaml").write_text(body + "host: " + marker + "\n")
    git("add", ".")
    git("commit", "-m", "move the tree")
    output = run_scan()
    text = output.stdout + output.stderr
    assert output.returncode == 1, text
    assert "'new/edited.yaml': cluster node name" in text
    assert "pure.yaml" not in text


def test_split_file_scans_only_its_edits(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    one, two = "node" + "-1", "node" + "-2"
    body = "".join(f"line {i}\n" for i in range(40))
    (tmp_path / "all.yaml").write_text(f"host: {one}\n" + body)
    git("add", ".")
    git("commit", "-m", "base")
    # Each part is too small for Git to report a rename.
    git("rm", "all.yaml")
    (tmp_path / "parts").mkdir()
    (tmp_path / "parts/a.yaml").write_text(f"host: {one}\nline 1\n")
    (tmp_path / "parts/b.yaml").write_text("line 2\n")
    git("add", ".")
    git("commit", "-m", "split the file")
    output = run_scan()
    assert output.returncode == 0, output.stdout + output.stderr
    # A line that the deleted file did not hold is still an addition.
    (tmp_path / "parts/b.yaml").write_text(f"line 2\nhost: {two}\n")
    git("add", ".")
    git("commit", "--amend", "-m", "split the file")
    output = run_scan()
    text = output.stdout + output.stderr
    assert output.returncode == 1, text
    assert "'parts/b.yaml': cluster node name" in text
    assert "a.yaml" not in text


def test_path_edit_beside_an_existing_marker_passes(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    one, two = "node" + "-1", "node" + "-2"
    doc = tmp_path / "doc.md"
    doc.write_text(f"see [{one} setup](old/README.md#from-{one})\n")
    (tmp_path / "old").mkdir()
    (tmp_path / "old/README.md").write_text("".join(f"line {i}\n" for i in range(20)))
    git("add", ".")
    git("commit", "-m", "base")
    git("mv", "old", "new")
    doc.write_text(f"see [{one} setup](new/README.md#from-{one})\nnew host {two}\n")
    git("add", ".")
    git("commit", "-m", "edit")
    output = run_scan()
    text = output.stdout + output.stderr
    assert output.returncode == 1, text
    assert text.count("'doc.md': cluster node name") == 1
    # Only the path changed: the same marker text adds nothing.
    doc.write_text(f"see [{one} setup](new/README.md#from-{one})\n")
    git("add", ".")
    git("commit", "--amend", "-m", "edit")
    assert run_scan().returncode == 0


def test_only_listed_vendored_renders_skip_the_scan(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    (tmp_path / "base").write_text("base\n")
    git("add", ".")
    git("commit", "-m", "base")
    upstream = "example: " + "s3" + "://bucket/path\n"
    vendored = (
        tmp_path / "projects/home-cluster/platform/cloudnative-pg/resources/upstream"
    )
    vendored.mkdir(parents=True)
    (vendored / "crds.yaml").write_text(upstream)
    git("add", ".")
    git("commit", "-m", "vendor")
    assert run_scan().returncode == 0
    # The same text beside it, or in a commit message, is still a finding.
    (vendored / "operator.yaml").write_text(upstream)
    git("add", ".")
    git("commit", "--amend", "-m", "vendor")
    output = run_scan()
    text = output.stdout + output.stderr
    assert output.returncode == 1, text
    assert "operator.yaml': S3 bucket URI" in text
    assert "crds.yaml" not in text


def test_admission_list_allows_only_vault_item_paths(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    (tmp_path / "base").write_text("base\n")
    git("add", ".")
    git("commit", "-m", "base")
    git("commit", "--allow-empty", "-m", "edit")
    folder = tmp_path / "projects/home-cluster/platform/onepassword"
    folder.mkdir(parents=True)
    admission = folder / "admission.yaml"
    item = "    vaults/" + "k8s-homelab/items/fixture\n"

    def scan_with(path, text):
        path.write_text(text)
        git("add", ".")
        git("commit", "--amend", "-m", "edit")
        output = run_scan()
        return output.returncode, output.stdout + output.stderr

    # (a) The admission list may add a vault item path.
    status, text = scan_with(admission, item)
    assert status == 0, text
    # (b) The same line fails in every other file, a sibling included.
    for other in (
        folder / "test-admission.sh",
        folder / "admission.yml",
        tmp_path / "admission.yaml",
        tmp_path / "x" / "projects/home-cluster/platform/onepassword/admission.yaml",
    ):
        other.parent.mkdir(parents=True, exist_ok=True)
        status, text = scan_with(other, item)
        assert status == 1, other
        assert "1Password vault item path" in text
        git("rm", "-q", str(other))
    # (c) Every other rule still fails in the admission list.
    for marker, label in (
        ("op" + "://vault/item", "1Password op:" + "// reference"),
        ("192." + "168.1.10", "private IPv4 address"),
        ("node" + "-1", "cluster node name"),
        ("app.ns.svc" + ".cluster.local", "in-cluster service hostname"),
    ):
        status, text = scan_with(admission, item + "    " + marker + "\n")
        assert status == 1, label
        assert f"admission.yaml': {label}" in text
        assert "vault item path" not in text
    # The allowance never covers commit messages.
    admission.write_text(item)
    git("add", ".")
    git("commit", "--amend", "-m", item.strip())
    output = run_scan()
    assert output.returncode == 1
    assert "1Password vault item path" in output.stdout


def test_home_assistant_manifest_allows_only_private_ipv4(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    (tmp_path / "base").write_text("base\n")
    git("add", ".")
    git("commit", "-m", "base")
    git("commit", "--allow-empty", "-m", "edit")
    folder = tmp_path / "projects/home-assistant/resources"
    folder.mkdir(parents=True)
    manifest = folder / "home-assistant.yaml"
    cidr_line = "    - toCIDR: [" + "192." + "168.4.77/32]\n"

    def scan_with(path, text):
        path.write_text(text)
        git("add", ".")
        git("commit", "--amend", "-m", "edit")
        output = run_scan()
        return output.returncode, output.stdout + output.stderr

    # (a) home-assistant.yaml may add a private IPv4 address.
    status, text = scan_with(manifest, cidr_line)
    assert status == 0, text
    # (b) The same line fails in every other file, a sibling included.
    for other in (
        folder / "README.md",
        folder / "home-assistant.yml",
        tmp_path / "home-assistant.yaml",
        tmp_path / "x" / "projects/home-assistant/resources/home-assistant.yaml",
    ):
        other.parent.mkdir(parents=True, exist_ok=True)
        status, text = scan_with(other, cidr_line)
        assert status == 1, other
        assert "private IPv4 address" in text
        git("rm", "-q", str(other))
    # (c) Every other rule still fails in home-assistant.yaml.
    for marker, label in (
        ("op" + "://vault/item", "1Password op:" + "// reference"),
        ("vaults/" + "k8s-homelab/items/fixture", "1Password vault item path"),
        ("node" + "-1", "cluster node name"),
        ("app.ns.svc" + ".cluster.local", "in-cluster service hostname"),
    ):
        status, text = scan_with(manifest, cidr_line + "    " + marker + "\n")
        assert status == 1, label
        assert f"home-assistant.yaml': {label}" in text
        assert "private IPv4 address" not in text
    # The allowance never covers commit messages.
    manifest.write_text(cidr_line)
    git("add", ".")
    git("commit", "--amend", "-m", cidr_line.strip())
    output = run_scan()
    assert output.returncode == 1
    assert "private IPv4 address" in output.stdout


def test_sandboxconfig_gvisor_fork_allows_only_s3_uri(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        subprocess.run(["git", *args], check=True, capture_output=True)

    git("init")
    git("config", "user.name", "Fixture")
    git("config", "user.email", "test@example.org")
    (tmp_path / "base").write_text("base\n")
    git("add", ".")
    git("commit", "-m", "base")
    git("commit", "--allow-empty", "-m", "edit")
    folder = tmp_path / "projects/home-cluster/platform/substrate/gvisor-fork"
    folder.mkdir(parents=True)
    manifest = folder / "sandboxconfig-gvisor-fork.yaml"
    s3_line = (
        '            url: "'
        + "s3"
        + "://"
        + 'ate-snapshots/gvisor-fork-assets/amd64/fixture.tar"\n'
    )

    def scan_with(path, text):
        path.write_text(text)
        git("add", ".")
        git("commit", "--amend", "-m", "edit")
        output = run_scan()
        return output.returncode, output.stdout + output.stderr

    # (a) sandboxconfig-gvisor-fork.yaml may add an S3 bucket URI.
    status, text = scan_with(manifest, s3_line)
    assert status == 0, text
    # (b) The same line fails in every other file, a sibling included.
    for other in (
        folder / "README.md",
        folder / "sandboxconfig-gvisor-fork.yml",
        tmp_path / "sandboxconfig-gvisor-fork.yaml",
    ):
        other.parent.mkdir(parents=True, exist_ok=True)
        status, text = scan_with(other, s3_line)
        assert status == 1, other
        assert "S3 bucket URI" in text
        git("rm", "-q", str(other))
    # (c) Every other rule still fails in sandboxconfig-gvisor-fork.yaml.
    for marker, label in (
        ("op" + "://vault/item", "1Password op:" + "// reference"),
        ("192." + "168.1.10", "private IPv4 address"),
        ("node" + "-1", "cluster node name"),
        ("app.ns.svc" + ".cluster.local", "in-cluster service hostname"),
    ):
        status, text = scan_with(manifest, s3_line + "    " + marker + "\n")
        assert status == 1, label
        assert f"sandboxconfig-gvisor-fork.yaml': {label}" in text
        assert "S3 bucket URI" not in text
    # The allowance never covers commit messages.
    manifest.write_text(s3_line)
    git("add", ".")
    git("commit", "--amend", "-m", s3_line.strip())
    output = run_scan()
    assert output.returncode == 1
    assert "S3 bucket URI" in output.stdout
