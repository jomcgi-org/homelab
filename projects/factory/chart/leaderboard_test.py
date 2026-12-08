import base64
import json
import os
from pathlib import Path
import runpy
from urllib.error import HTTPError

import pytest

module = runpy.run_path(
    os.getenv("SCRIPT", Path(__file__).parent / "files/leaderboard.py")
)
snapshot = module["snapshot"]
ROW = dict(arm="control", n=8, merges=4, reverts=0, median_rounds=1, median_minutes=3)


def test_public_shape():
    [arm] = snapshot([ROW])
    assert set(arm) == {
        "arm",
        "n",
        "median_minutes",
        "median_rounds",
        "merge_rate",
        "revert_rate",
    }
    for key in ("merge_rate", "revert_rate"):
        assert set(arm[key]) == {"value", "low", "high"}
    assert arm["merge_rate"] == {"value": 0.5, "low": 0.21522, "high": 0.78478}
    assert snapshot([dict(ROW, merges=0)])[0]["revert_rate"] is None


def test_rejects_private_fields():
    with pytest.raises(ValueError):
        snapshot([dict(ROW, work_item_id=1)])
    with pytest.raises(ValueError):
        snapshot([dict(ROW, median_rounds={"title": "private"})])


@pytest.mark.parametrize(
    "arm", ["mandoline", "Codex-Mandoline", "astra-MANDOLINE-high"]
)
def test_rejects_mandoline_arms(arm):
    with pytest.raises(ValueError, match="private arm"):
        snapshot([ROW, dict(ROW, arm=arm)])


def test_query_excludes_mandoline_arms():
    sql = Path(
        os.getenv("QUERY", Path(__file__).parent / "files/leaderboard.sql")
    ).read_text()
    selects = [line for line in sql.splitlines() if "WHERE arm IS NOT NULL" in line]
    assert len(selects) == 2
    assert all("arm !~* 'mandoline'" in line for line in selects)


def _stub_publish(
    monkeypatch,
    *,
    base="base",
    branch_head=None,
    branch_parents=None,
    branch_content=b"[]",
    pulls=None,
):
    publish = module["publish"]
    repo = "https://api.github.com/repos/jomcgi-org/homelab"
    path = "/contents/projects/jomcgi-site/web/src/factory-outcomes.json"
    branch = "leaderboard/oldblob"
    writes = []

    def api(url, token, method="GET", payload=None):
        if (
            url
            == "http://broker/github/leaderboard-token?repository=jomcgi-org/homelab"
        ):
            assert token == "projected"
            return {"token": "installation"}
        assert token == "installation" and url.startswith(repo)
        route = url.removeprefix(repo)
        if method != "GET":
            writes.append((method, route, payload))
            if route == "/git/trees":
                return {"sha": "newtree"}
            if route == "/git/commits":
                return {"sha": "newcommit"}
            return {}
        if route == "/git/ref/heads/main":
            return {"object": {"sha": base}}
        if route == "/git/ref/heads/" + branch:
            if branch_head is None:
                raise HTTPError(url, 404, "absent", {}, None)
            return {"object": {"sha": branch_head}}
        if route == "/git/commits/" + base:
            return {"tree": {"sha": "basetree"}, "parents": [{"sha": "older"}]}
        if branch_head is not None and route == "/git/commits/" + branch_head:
            return {
                "tree": {"sha": "branchtree"},
                "parents": [{"sha": p} for p in (branch_parents or [])],
            }
        if route == path + "?ref=" + base:
            return {"sha": "oldblob", "content": base64.b64encode(b"[]")}
        if route == path + "?ref=" + branch:
            return {"sha": "branchblob", "content": base64.b64encode(branch_content)}
        assert route == "/pulls?base=main&head=jomcgi-org:" + branch
        return pulls or []

    monkeypatch.setenv("BROKER_URL", "http://broker")
    monkeypatch.setattr(Path, "read_text", lambda self: "projected")
    monkeypatch.setitem(publish.__globals__, "api", api)
    return publish, branch, writes


def test_publish_proposes_only_the_site_snapshot(monkeypatch):
    publish, branch, writes = _stub_publish(monkeypatch)
    publish([ROW])
    tree, commit, ref, pull = writes
    assert tree == (
        "POST",
        "/git/trees",
        {
            "base_tree": "basetree",
            "tree": [
                {
                    "path": "projects/jomcgi-site/web/src/factory-outcomes.json",
                    "mode": "100644",
                    "type": "blob",
                    "content": json.dumps(snapshot([ROW]), indent=2) + "\n",
                }
            ],
        },
    )
    assert commit == (
        "POST",
        "/git/commits",
        {
            "message": "chore(jomcgi-site): refresh factory outcomes",
            "tree": "newtree",
            "parents": ["base"],
        },
    )
    assert ref == (
        "POST",
        "/git/refs",
        {"ref": "refs/heads/" + branch, "sha": "newcommit"},
    )
    assert pull[:2] == ("POST", "/pulls")
    assert pull[2]["head"] == branch and pull[2]["base"] == "main"


@pytest.mark.parametrize(
    "same_content",
    [True, False],
    ids=["same-snapshot-stale-base", "updated-snapshot-stale-base"],
)
def test_publish_rebases_stale_branch_onto_current_main(monkeypatch, same_content):
    current = (
        (json.dumps(snapshot([ROW]), indent=2) + "\n").encode()
        if same_content
        else b"[]"
    )
    publish, branch, writes = _stub_publish(
        monkeypatch,
        base="newmain",
        branch_head="stalehead",
        branch_parents=["oldmain"],
        branch_content=current,
        pulls=[{"number": 9609}],
    )
    publish([ROW])
    tree, commit, ref = writes
    assert tree[0:2] == ("POST", "/git/trees")
    assert tree[2]["base_tree"] == "basetree"
    assert commit == (
        "POST",
        "/git/commits",
        {
            "message": "chore(jomcgi-site): refresh factory outcomes",
            "tree": "newtree",
            "parents": ["newmain"],
        },
    )
    assert ref == (
        "PATCH",
        "/git/refs/heads/" + branch,
        {"sha": "newcommit", "force": True},
    )


def test_publish_skips_update_when_branch_is_current(monkeypatch):
    current = (json.dumps(snapshot([ROW]), indent=2) + "\n").encode()
    publish, _, writes = _stub_publish(
        monkeypatch,
        base="currentmain",
        branch_head="branchhead",
        branch_parents=["currentmain"],
        branch_content=current,
        pulls=[{"number": 9609}],
    )
    publish([ROW])
    assert writes == []


def test_publish_updates_content_on_current_base(monkeypatch):
    publish, branch, writes = _stub_publish(
        monkeypatch,
        base="currentmain",
        branch_head="branchhead",
        branch_parents=["currentmain"],
        branch_content=b"[]",
        pulls=[{"number": 9609}],
    )
    publish([ROW])
    tree, commit, ref = writes
    assert tree[0:2] == ("POST", "/git/trees")
    assert commit[2]["parents"] == ["currentmain"]
    assert ref == (
        "PATCH",
        "/git/refs/heads/" + branch,
        {"sha": "newcommit", "force": True},
    )
