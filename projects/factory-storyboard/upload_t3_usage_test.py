from contextlib import contextmanager
import copy
from datetime import date
import json
from pathlib import Path
import threading

import pytest
import yaml

import t3_usage_ingest
import t3_usage_source
import upload_t3_usage as upload


@pytest.fixture(autouse=True)
def fixed_today(monkeypatch):
    monkeypatch.setattr(upload, "today", lambda: date(2026, 12, 26))


def usage(day, model, totals, sessions=1, **changes):
    names = (
        "uncachedInputTokens",
        "cachedInputTokens",
        "cacheCreationTokens",
        "outputTokens",
        "reasoningTokens",
    )
    return {
        "day": day,
        "provider": "private-provider",
        "model": model,
        "sourcePath": "/private/path",
        "totals": dict(zip(names, totals)),
        "costUsd": 1.5,
        "records": 9,
        "sessions": sessions,
        **changes,
    }


def summary(*buckets, **changes):
    return {
        "readAt": "2026-12-24T20:04:49.551Z",
        "timeZone": "private-zone",
        "sinceDay": "2026-11-25",
        "untilDay": "2026-12-24",
        "buckets": list(buckets),
        "sources": [
            {
                "fingerprint": {
                    "hostId": "private-host",
                    "resolvedHomePath": "/private/path",
                    "volumeId": "private-volume",
                }
            }
        ],
        **changes,
    }


def cache(*summaries, version=6):
    return {
        "version": 1,
        "contractVersion": version,
        "entries": [{"key": "private-key", "summary": item} for item in summaries],
    }


CACHE = cache(
    summary(
        usage("2026-12-16", "claude-opus-5-6", (5, 900, 95, 50, 0), sessions=2),
        usage("2026-12-16", "gpt-6.3-astra", (100, 300, 0, 40, 30)),
        # Two providers can have the same model on one day.
        usage("2026-12-16", "claude-opus-5-6", (10, 0, 0, 1, 1), sessions=1),
        usage("2026-12-15", "a private title", (1, 2, 3, 4, 0)),
        usage("2026-12-15", "private/model-1", (1, 2, 3, 4, 0)),
        # The story does not count this day, so it stays here.
        usage("2026-12-14", "claude-opus-5-6", (1, 2, 3, 4, 0)),
    )
)


def test_the_upload_has_sums_by_day_and_model_only():
    document = upload.payload(CACHE)
    assert document == {
        "version": 1,
        "updatedAt": "2026-12-24T20:04:49Z",
        "buckets": [
            {
                "day": "2026-12-15",
                "model": "Not recorded",
                "input_tokens": 12,
                "cached_input_tokens": 4,
                "output_tokens": 8,
                "sessions": 2,
            },
            {
                "day": "2026-12-16",
                "model": "claude-opus-5-6",
                "input_tokens": 1010,
                "cached_input_tokens": 900,
                "output_tokens": 51,
                "sessions": 3,
            },
            {
                "day": "2026-12-16",
                "model": "gpt-6.3-astra",
                "input_tokens": 400,
                "cached_input_tokens": 300,
                # The 30 reasoning tokens are a part of the 40.
                "output_tokens": 40,
                "sessions": 1,
            },
        ],
    }
    assert "private" not in json.dumps(document)


def test_the_newest_whole_summary_counts_once():
    def of(model, **changes):
        return summary(usage("2026-12-16", model, (1, 0, 0, 1, 0)), **changes)

    later = "2026-12-25T20:00:00Z"
    chosen = upload.payload(
        cache(
            of("gpt-6-luna", readAt="2026-12-23T20:00:00.000Z"),
            of("gpt-6.3-astra", sinceDay="2026-12-15"),
            # A later read of fewer days or of fewer models drops usage.
            of("gpt-6.2-sol", readAt=later, sinceDay="2026-12-16"),
            of("gpt-6.2-sol", readAt=later, untilDay="2026-12-23"),
            of("gpt-6.2-sol", readAt=later, modelFilter={"include": []}),
        )
    )
    assert [bucket["model"] for bucket in chosen["buckets"]] == ["gpt-6.3-astra"]


@pytest.mark.parametrize(
    "broken, reason",
    [
        (cache(), "no saved summary"),
        (cache(summary(sinceDay="2026-12-16")), "choose a longer period"),
        # The last day is before the start, or before the first day.
        (cache(summary(untilDay="2026-12-14")), "no saved summary"),
        (cache(summary(untilDay="2026-11-01")), "no saved summary"),
        (cache(summary(untilDay="private")), "another form"),
        (cache(summary(untilDay=None)), "another form"),
        (cache(summary(sinceDay="private")), "another form"),
        (cache(summary()), "no usage from 2026-12-15 on"),
        (cache(summary(usage("2026-12-14", "m", (1, 1, 1, 1, 1)))), "no usage from"),
        (cache(summary(), version=7), "another usage contract"),
        ({}, "another form"),
        ([], "another form"),
        (cache(summary(readAt="private")), "another form"),
        (cache(summary({"day": "private"})), "another form"),
        (cache(summary(usage("private", "m", (1, 1, 1, 1, 1)))), "not valid"),
        (cache(summary(usage("2026-12-16", "m", (-9, 1, 1, 1, 1)))), "not valid"),
        (cache(summary(usage("2026-12-16", "m", ("private", 1, 1, 1, 1)))), "form"),
    ],
)
def test_a_cache_of_another_form_sends_nothing(broken, reason):
    with pytest.raises(upload.UploadError, match=reason) as error:
        upload.payload(broken)
    assert "private" not in str(error.value)


def test_an_empty_upload_needs_its_own_option(tmp_path, capsys):
    path = tmp_path / "cache.json"
    path.write_text(json.dumps(cache(summary())))
    with pytest.raises(SystemExit, match="use --allow-empty"):
        upload.main(["--input", str(path), "--dry-run"])
    upload.main(["--input", str(path), "--dry-run", "--allow-empty"])
    assert json.loads(capsys.readouterr().out)["buckets"] == []
    # The option does not admit a summary of another period.
    path.write_text(json.dumps(cache(summary(untilDay="2026-12-14"))))
    with pytest.raises(SystemExit, match="no saved summary"):
        upload.main(["--input", str(path), "--allow-empty"])


def test_an_older_nonempty_cache_is_refused_unless_allowed(tmp_path, capsys):
    stale = cache(
        summary(
            usage("2026-12-16", "claude-opus-5-6", (5, 900, 95, 50, 0)),
            untilDay="2026-12-16",
            readAt="2026-12-16T20:00:00Z",
        )
    )
    path = tmp_path / "stale.json"
    path.write_text(json.dumps(stale))
    with pytest.raises(SystemExit, match="use --allow-stale|pass --allow-stale"):
        upload.main(["--input", str(path), "--dry-run"])
    # A historical range opened today is also stale relative to readAt.
    narrow = cache(
        summary(
            usage("2026-12-16", "claude-opus-5-6", (5, 900, 95, 50, 0)),
            untilDay="2026-12-16",
            readAt="2026-12-26T10:00:00Z",
        )
    )
    with pytest.raises(upload.UploadError, match="stale"):
        upload.payload(narrow, current_day=date(2026, 12, 17))
    upload.main(["--input", str(path), "--dry-run", "--allow-stale"])
    assert len(json.loads(capsys.readouterr().out)["buckets"]) == 1


def test_the_first_day_is_the_one_of_the_chart():
    values = yaml.safe_load((Path(__file__).parent / "chart/values.yaml").read_text())
    assert values["t3Usage"]["since"] == upload.SINCE


@pytest.fixture
def saved(tmp_path):
    path = tmp_path / "cache.json"
    path.write_text(json.dumps(CACHE))
    return str(path)


def test_a_dry_run_prints_the_upload_and_calls_no_program(saved, monkeypatch, capsys):
    monkeypatch.setattr(
        upload.subprocess, "Popen", lambda *a, **k: pytest.fail("a call of a program")
    )
    upload.main(["--input", saved, "--dry-run"])
    printed = capsys.readouterr()
    assert json.loads(printed.out) == upload.payload(CACHE)
    assert "private" not in printed.out + printed.err


def test_a_missing_cache_is_an_error_without_a_path(capsys):
    with pytest.raises(SystemExit) as error:
        upload.main(["--input", "/private/path"])
    assert str(error.value) == "error: cannot read the T3 cache (FileNotFoundError)"


class Store:
    def __init__(self):
        self.data = {}

    def put_object(self, Bucket, Key, Body, ContentType):
        self.data[Bucket, Key] = Body


@contextmanager
def ingest_pod(store):
    with t3_usage_ingest.server(store, "private", 0) as server:
        thread = threading.Thread(
            target=server.serve_forever, args=(0.02,), daemon=True
        )
        thread.start()
        try:
            yield server.server_address[1]
        finally:
            server.shutdown()
            thread.join()


@pytest.fixture
def kubectl(tmp_path, monkeypatch):
    """Put a kubectl on PATH that notes its call and its end."""
    calls = tmp_path / "calls"

    def write(first_line):
        program = tmp_path / "bin/kubectl"
        program.parent.mkdir()
        program.write_text(
            "#!/bin/bash\n"
            f"trap 'echo ended >>{calls}; exit 0' TERM\n"
            f'echo "$KUBECONFIG $*" >>{calls}\n'
            f"echo '{first_line}'\n"
            "while true; do sleep 0.05; done\n"
        )
        program.chmod(0o755)
        monkeypatch.setenv("PATH", f"{program.parent}:{upload.os.environ['PATH']}")
        return calls

    monkeypatch.setenv("HOME", "/home/person")
    monkeypatch.delenv("KUBECONFIG", raising=False)
    return write


FORWARD = (
    "-n factory port-forward --address 127.0.0.1 pod/storyboard-usage-ingest-0 :8788"
)


@pytest.mark.parametrize("config", [None, "/other/config"])
def test_an_upload_goes_through_the_port_forward(saved, kubectl, monkeypatch, config):
    if config:
        monkeypatch.setenv("KUBECONFIG", config)
    store = Store()
    with ingest_pod(store) as port:
        calls = kubectl(f"Forwarding from 127.0.0.1:{port} -> 8788")
        upload.main(["--input", saved])
    ((place, body),) = store.data.items()
    assert place == ("private", "t3-usage.json")
    assert t3_usage_source.parse(body) == upload.payload(CACHE)
    used = config or "/home/person/.kube/factory-sessions.yaml"
    assert calls.read_text().splitlines() == [f"{used} {FORWARD}", "ended"]


def test_a_refused_upload_fails_and_ends_the_port_forward(saved, kubectl, monkeypatch):
    with ingest_pod(Store()) as port:
        calls = kubectl(f"Forwarding from 127.0.0.1:{port} -> 8788")
        document = copy.deepcopy(upload.payload(CACHE))
        document["version"] = 2
        monkeypatch.setattr(upload, "payload", lambda *_: document)
        with pytest.raises(SystemExit, match="refused the usage with HTTP 400"):
            upload.main(["--input", saved])
    assert calls.read_text().splitlines()[-1] == "ended"


def test_a_port_forward_that_does_not_start_is_an_error(saved, kubectl):
    kubectl("error: pods not found")
    with pytest.raises(SystemExit, match="did not forward a port"):
        upload.main(["--input", saved])


def test_a_port_forward_that_says_nothing_has_a_time_limit(
    saved, kubectl, monkeypatch, tmp_path
):
    kubectl("x")
    # The program gives no line at all.
    program = tmp_path / "bin/kubectl"
    program.write_text("#!/bin/bash\nexec sleep 60\n")
    monkeypatch.setattr(upload, "START_SECONDS", 0.2)
    with pytest.raises(SystemExit, match="did not forward a port"):
        upload.main(["--input", saved])
