import io
import json
import sys

from projects.factory.reviewer.metrics import read_bursts


def test_baselines_stay_out_of_observed_intervals(monkeypatch, capsys):
    def response(operation, first, last):
        metric = {"operation": operation} if operation else {}
        series = {"metric": metric, "values": [[10, str(first)], [20, str(last)]]}
        return io.StringIO(json.dumps({"data": {"result": [series]}}))

    responses = iter([response(None, 1, 1), response("pull", 400, 401)])
    monkeypatch.setattr(read_bursts, "urlopen", lambda url, timeout: next(responses))
    monkeypatch.setattr(
        sys, "argv", ["report", "http://localhost", read_bursts.utc(20)]
    )
    read_bursts.main()
    baselines, intervals = capsys.readouterr().out.split("start_utc end_utc")
    assert "mint 1 unknown_before_first_scrape" in baselines
    assert "pull 400 unknown_before_first_scrape" in baselines
    assert intervals.splitlines()[1:] == [
        f"{read_bursts.utc(10)} {read_bursts.utc(20)} pull 1 observed_interval"
    ]
