"""Convert extracted OS Open Names CSV tiles to a Stars settlement lookup.

Install pyproj and run python3 prepare_open_names.py DATA/*.csv > places.json.
Supply the Scottish tiles needed for the refresh, excluding the header file.
The output retains populated places and uses their British National Grid points.
"""

import argparse
import csv
import json
import sys

from pyproj import Transformer


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tiles", nargs="+")
    args = parser.parse_args()
    transform = Transformer.from_crs(27700, 4326, always_xy=True)
    places = []
    for tile in args.tiles:
        with open(tile, encoding="utf-8-sig", newline="") as stream:
            for row in csv.reader(stream):
                if row[6] != "populatedPlace":
                    continue
                name = row[2].strip()
                if not name:
                    raise ValueError(f"Missing settlement name in {tile}")
                lon, lat = transform.transform(
                    float(row[8]), float(row[9]), errcheck=True
                )
                places.append(
                    {"name": name, "lat": round(lat, 6), "lon": round(lon, 6)}
                )
    if not places:
        parser.error("input contains no populated places")
    json.dump(places, sys.stdout, ensure_ascii=False, allow_nan=False)
    print()


if __name__ == "__main__":
    main()
