# The target ships guard_test.py alongside this test for its receiver fixture.
# gazelle:ignore guard_test,guard_test.git,guard_test.receiver
from guard_test import git, receiver as receiver_fixture


def test_removed_blob_blocks_branch_update(receiver_fixture):
    repo, staging, samples, upstream = receiver_fixture
    ref = "refs/heads/factory/reachability"
    git(repo, "commit", "--allow-empty", "-m", "clean base")
    git(repo, "push", staging, f"HEAD:{ref}")
    base = git(repo, "rev-parse", "HEAD").stdout

    (repo / "sample").write_bytes(samples[0].read_bytes())
    git(repo, "add", "sample")
    git(repo, "commit", "-m", "add indexed sample")
    git(repo, "rm", "sample")
    git(repo, "commit", "-m", "restore clean tree")

    push = git(repo, "push", staging, f"HEAD:{ref}", check=False)
    assert push.returncode != 0
    assert b"push rejected (protected content)" in push.stderr
    for remote in (staging, upstream):
        assert git(remote, "rev-parse", ref).stdout == base
