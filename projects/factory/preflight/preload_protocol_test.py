import json

import pytest

from preflight import preload_protocol, workers_ai

TARGET = "svc/pkg/engine.go"
ENGINE_GO = """\
package pkg

var ErrLeaseLost = errors.New("lease lost")

const maxRetries = 3

type Engine struct {
	mu sync.Mutex
}

func (e *Engine) Claim(ctx context.Context, run *Run) error {
	// if run == nil in a comment is not a branch
	if run == nil {
		return ErrLeaseLost
	}
	if err := e.store.Save(ctx, run); err != nil {
		if errors.Is(err, ErrGone) {
			return nil
		}
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if len(run.Attempts) > 5 {
		return nil
	}
	return nil
}
"""
STORE_GO = """\
package pkg

var ErrGone = errors.New("gone")
"""
TEST_GO = """\
package pkg

var ErrOnlyInTest = errors.New("test")
"""
ARCHITECTURE = """\
# Service

The engine claims one run for each worker.

We assume a single connector replica
holds the lease at a time.

Clock skew between replicas is deferred to HOME-9.
"""
INVARIANTS = """\
invariants:
- id: S-1
  statement: One writer owns a run.
  mechanism:
  - svc/pkg/engine.go
  test: //svc/pkg:pkg_test
  state: live
- id: S-2
  statement: A lost lease stops the writer.
  mechanism:
  - svc/pkg/engine.go
  state: unproven
- id: S-3
  statement: A retry sends the same bytes.
  mechanism: []
  state: designed
"""
MANDOLINE = {
    "commit": "0" * 40,
    "status": "complete",
    "gaps": [],
    "result": {
        "schemaVersion": 1,
        "command": "slice",
        "edges": [
            {
                "caller": {"symbol": "dispatch.Run", "file": "svc/dispatch/run.go"},
                "callee": {"symbol": "Engine.Claim", "file": TARGET},
            },
            {
                "caller": {"symbol": "Engine.Claim", "file": TARGET},
                "callee": {"symbol": "store.Save", "file": "svc/store/save.go"},
            },
            {
                "caller": {"symbol": "Engine.Claim", "file": TARGET},
                "callee": {"symbol": "slog.Info", "file": "log/slog/logger.go"},
            },
            {
                "caller": {"symbol": "Engine.Claim", "file": TARGET},
                "callee": {
                    "symbol": "metrics.claims.Inc",
                    "file": "svc/metrics/metrics.go",
                },
            },
            {
                "caller": {"symbol": "other.Far", "file": "svc/other/far.go"},
                "callee": {"symbol": "dispatch.Run", "file": "svc/dispatch/run.go"},
            },
        ],
    },
}


@pytest.fixture(autouse=True)
def online(monkeypatch):
    monkeypatch.delenv(workers_ai.OFFLINE_ENV, raising=False)


@pytest.fixture
def repo(tmp_path):
    files = {
        TARGET: ENGINE_GO,
        "svc/pkg/store.go": STORE_GO,
        "svc/pkg/engine_test.go": TEST_GO,
        "svc/ARCHITECTURE.md": ARCHITECTURE,
        "svc/INVARIANTS.yaml": INVARIANTS,
    }
    for path, text in files.items():
        (tmp_path / path).parent.mkdir(parents=True, exist_ok=True)
        (tmp_path / path).write_text(text)
    return tmp_path


def offline():
    return workers_ai.Client(offline=True)


def model(noise=(), fields=None):
    """A transport: clef-flash marks `noise` symbols, clairic returns `fields`."""
    calls = []

    def transport(url, headers, body, timeout):
        request = json.loads(body)
        calls.append((url.rsplit("/", 1)[1], request))
        if url.endswith("/clef-flash"):
            result = {q: q.split(": ", 1)[1] in noise for q in request["questions"]}
        else:
            result = fields
        return 200, json.dumps({"result": result}).encode()

    transport.calls = calls
    return transport


def symbols(entries):
    return [entry["symbol"] for entry in entries]


def test_callgraph_is_one_hop_with_the_denylist_when_offline():
    graph = preload_protocol.callgraph(MANDOLINE, TARGET, offline())
    assert graph["status"] == "complete" and graph["filter"] == "denylist"
    assert graph["callers"] == [
        {"symbol": "dispatch.Run", "file": "svc/dispatch/run.go", "via": "Engine.Claim"}
    ]
    assert symbols(graph["callees"]) == ["store.Save"]  # other.Far is two hops away
    assert graph["dropped"] == [
        {"symbol": "metrics.claims.Inc", "by": "denylist"},
        {"symbol": "slog.Info", "by": "denylist"},
    ]
    assert graph["model"] == {"label": "unavailable", "reason": "offline"}


def test_callgraph_uses_the_model_answer_when_it_is_available():
    # The model keeps slog.Info and drops store.Save: the denylist did not run.
    client = workers_ai.Client(transport=model(noise={"store.Save"}))
    graph = preload_protocol.callgraph(MANDOLINE, TARGET, client)
    assert graph["filter"] == "model" and graph["model"] == {"label": "ok"}
    assert symbols(graph["callees"]) == ["metrics.claims.Inc", "slog.Info"]
    assert graph["dropped"] == [{"symbol": "store.Save", "by": "model"}]


def test_callgraph_states_when_it_has_no_edges():
    absent = preload_protocol.callgraph(None, TARGET, offline())
    assert absent["status"] == "absent" and absent["callers"] == []
    failed = {
        "status": "timeout",
        "gaps": ["analysis exceeded the limit"],
        "result": None,
    }
    assert (
        preload_protocol.callgraph(failed, TARGET, offline())["status"] == "unavailable"
    )
    unknown = {"status": "complete", "result": {"schemaVersion": 1, "command": "slice"}}
    assert (
        preload_protocol.callgraph(unknown, TARGET, offline())["status"]
        == "unrecognized"
    )
    nested = {
        "functions": [{"name": "Engine.Claim", "file": TARGET, "callers": ["a.B"]}]
    }
    assert symbols(
        preload_protocol.callgraph(nested, TARGET, offline())["callers"]
    ) == ["a.B"]


def test_sentinel_inventory_covers_the_package(repo):
    files = preload_protocol.package_files(repo, TARGET)
    assert files == [
        "svc/pkg/engine.go",
        "svc/pkg/store.go",
    ]  # the test file is left out
    found = preload_protocol.sentinels(repo, files)
    assert [(e["name"], e["kind"], e["file"], e["line"]) for e in found["errors"]] == [
        ("ErrLeaseLost", "definition", TARGET, 3),
        ("ErrGone", "check", TARGET, 17),
        ("ErrGone", "definition", "svc/pkg/store.go", 3),
    ]
    assert [(e["line"], e["text"]) for e in found["nil_branches"]] == [
        (13, "if run == nil {")
    ]
    assert found["error_checks"] == 1
    assert [e["line"] for e in found["timeouts"]] == [22]
    assert [e["line"] for e in found["bounds"]] == [5, 24]
    assert found["truncated"] == []


def test_negative_control_sentinels_follow_the_code(repo):
    plain = "package pkg\n\nfunc Add(a, b int) int { return a + b }\n"
    (repo / TARGET).write_text(plain)
    (repo / "svc/pkg/store.go").unlink()
    found = preload_protocol.sentinels(
        repo, preload_protocol.package_files(repo, TARGET)
    )
    assert found == {
        "errors": [],
        "nil_branches": [],
        "timeouts": [],
        "bounds": [],
        "error_checks": 0,
        "truncated": [],
    }


def test_packs_match_by_marker_words_in_the_code(repo):
    assert preload_protocol.match_packs(repo, "bazel/tla/packs", ENGINE_GO) == {
        "packs": [],
        "packs_without_markers": [],
    }
    packs = repo / "bazel/tla/packs"
    packs.mkdir(parents=True)
    header = "---- MODULE x ----\n(* A pack. *)\n"
    marker = "\\* preflight-markers: "
    (packs / "Lease.tla").write_text(
        header + marker + "lease_lost, sync.mutex, fence\n"
    )
    (packs / "Queue.tla").write_text(header + marker + "outbox, journal, lease\n")
    (packs / "Timeout.tla").write_text(header + marker + "withtimeout\n")
    (packs / "Bare.tla").write_text(header)
    (packs / "Late.tla").write_text(header + "\n" * 40 + marker + "lease, mutex\n")
    (packs / "README.md").write_text("| `Bare.tla` | lease, mutex |\n")
    report = preload_protocol.preload(repo, TARGET, offline())
    assert report["packs"] == [
        {
            "pack": "bazel/tla/packs/Lease.tla",
            "markers": ["fence", "lease_lost", "sync.mutex"],
            # lease_lost matches ErrLeaseLost; fence does not occur.
            "matched": ["lease_lost", "sync.mutex"],
        },
        {
            "pack": "bazel/tla/packs/Timeout.tla",
            "markers": ["withtimeout"],
            "matched": ["withtimeout"],
        },
    ]
    # One common word of three is no match (Queue). A marker line after line
    # 40, or only in the README, declares nothing.
    assert report["packs_without_markers"] == [
        "bazel/tla/packs/Bare.tla",
        "bazel/tla/packs/Late.tla",
    ]


def test_documented_cases_offline_keep_the_deterministic_part(repo):
    documented = preload_protocol.documented(repo, TARGET, offline())
    assert [(s["kind"], s["path"]) for s in documented["sources"]] == [
        ("architecture", "svc/ARCHITECTURE.md"),
        ("invariants", "svc/INVARIANTS.yaml"),
    ]
    for source in documented["sources"]:
        assert source["model"] == {"label": "unavailable", "reason": "offline"}
        assert source["assumptions"] == [] and source["deferred"] == []
    assert [row["id"] for row in documented["open_rows"]] == ["S-2", "S-3"]
    assert [(e["line"], e["text"]) for e in documented["excerpts"]] == [
        (5, "We assume a single connector replica holds the lease at a time."),
        (8, "Clock skew between replicas is deferred to HOME-9."),
    ]


def test_documented_cases_from_clairic(repo):
    (repo / "svc/stpa").mkdir()
    (repo / "svc/stpa/logic.json").write_text('{"hazards": []}')
    fields = {"assumptions": ["one replica"], "deferred_cases": ["clock skew"]}
    transport = model(fields=fields)
    documented = preload_protocol.documented(
        repo, TARGET, workers_ai.Client(transport=transport)
    )
    assert [s["kind"] for s in documented["sources"]] == [
        "architecture",
        "invariants",
        "stpa_logic",
    ]
    for source in documented["sources"]:
        assert source["model"] == {"label": "ok"}
        assert (source["assumptions"], source["deferred"]) == (
            ["one replica"],
            ["clock skew"],
        )
    sent = [request for name, request in transport.calls if name == "clairic"]
    assert len(sent) == 3 and sent[0]["fields"] == ["assumptions", "deferred_cases"]
    assert (
        "deferred to HOME-9" in sent[0]["text"]
        and "claims one run" not in sent[0]["text"]
    )
    assert "S-3 (designed): A retry sends the same bytes." in sent[1]["text"]


def test_a_malformed_extract_is_unavailable(repo):
    client = workers_ai.Client(
        transport=model(fields={"assumptions": [1], "deferred_cases": []})
    )
    documented = preload_protocol.documented(repo, TARGET, client)
    assert documented["sources"][0]["model"]["label"] == "unavailable"
    assert documented["sources"][0]["model"]["reason"] == "malformed"
    assert (
        documented["sources"][0]["assumptions"] == []
        and client.status() == "unavailable"
    )


def test_cli_emits_versioned_json(repo, capsys):
    result = repo / "mandoline.json"
    result.write_text(json.dumps(MANDOLINE))
    code = preload_protocol.main(
        [
            "--repo-root",
            str(repo),
            "--target",
            TARGET,
            "--mandoline-json",
            str(result),
            "--offline",
        ]
    )
    report = json.loads(capsys.readouterr().out)
    assert code == 0 and report["version"] == 1 and report["target"] == TARGET
    assert report["model"] == "unavailable" and report["packs"] == []
    assert report["callgraph"]["filter"] == "denylist"
    assert "pass" not in json.dumps(report)
    assert (
        preload_protocol.main(["--repo-root", str(repo), "--target", "svc/none.go"])
        == 2
    )


def test_model_text_is_clipped(repo):
    fields = {"assumptions": ["a" * 1000] * 80, "deferred_cases": "d" * 1000}
    client = workers_ai.Client(transport=model(fields=fields))
    source = preload_protocol.documented(repo, TARGET, client)["sources"][0]
    assert len(source["assumptions"]) == 50 and len(source["assumptions"][0]) == 300
    assert source["deferred"] == ["d" * 300]


class Exploding(workers_ai.Client):
    def decide(self, state, questions):
        raise RuntimeError("boom")

    def extract(self, text, fields):
        raise RuntimeError("boom")


def test_a_model_exception_keeps_the_deterministic_report(repo):
    expected = preload_protocol.preload(repo, TARGET, offline(), mandoline=MANDOLINE)
    report = preload_protocol.preload(repo, TARGET, Exploding(), mandoline=MANDOLINE)
    assert report["sentinels"] == expected["sentinels"]
    assert report["callgraph"]["callees"] == expected["callgraph"]["callees"]
    assert report["callgraph"]["filter"] == "denylist"
    assert report["callgraph"]["model"]["reason"] == "error"
    assert report["documented"]["open_rows"] == expected["documented"]["open_rows"]
    assert [s["model"]["reason"] for s in report["documented"]["sources"]] == [
        "error",
        "error",
    ]
    assert report["model"] == "unavailable"


def test_an_absolute_target_is_counted_once(repo):
    relative = preload_protocol.preload(repo, TARGET, offline())
    absolute = preload_protocol.preload(repo, str(repo / TARGET), offline())
    assert absolute == relative


LEASE = "The lease has one holder. "  # 26 characters


@pytest.mark.parametrize(
    "text, line, begin",
    [
        # A paragraph that fits is whole, also with the phrase in its last line.
        (f"{LEASE * 4}\n{LEASE * 4}\nDeferred: clock skew.", 3, 0),
        # An indented list is one paragraph.
        ("  - a\n" * 12 + "  - deferred\n  - b", 13, 0),
        # The first phrase counts, and a line break can split it.
        (f"Clock skew is out\nof scope. {LEASE * 16}\nRetries are deferred.", 1, 0),
        # A long paragraph starts 160 characters before "deferred".
        (f"{LEASE * 8}\nClock skew is deferred.\n{LEASE * 16}", 2, 62),
        # At the end of a long paragraph, the excerpt is its last 400 characters.
        (f"{LEASE * 16}\nClock skew is deferred.", 2, -400),
    ],
)
def test_an_excerpt_shows_the_phrase_that_selected_it(repo, text, line, begin):
    (repo / "svc/ARCHITECTURE.md").write_text(f"# Svc\n\n{text}\n")
    (excerpt,) = preload_protocol.documented(repo, TARGET, offline())["excerpts"]
    assert excerpt["line"] == line + 2
    assert excerpt["text"] == " ".join(text.split())[begin:][:400]
