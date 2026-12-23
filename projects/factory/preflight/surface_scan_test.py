import json

import pytest

from preflight import surface_scan, workers_ai

ENGINE_GO = """\
package engine

type RunState int

type Engine struct {
	mu         sync.Mutex
	conn       *sql.Conn
	leaseUntil time.Time
	state      RunState
}

func (e *Engine) Claim(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.conn.ExecContext(ctx, "SELECT pg_advisory_lock(1)"); err != nil {
		e.state = Failed
		return err
	}
	switch e.state {
	case Idle:
		time.AfterFunc(time.Second, e.retry)
	}
	return nil
}
"""
CACHE_PY = """\
import threading


class Cache:
    def __init__(self):
        self._lock = threading.Lock()
        self.entries = {}

    def load(self, key):
        try:
            return self.entries[key]
        except KeyError:
            self.entries.pop(key, None)
            raise
"""
PLAIN_GO = """\
package plain

func Add(a, b int) int { return a + b }
"""
INVARIANTS = """\
invariants:
- id: X-1
  statement: The covered file keeps its guarantee.
  mechanism:
  - svc/covered.go
  test: //svc:covered_test
  state: live
- id: X-2
  statement: The cache has no proof yet.
  mechanism:
  - svc/cache.py
  state: unproven
"""
MANIFEST = """\
spec = "model.tla"

[[anchors]]
name = "Claim"
file = "svc/anchored.go"
symbol = "Engine.Claim"
"""
PATHS = [
    "svc/engine.go",
    "svc/cache.py",
    "svc/plain.go",
    "svc/covered.go",
    "svc/anchored.go",
]


@pytest.fixture(autouse=True)
def online(monkeypatch):
    monkeypatch.delenv(workers_ai.OFFLINE_ENV, raising=False)


@pytest.fixture
def repo(tmp_path):
    files = {
        "svc/engine.go": ENGINE_GO,
        "svc/cache.py": CACHE_PY,
        "svc/plain.go": PLAIN_GO,
        "svc/covered.go": ENGINE_GO,
        "svc/anchored.go": ENGINE_GO,
        "svc/INVARIANTS.yaml": INVARIANTS,
        "svc/specs/tla-manifest.toml": MANIFEST,
    }
    for path, text in files.items():
        (tmp_path / path).parent.mkdir(parents=True, exist_ok=True)
        (tmp_path / path).write_text(text)
    return tmp_path


def offline():
    return workers_ai.Client(offline=True)


def answering(yes_for):
    """A client whose model says yes to every question for the named paths."""

    def transport(url, headers, body, timeout):
        request = json.loads(body)
        value = request["state"]["path"] in yes_for
        return 200, json.dumps(
            {"result": {q: value for q in request["questions"]}}
        ).encode()

    return transport


def test_each_structural_marker_is_found():
    result = surface_scan.analyze("svc/engine.go", ENGINE_GO)
    assert set(result["markers"]) == {
        "lock",
        "lease",
        "fsm",
        "sql_conn",
        "error_path_mutation",
        "retry_timer",
    }
    assert result["markers"]["fsm"] == 2  # the state type and the switch on state
    cache = surface_scan.analyze("svc/cache.py", CACHE_PY)
    assert set(cache["markers"]) == {"lock", "error_path_mutation"}


def test_negative_control_markers_follow_the_code():
    assert surface_scan.analyze("svc/plain.go", PLAIN_GO) == {
        "score": 0,
        "markers": {},
        "lines": [],
    }
    without_lock = ENGINE_GO.replace("sync.Mutex", "int").replace("e.mu.Lock()", "")
    assert "lock" not in surface_scan.analyze("svc/engine.go", without_lock)["markers"]
    # An error branch that only returns is no error-path mutation.
    read_only = ENGINE_GO.replace("\t\te.state = Failed\n", "")
    assert (
        "error_path_mutation" not in surface_scan.analyze("e.go", read_only)["markers"]
    )
    lower = surface_scan.analyze("e.go", read_only)["score"]
    assert lower < surface_scan.analyze("e.go", ENGINE_GO)["score"]


def test_rank_orders_by_score_and_excludes_covered_files(repo):
    report = surface_scan.scan(repo, PATHS, offline())
    assert report["version"] == 1
    assert [(e["rank"], e["path"]) for e in report["ranked"]] == [
        (1, "svc/engine.go"),
        (2, "svc/cache.py"),
    ]
    assert report["ranked"][0]["score"] > report["ranked"][1]["score"] > 0
    assert report["unmarked"] == 1
    assert report["excluded"] == [
        {
            "path": "svc/anchored.go",
            "covered_by": "tla-manifest:svc/specs/tla-manifest.toml",
        },
        {"path": "svc/covered.go", "covered_by": "invariant:X-1"},
    ]


def test_negative_control_only_a_live_row_or_an_anchor_excludes(repo):
    # X-2 is unproven, so svc/cache.py stays ranked (asserted above). When
    # X-1 loses its live state and the manifest goes, both files are ranked.
    catalogue = repo / "svc/INVARIANTS.yaml"
    catalogue.write_text(
        catalogue.read_text().replace(
            "  test: //svc:covered_test\n  state: live", "  state: unproven"
        )
    )
    (repo / "svc/specs/tla-manifest.toml").unlink()
    report = surface_scan.scan(repo, PATHS, offline())
    assert report["excluded"] == []
    assert {"svc/covered.go", "svc/anchored.go"} <= {
        e["path"] for e in report["ranked"]
    }


def test_offline_keeps_the_deterministic_rank_and_labels_it(repo):
    report = surface_scan.scan(repo, PATHS, offline(), top_n=1)
    first, second = report["ranked"]
    assert first["model"] == {"label": "unavailable", "reason": "offline"}
    assert second["model"] is None  # outside the top set: not asked
    assert report["rank_source"] == "deterministic" and report["model"] == "unavailable"
    assert "pass" not in json.dumps(report)


def test_model_reorders_the_top_set(repo):
    client = workers_ai.Client(transport=answering({"svc/cache.py"}))
    report = surface_scan.scan(repo, PATHS, client)
    assert [e["path"] for e in report["ranked"]] == ["svc/cache.py", "svc/engine.go"]
    assert [e["deterministic_rank"] for e in report["ranked"]] == [2, 1]
    assert report["rank_source"] == "model" and report["model"] == "ok"
    assert report["ranked"][0]["model"]["answers"] == dict.fromkeys(
        surface_scan.QUESTIONS, True
    )
    assert report["model_usage"]["requests"] == 2


def test_partial_model_answers_keep_the_deterministic_rank(repo):
    client = workers_ai.Client(transport=answering({"svc/cache.py"}), max_requests=1)
    report = surface_scan.scan(repo, PATHS, client)
    assert [e["path"] for e in report["ranked"]] == ["svc/engine.go", "svc/cache.py"]
    assert [e["model"]["label"] for e in report["ranked"]] == ["ok", "unavailable"]
    assert report["ranked"][1]["model"]["reason"] == "cap"
    assert report["rank_source"] == "deterministic" and report["model"] == "unavailable"


def test_hash_cache_skips_unchanged_files(repo, monkeypatch):
    cache = repo / "state/cache.json"
    model = answering(set())
    first = surface_scan.scan(
        repo, PATHS, workers_ai.Client(transport=model), cache_path=cache
    )
    assert len(first["ranked"]) == 2 and first["unchanged"] == []

    second = surface_scan.scan(
        repo, PATHS, workers_ai.Client(transport=model), cache_path=cache
    )
    assert second["ranked"] == [] and second["model_usage"]["requests"] == 0
    assert second["unchanged"] == ["svc/cache.py", "svc/engine.go", "svc/plain.go"]

    (repo / "svc/cache.py").write_text(CACHE_PY + "# changed\n")
    third = surface_scan.scan(
        repo, PATHS, workers_ai.Client(transport=model), cache_path=cache
    )
    assert [e["path"] for e in third["ranked"]] == ["svc/cache.py"]
    assert third["unchanged"] == ["svc/engine.go", "svc/plain.go"]

    # Negative controls: no cache path, or new heuristics, scans every file again.
    assert len(surface_scan.scan(repo, PATHS, offline())["ranked"]) == 2
    monkeypatch.setattr(surface_scan, "HEURISTICS_VERSION", 99)
    again = surface_scan.scan(
        repo, PATHS, workers_ai.Client(transport=model), cache_path=cache
    )
    assert len(again["ranked"]) == 2 and again["unchanged"] == []


def test_an_unanswered_file_is_not_cached(repo):
    cache = repo / "cache.json"
    surface_scan.scan(repo, PATHS, offline(), cache_path=cache, top_n=1)
    assert sorted(json.loads(cache.read_text())["files"]) == [
        "svc/cache.py",
        "svc/plain.go",
    ]
    report = surface_scan.scan(repo, PATHS, offline(), cache_path=cache, top_n=1)
    assert [e["path"] for e in report["ranked"]] == ["svc/engine.go"]


def test_candidates_come_from_the_injected_query():
    seen = []

    def run_query(expression):
        seen.append(expression)
        return [
            "//svc:engine.go",
            "//svc:engine_test.go",
            "//svc/sub:deep/cache.py",
            "//svc:testdata/fixture.go",
            "//svc:api.pb.go",
            "//svc:README.md",
            "//:root.py",
            "@external//pkg:file.go",
        ]

    assert surface_scan.candidates("//svc/...", run_query) == [
        "root.py",
        "svc/engine.go",
        "svc/sub/deep/cache.py",
    ]
    assert seen == ['kind("source file", //svc/...:*)']


def test_cli_emits_versioned_json(repo, capsys):
    listing = repo / "files.txt"
    listing.write_text("\n".join(PATHS) + "\nsvc/engine_test.go\n")
    code = surface_scan.main(
        ["--repo-root", str(repo), "--files-from", str(listing), "--offline"]
    )
    report = json.loads(capsys.readouterr().out)
    assert code == 0 and report["version"] == 1 and report["candidates"] == 5
    assert report["model"] == "unavailable"

    code = surface_scan.main(
        ["--repo-root", str(repo), "--scope", "//svc/...", "--offline"],
        run_query=lambda expression: ["//svc:cache.py"],
    )
    assert code == 0
    assert [e["path"] for e in json.loads(capsys.readouterr().out)["ranked"]] == [
        "svc/cache.py"
    ]


def test_cli_fails_when_the_query_fails(repo, capsys):
    def broken(expression):
        raise OSError("bazel not found")

    assert surface_scan.main(["--repo-root", str(repo)], run_query=broken) == 2
    assert capsys.readouterr().out == ""


def test_a_ranked_file_past_the_limit_is_not_cached(repo):
    cache = repo / "cache.json"
    model = answering(set())
    first = surface_scan.scan(
        repo, PATHS, workers_ai.Client(transport=model), cache_path=cache, limit=1
    )
    assert [e["path"] for e in first["ranked"]] == ["svc/engine.go"]
    assert first["ranked_total"] == 2
    # The unreported file is ranked on the next run, not listed as unchanged.
    second = surface_scan.scan(
        repo, PATHS, workers_ai.Client(transport=model), cache_path=cache, limit=1
    )
    assert [e["path"] for e in second["ranked"]] == ["svc/cache.py"]
    assert second["unchanged"] == ["svc/engine.go", "svc/plain.go"]
    third = surface_scan.scan(
        repo, PATHS, workers_ai.Client(transport=model), cache_path=cache, limit=1
    )
    assert third["ranked"] == [] and len(third["unchanged"]) == 3


class Exploding(workers_ai.Client):
    """A client whose model step raises an error no tool expects."""

    def decide(self, state, questions):
        raise RuntimeError("boom")

    def extract(self, text, fields):
        raise RuntimeError("boom")


def test_a_model_exception_keeps_the_deterministic_report(repo, monkeypatch, capsys):
    expected = surface_scan.scan(repo, PATHS, offline())
    report = surface_scan.scan(repo, PATHS, Exploding())
    assert [e["path"] for e in report["ranked"]] == [
        e["path"] for e in expected["ranked"]
    ]
    assert report["ranked"][0]["model"] == {
        "label": "unavailable",
        "reason": "error",
        "detail": "RuntimeError",
    }
    assert report["rank_source"] == "deterministic" and report["model"] == "unavailable"

    def boom(url, headers, body, timeout):
        raise RuntimeError("boom")

    monkeypatch.setattr(workers_ai, "urllib_transport", boom)
    listing = repo / "files.txt"
    listing.write_text("\n".join(PATHS))
    assert (
        surface_scan.main(["--repo-root", str(repo), "--files-from", str(listing)]) == 0
    )
    printed = json.loads(capsys.readouterr().out)
    assert len(printed["ranked"]) == 2 and printed["model"] == "unavailable"
    assert printed["ranked"][0]["model"]["reason"] == "transport"


@pytest.mark.parametrize("lead", ["./", " ./", "svc/../", "{root}/"])
def test_files_from_takes_each_spelling_of_a_path(repo, capsys, lead):
    listing = repo / "files.txt"
    # The file also has the plain path, and the scan reads each file once.
    listing.write_text("".join(f"{lead.format(root=repo)}{p}\n\n{p}\n" for p in PATHS))
    args = ["--repo-root", str(repo), "--files-from", str(listing), "--offline"]
    assert surface_scan.main(args) == 0
    report = json.loads(capsys.readouterr().out)
    assert report["candidates"] == len(PATHS)
    assert [e["path"] for e in report["excluded"]] == [
        "svc/anchored.go",
        "svc/covered.go",
    ]
    assert [e["path"] for e in report["ranked"]] == ["svc/engine.go", "svc/cache.py"]


def test_a_link_to_a_covered_file_is_covered(repo, capsys):
    (repo / "svc/link.go").symlink_to("covered.go")
    args = ["--repo-root", str(repo), "--scope", "//svc/...", "--offline"]
    assert surface_scan.main(args, run_query=lambda _: ["//svc:link.go"]) == 0
    report = json.loads(capsys.readouterr().out)
    assert [e["path"] for e in report["excluded"]] == ["svc/covered.go"]


def test_files_from_refuses_a_path_outside_the_repository(repo, capsys):
    listing = repo / "files.txt"
    listing.write_text("../other/engine.go\n")
    args = ["--repo-root", str(repo), "--files-from", str(listing), "--offline"]
    assert surface_scan.main(args) == 2
    assert capsys.readouterr().out == ""
