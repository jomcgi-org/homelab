import subprocess

from projects.factory.reviewer.row_history import first_introduction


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
