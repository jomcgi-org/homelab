import base64
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys

import pytest


BRANCH = "refs/heads/factory/check"
NO_OBJECT = "0" * 40


def git(repo, *args, check=True, **options):
    return subprocess.run(
        ["git", "-C", repo, *args], check=check, capture_output=True, **options
    )


def head(repo, revision="HEAD"):
    return git(repo, "rev-parse", revision).stdout.decode().strip()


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
        # A line feed in the first sample shows what each Git field does to it.
        random = hashlib.shake_256(path.name.encode()).digest(65531)
        path.write_bytes(b"line\n" + random)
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
        "limit",
        "large",
        "binary",
        "layer",
        "base64",
        "hex",
        "wrapped-hex",
        "missing-index",
        "empty-index",
    ],
)
def test_push(receiver, sample, monkeypatch):
    repo, remote, refs, upstream = receiver
    part = refs[sample == "layer"].read_bytes()[1001:24003]
    data = {
        "ordinary": b"ordinary source change\n",
        "limit": bytes(1048576),
        "large": bytes(1048577),
        "base64": base64.encodebytes(part),
        "hex": part.hex().encode(),
    }.get(sample, part)
    if sample == "wrapped-hex":
        encoded = refs[0].read_bytes()[:192].hex().encode()
        data = b"x" * 65400 + b"\n".join(
            encoded[start : start + 65] for start in range(0, len(encoded), 65)
        )
    if sample == "missing-index":
        monkeypatch.delenv("MANDOLINE_INDEX")
    if sample == "empty-index":
        (repo.parent / "index").write_text("[]")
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
    if sample in ("ordinary", "limit"):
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
def test_each_encoding(receiver, encoding):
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
    # Start late, so a scan of the first 64 KiB is not enough.
    (repo / "fixture").write_bytes(b"!" * (65536 - 4) + encoded)
    git(repo, "add", "fixture")
    git(repo, "commit", "-m", "fixture")
    result = git(repo, "push", remote, "HEAD:refs/heads/factory/check", check=False)
    assert result.returncode and b"push rejected (protected content)" in result.stderr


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


def store(repo, kind, content):
    # A sample can hold a NUL byte, which Git refuses in a commit by default.
    options = ("-t", kind, "-w", "--stdin", "--literally")
    return git(repo, "hash-object", *options, input=content).stdout.decode().strip()


def tree_with(repo, names):
    blob = store(repo, "blob", b"clean").encode()
    entries = b"".join(b"100644 blob %s\t%s\0" % (blob, name) for name in names)
    tree = git(repo, "mktree", "-z", input=entries).stdout.decode().strip()
    return git(repo, "commit-tree", tree, "-m", "clean").stdout.decode().strip()


@pytest.mark.parametrize(
    "place", ["message", "signature", "file name", "inner tag", "outer tag"]
)
def test_protected_content_outside_a_blob(receiver, place):
    repo, remote, refs, upstream = receiver
    sample = refs[0].read_bytes()[:192]
    wrapped = b"\n".join(sample.hex().encode()[i : i + 64] for i in range(0, 384, 64))
    git(repo, "commit", "--allow-empty", "-m", "base")
    tip = "HEAD"
    if place == "message":
        # Start late, so a scan of the first 64 KiB is not enough.
        message = b"x" * 70000 + b"\n" + wrapped
        git(repo, "commit", "--allow-empty", "-F", "-", input=message)
    elif place == "signature":
        # Git puts a space after each line feed in a header.
        signature = b"\ngpgsig " + sample.replace(b"\n", b"\n ")
        commit = git(repo, "cat-file", "commit", "HEAD").stdout
        tip = store(repo, "commit", commit.replace(b"\n\n", signature + b"\n\n", 1))
    elif place == "file name":
        tip = tree_with(repo, [wrapped])
    else:
        # A tag can point to a tag, and Git sends both.
        for name in ("inner tag", "outer tag"):
            text = wrapped if name == place else b"clean"
            name = name.split()[0]
            git(repo, "tag", "-a", name, tip, "-F", "-", input=text)
            tip = name
    result = git(repo, "push", remote, f"{tip}:{BRANCH}", check=False)
    assert result.returncode and b"push rejected (protected content)" in result.stderr
    assert not git(upstream, "for-each-ref").stdout


@pytest.mark.parametrize("kind", ["commit", "tree", "tag"])
def test_size_limit_covers_each_kind(receiver, kind):
    repo, remote, _, upstream = receiver
    message = b"x" * 1048577
    git(repo, "commit", "--allow-empty", "-m", "base")
    tip = "HEAD"
    if kind == "commit":
        git(repo, "commit", "--allow-empty", "-F", "-", input=message)
    elif kind == "tree":
        tip = tree_with(repo, [b"%0200d" % number for number in range(5000)])
    else:
        git(repo, "tag", "-a", "large", "-F", "-", input=message)
        tip = "large"
    result = git(repo, "push", remote, f"{tip}:{BRANCH}", check=False)
    error = f"push rejected ({kind} exceeds 1 MiB)".encode()
    assert result.returncode and error in result.stderr
    assert not git(upstream, "for-each-ref").stdout


@pytest.mark.parametrize("dirty", ["first", "last", "beside a deletion"])
def test_each_branch_of_a_push_is_scanned(receiver, dirty):
    repo, remote, refs, upstream = receiver
    git(repo, "commit", "--allow-empty", "-m", "clean")
    clean = head(repo)
    git(repo, "push", remote, f"HEAD:{BRANCH}-old")
    (repo / "fixture").write_bytes(refs[0].read_bytes())
    git(repo, "add", "fixture")
    git(repo, "commit", "-m", "dirty")
    refspecs = {
        "first": [f"HEAD:{BRANCH}-1", f"{clean}:{BRANCH}-2"],
        "last": [f"{clean}:{BRANCH}-1", f"HEAD:{BRANCH}-2"],
        "beside a deletion": [f"HEAD:{BRANCH}-1", f":{BRANCH}-old"],
    }[dirty]
    result = git(repo, "push", remote, *refspecs, check=False)
    assert result.returncode and b"push rejected (protected content)" in result.stderr
    published = git(upstream, "for-each-ref", "--format=%(refname)").stdout.decode()
    assert published.split() == [f"{BRANCH}-old"]


@pytest.mark.parametrize(
    "ref",
    [
        "refs/heads/main",
        "refs/heads/factory",
        "refs/heads/factory-x/check",
        "refs/heads/factory/check@other",
        "refs/tags/factory/check",
    ],
)
def test_only_factory_branches(receiver, ref):
    repo, remote, _, upstream = receiver
    git(repo, "commit", "--allow-empty", "-m", "initial")
    result = git(repo, "push", remote, f"HEAD:{ref}", check=False)
    assert (
        result.returncode
        and b"push rejected (expected a factory work branch)" in result.stderr
    )
    assert not git(upstream, "for-each-ref").stdout


def receive(remote, command, pack):
    request = b"%04x%s0000%s" % (len(command) + 4, command, pack)
    return git(remote, "receive-pack", "--stateless-rpc", ".", input=request)


def test_newline_in_a_ref_name_hides_no_blob(receiver):
    # The second line is part of the first ref name. For rev-list,
    # <dirty>:a..<clean> is a range without the blob at a. For git push, it is
    # the path a..<clean>, which holds the clean commit.
    repo, remote, refs, upstream = receiver
    git(repo, "commit", "--allow-empty", "-m", "clean")
    clean = head(repo)
    (repo / "a").write_bytes(refs[0].read_bytes())
    git(repo, "add", "a")
    gitlink = f"160000,{clean},a..{clean}"
    git(repo, "update-index", "--add", "--cacheinfo", gitlink)
    git(repo, "commit", "-m", "dirty")
    dirty = head(repo)
    command = (
        f"{NO_OBJECT} {dirty} {BRANCH}\n"
        f"{NO_OBJECT} {dirty}:a..{clean} {BRANCH}-2\0report-status"
    ).encode()
    pack = git(repo, "pack-objects", "--revs", "--stdout", "-q", input=dirty.encode())
    result = receive(remote, command, pack.stdout)
    assert b"push rejected (expected a factory work branch)" in result.stderr
    assert not git(upstream, "for-each-ref").stdout


def test_damaged_object_is_refused(receiver):
    repo, remote, _, upstream = receiver
    data = hashlib.shake_256(b"clean").digest(65536)
    (repo / "fixture").write_bytes(data)
    git(repo, "add", "fixture")
    git(repo, "commit", "-m", "fixture")
    # The pack omits the blob, so Git reads the short copy in the receiver.
    blob = store(remote, "blob", data)
    copy = remote / "objects" / blob[:2] / blob[2:]
    copy.chmod(0o600)
    copy.write_bytes(copy.read_bytes()[:-1000])
    names = f"{head(repo)}\n{head(repo, 'HEAD:')}\n".encode()
    pack = git(repo, "pack-objects", "--stdout", "-q", input=names)
    command = f"{NO_OBJECT} {head(repo)} {BRANCH}\0report-status".encode()
    result = receive(remote, command, pack.stdout)
    assert b"push rejected (cannot read blob)" in result.stderr
    assert not git(upstream, "for-each-ref").stdout


@pytest.mark.parametrize("kind,dirty", [("blob", "HEAD:fixture"), ("tree", "HEAD:")])
def test_replace_ref_hides_no_blob(receiver, kind, dirty):
    repo, remote, refs, upstream = receiver
    (repo / "fixture").write_bytes(refs[0].read_bytes())
    git(repo, "add", "fixture")
    git(repo, "commit", "-m", "fixture")
    empty = git(remote, "hash-object", "-t", kind, "-w", "--stdin", input=b"").stdout
    git(remote, "update-ref", f"refs/replace/{head(repo, dirty)}", empty.strip())
    result = git(repo, "push", remote, f"HEAD:{BRANCH}", check=False)
    assert result.returncode and b"push rejected (protected content)" in result.stderr
    assert not git(upstream, "for-each-ref").stdout


def test_push_sends_no_other_ref(receiver):
    repo, remote, _, upstream = receiver
    git(repo, "commit", "--allow-empty", "-m", "initial")
    git(repo, "push", remote, f"HEAD:{BRANCH}")
    git(repo, "tag", "-a", "held", "-m", "held")
    git(remote, "fetch", repo, "refs/tags/held:refs/tags/held")
    git(remote, "config", "push.followTags", "true")
    git(repo, "commit", "--allow-empty", "-m", "next")
    git(repo, "push", remote, f"HEAD:{BRANCH}")
    assert git(upstream, "for-each-ref", "--format=%(refname)").stdout.split() == [
        BRANCH.encode()
    ]


def test_push_replaces_a_rebased_branch(receiver):
    repo, remote, _, upstream = receiver
    git(repo, "commit", "--allow-empty", "-m", "initial")
    git(repo, "push", remote, f"HEAD:{BRANCH}")
    git(repo, "commit", "--amend", "--allow-empty", "-m", "rebased")
    git(repo, "push", "--force", remote, f"HEAD:{BRANCH}")
    assert head(upstream, BRANCH) == head(repo)


def test_two_branches_move_together_or_not_at_all(receiver):
    repo, remote, _, upstream = receiver
    other = f"{BRANCH}-2"
    git(repo, "commit", "--allow-empty", "-m", "initial")
    initial = head(repo)
    git(repo, "push", remote, f"HEAD:{BRANCH}", f"HEAD:{other}")
    git(repo, "commit", "--allow-empty", "-m", "another writer")
    another = head(repo)
    git(repo, "push", upstream, "HEAD:refs/heads/held")
    git(repo, "reset", "--hard", initial)
    git(repo, "commit", "--allow-empty", "-m", "update")
    # The other writer moves the first branch after the hook reads the refs
    # and before the hook pushes.
    setting = "remote.public-fixture.receivepack"
    receive = git(remote, "config", setting).stdout.decode().strip()
    move = f"git --git-dir='{upstream}' update-ref {BRANCH} {another}"
    move = receive.replace("git-receive-pack", move)
    git(remote, "config", setting, f"{move} && {receive}")

    result = git(repo, "push", remote, f"HEAD:{BRANCH}", f"HEAD:{other}", check=False)
    assert result.returncode and b"push rejected" in result.stderr
    assert head(upstream, BRANCH) == another
    assert head(upstream, other) == initial
