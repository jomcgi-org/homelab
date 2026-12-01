import json
from pathlib import Path
import runpy
import sys


def test_convert_settlement(monkeypatch, capsys):
    directory = Path(__file__).parent
    script = directory / "prepare_open_names.py"
    tile = directory / "testdata" / "synthetic-open-names.csv"
    monkeypatch.setattr(sys, "argv", [str(script), str(tile)])
    runpy.run_path(str(script), run_name="__main__")
    [place] = json.loads(capsys.readouterr().out)
    assert place["name"] == "Sample, settlement"
    assert abs(place["lat"] - 57.0801) < 0.0001
    assert abs(place["lon"] - (-3.6514)) < 0.0001
