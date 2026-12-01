#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"
python3 prepare_open_names.py testdata/synthetic-open-names.csv | python3 -c '
import json
import sys

[place] = json.load(sys.stdin)
assert place["name"] == "Sample, settlement", place
# BNG 300000 E, 800000 N. Allow for differences between PROJ datum grids.
assert abs(place["lat"] - 57.0801) < 0.0001, place
assert abs(place["lon"] - (-3.6514)) < 0.0001, place
'
