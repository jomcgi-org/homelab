import base64
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys

import pytest


def git(repo, *args, check=True):
    return subprocess.run(["git", "-C", repo, *args], check=check, capture_output=True)


@pytest.fixture
def receiver(tmp_path, monkeypatch):
    # Git executes the hook by its python3 shebang, outside the pytest launcher.
    tools = tmp_path / "bin"
    tools.mkdir()
    (tools / "python3").symlink_to(sys.executable)
    monkeypatch.setenv("PATH", str(tools), prepend=os.pathsep)
    remote = tmp_path / "private.git"
    git(tmp_path, "init", "--bare", "--template=", remote)
    hook = remote / "hooks/pre-receive"
    hook.parent.mkdir()
    git(remote, "config", "core.hooksPath", str(hook.parent))
    shutil.copy(Path(__file__).with_name("pre-receive"), hook)
    refs = [tmp_path / name for name in ("binary", "layer")]
    for path in refs:
        path.write_bytes(hashlib.shake_256(path.name.encode()).digest(65536))
    index = tmp_path / "index"
    with index.open("wb") as out:
        subprocess.run([hook, "--index", *refs], check=True, stdout=out)
    monkeypatch.setenv("MANDOLINE_INDEX", str(index))
    upstream = tmp_path / "public-simulation.git"
    git(tmp_path, "init", "--bare", upstream)
    # A local transport inherits quarantine variables that an HTTPS server
    # never sees. Clear them only in the simulated public receive-pack.
    git(remote, "remote", "add", "public-fixture", str(upstream))
    git(
        remote,
        "config",
        "remote.public-fixture.receivepack",
        "env -u GIT_QUARANTINE_PATH -u GIT_OBJECT_DIRECTORY "
        "-u GIT_ALTERNATE_OBJECT_DIRECTORIES git-receive-pack",
    )
    monkeypatch.setenv("PUSH_UPSTREAM", "public-fixture")
    repo = tmp_path / "work"
    git(tmp_path, "init", repo)
    git(repo, "config", "user.name", "fixture")
    git(repo, "config", "user.email", "fixture@example.org")
    return repo, remote, refs, upstream


@pytest.mark.parametrize(
    "sample",
    [
        "ordinary",
        "large",
        "binary",
        "layer",
        "base64",
        "hex",
        "wrapped-hex",
        "allowed",
        "allowed-protected",
        "missing-index",
    ],
)
def test_push(receiver, sample, monkeypatch):
    repo, remote, refs, upstream = receiver
    part = refs[sample == "layer"].read_bytes()[1001:24003]
    data = {
        "ordinary": b"ordinary source change\n",
        "large": bytes(1048577),
        "base64": base64.encodebytes(part),
        "hex": part.hex().encode(),
    }.get(sample, part)
    if sample == "wrapped-hex":
        encoded = refs[0].read_bytes()[:192].hex().encode()
        data = b"x" * 65400 + b"\n".join(
            encoded[start : start + 65] for start in range(0, len(encoded), 65)
        )
    if sample.startswith("allowed"):
        data = b"x" * 1048577 + (part if sample == "allowed-protected" else b"")
        allowlist = repo.parent / "allowlist"
        allowlist.write_text(hashlib.sha256(data).hexdigest())
        monkeypatch.setenv("PUSH_SIZE_ALLOWLIST", str(allowlist))
    if sample == "missing-index":
        monkeypatch.delenv("MANDOLINE_INDEX")
    path = repo / "fixture"
    path.write_bytes(data)
    git(repo, "add", "fixture")
    git(repo, "commit", "-m", "fixture")
    path.unlink()
    git(repo, "commit", "-am", "remove fixture at tip")
    result = git(repo, "push", remote, "HEAD:refs/heads/factory/check", check=False)
    published = git(
        upstream, "show-ref", "--verify", "refs/heads/factory/check", check=False
    )
    if sample in ("ordinary", "allowed"):
        assert result.returncode == published.returncode == 0, result.stderr.decode()
    else:
        assert b"push rejected" in result.stderr
        assert result.returncode and published.returncode


@pytest.mark.parametrize("includes_upstream", [True, False])
def test_push_checks_the_current_upstream_tip(receiver, includes_upstream):
    repo, remote, _, upstream = receiver
    branch = "refs/heads/factory/check"
    git(repo, "commit", "--allow-empty", "-m", "initial")
    old = git(repo, "rev-parse", "HEAD").stdout.strip()
    git(repo, "push", remote, f"HEAD:{branch}")
    git(repo, "commit", "--allow-empty", "-m", "other writer")
    advanced = git(repo, "rev-parse", "HEAD").stdout.strip()
    git(repo, "push", upstream, f"HEAD:{branch}")
    if not includes_upstream:
        git(repo, "checkout", "--detach", old)

    git(repo, "commit", "--allow-empty", "-m", "coder update")
    candidate = git(repo, "rev-parse", "HEAD").stdout.strip()
    result = git(repo, "push", remote, f"HEAD:{branch}", check=False)
    published = git(upstream, "rev-parse", branch).stdout.strip()
    if includes_upstream:
        assert result.returncode == 0, result.stderr.decode()
        assert published == candidate
    else:
        assert (
            result.returncode and b"include the current upstream tip" in result.stderr
        )
        assert published == advanced


@pytest.mark.parametrize("encoding", ["raw", "hex", "base64", "urlsafe"])
def test_anchor_across_read_boundary(receiver, encoding):
    repo, remote, refs, _ = receiver
    sample = refs[0].read_bytes()[:192]
    encoded = {
        "raw": sample,
        "hex": sample.hex().upper().encode(),
        "base64": base64.b64encode(sample),
        "urlsafe": base64.urlsafe_b64encode(sample),
    }[encoding]
    if encoding != "raw":
        encoded = b"\r\n".join(encoded[i : i + 19] for i in range(0, len(encoded), 19))
    # Split the lookup prefix itself between consecutive reads.
    (repo / "fixture").write_bytes(b"!" * (65536 - 4) + encoded)
    git(repo, "add", "fixture")
    git(repo, "commit", "-m", "boundary")
    result = git(repo, "push", remote, "HEAD:refs/heads/factory/check", check=False)
    assert result.returncode and b"push rejected (protected content)" in result.stderr


@pytest.mark.parametrize("extra", [0, 1])
def test_size_boundary_with_unrelated_allowlist_entry(receiver, monkeypatch, extra):
    repo, remote, _, _ = receiver
    data = bytes(1048576 + extra)
    allowlist = repo.parent / "allowlist"
    allowlist.write_text(hashlib.sha256(b"another blob").hexdigest())
    monkeypatch.setenv("PUSH_SIZE_ALLOWLIST", str(allowlist))
    (repo / "fixture").write_bytes(data)
    git(repo, "add", "fixture")
    git(repo, "commit", "-m", "size boundary")
    result = git(repo, "push", remote, "HEAD:refs/heads/factory/check", check=False)
    if extra:
        assert (
            result.returncode and b"push rejected (blob exceeds 1 MiB)" in result.stderr
        )
    else:
        assert result.returncode == 0, result.stderr.decode()


@pytest.mark.parametrize("upstream_deleted", [True, False])
def test_stale_lease_requires_reconciliation(receiver, upstream_deleted):
    repo, remote, _, upstream = receiver
    branch = "refs/heads/factory/check"
    git(repo, "commit", "--allow-empty", "-m", "initial")
    git(repo, "push", remote, f"HEAD:{branch}")
    old = git(remote, "rev-parse", branch).stdout
    git(repo, "commit", "--allow-empty", "-m", "advance")
    git(repo, "push", upstream, f"{'' if upstream_deleted else 'HEAD'}:{branch}")
    published = git(upstream, "show-ref", "--verify", "--quiet", branch, check=False)
    result = git(
        repo,
        "push",
        remote,
        f"{'HEAD' if upstream_deleted else ''}:{branch}",
        check=False,
    )
    assert (
        result.returncode
        and b"reconcile the staging ref with upstream" in result.stderr
    )
    assert git(remote, "rev-parse", branch).stdout == old
    if upstream_deleted:
        assert published.returncode == 1
        assert (
            git(
                upstream, "show-ref", "--verify", "--quiet", branch, check=False
            ).returncode
            == 1
        )
    else:
        assert (
            git(upstream, "rev-parse", branch).stdout
            == git(repo, "rev-parse", "HEAD").stdout
        )
