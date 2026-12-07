import hashlib
import subprocess

from projects.factory.reviewer.row_history import first_introduction, verify_repository


def test_deleted_catalogue_cannot_restart_a_window(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    def git(*args):
        return subprocess.check_output(["git", *args], text=True).strip()

    git("init")
    git("config", "user.name", "Reviewer Test")
    git("config", "user.email", "test@example.org")
    old = tmp_path / "old" / "INVARIANTS.yaml"
    old.parent.mkdir()
    old.write_text("invariants: [{id: OLD}]")
    git("add", ".")
    git("commit", "-m", "introduce")
    old.unlink()
    git("add", "-u")
    git("commit", "-m", "retire")
    new = tmp_path / "INVARIANTS.yaml"
    new.write_text("invariants: [{id: OLD}, {id: NEW}]")
    git("add", ".")
    git("commit", "-m", "restore")
    merge = git("rev-parse", "HEAD")
    assert not first_introduction(merge, "OLD")
    assert first_introduction(merge, "NEW")


def test_service_checks_immutable_base_history(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    source = tmp_path / "source"
    subprocess.run(["git", "init", "-q", str(source)], check=True)

    def git(*args):
        return subprocess.check_output(
            ["git", "-C", str(source), *args], text=True
        ).strip()

    git("config", "user.name", "Reviewer Test")
    git("config", "user.email", "test@example.org")
    (source / "INVARIANTS.yaml").write_text("invariants: [{id: RETIRED}]")
    git("add", ".")
    git("commit", "-qm", "introduce")
    git("rm", "INVARIANTS.yaml")
    git("commit", "-qm", "retire")
    (source / "new").mkdir()
    (source / "new/INVARIANTS.yaml").write_text(
        "invariants: [{id: RETIRED}, {id: NEW}]"
    )
    git("add", ".")
    git("commit", "-qm", "restore")
    merge = git("rev-parse", "HEAD")
    parent = git("rev-parse", "HEAD^")
    repo = "example/repo"
    mirror = tmp_path / hashlib.sha256(repo.encode()).hexdigest()
    git("init", "--bare", str(mirror))

    # Exercise the real fetch transport on a cold cache and on the next base.
    def cached(*args):
        return subprocess.check_output(
            ["git", "--git-dir", str(mirror), *args], text=True
        ).strip()

    cached(
        "config",
        "url." + source.as_uri() + ".insteadOf",
        "https://github.com/" + repo + ".git",
    )
    assert not verify_repository(repo, parent, merge, "NEW", tmp_path)
    assert cached("rev-parse", "refs/row-history/base") == parent
    partial = mirror / "objects/pack/tmp_pack_interrupted"
    partial.write_bytes(b"incomplete")
    ref_lock = mirror / "refs/row-history/base.lock"
    ref_lock.touch()
    assert not verify_repository(repo, merge, merge, "RETIRED", tmp_path)
    assert cached("rev-parse", "refs/row-history/base") == merge
    assert not partial.exists()
    assert not ref_lock.exists()
    assert verify_repository(repo, merge, merge, "NEW", tmp_path)
    assert not verify_repository(repo, parent, merge, "NEW", tmp_path)

    # A topic commit is reachable from the base but did not land the row.
    base_branch = git("branch", "--show-current")
    git("switch", "-qc", "topic")
    catalogue = source / "new/INVARIANTS.yaml"
    catalogue.write_text("invariants: [{id: RETIRED}, {id: NEW}, {id: SIDE}]")
    git("commit", "-qam", "add on topic")
    side = git("rev-parse", "HEAD")
    git("switch", "-q", base_branch)
    git("merge", "--no-ff", "--quiet", "-m", "land topic", side)
    landed = git("rev-parse", "HEAD")
    assert not verify_repository(repo, landed, side, "SIDE", tmp_path)
    assert verify_repository(repo, landed, landed, "SIDE", tmp_path)
