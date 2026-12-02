"""Derive councils.json from OS Boundary-Line.

Run by hand when Boundary-Line changes Scottish council areas. Needs
pyogrio, shapely and pyproj:

    curl -sL -o bdline.zip 'https://api.os.uk/downloads/v1/products/BoundaryLine/downloads?area=GB&format=GML&subformat=3&redirect'
    md5sum bdline.zip  # compare with the md5 that the downloads API lists
    unzip bdline.zip Data/INSPIRE_AdministrativeUnit.gml
    python3 prepare_councils.py Data/INSPIRE_AdministrativeUnit.gml 2026-10 <md5> > councils.json

The script keeps the 32 Scottish council areas (GSS S12), simplifies them as
one coverage so shared borders stay shared, drops island parts under
MIN_PART_M2 and writes WGS84 coordinates in units of 1e-4 degrees.
"""

import json
import sys

import shapely
from pyogrio.raw import read
from pyproj import Transformer

TOLERANCE_M = 200
MIN_PART_M2 = 200_000
SCALE = 10_000


def main(path, version, md5):
    _, _, geoms, fields = read(
        path,
        columns=["nationalCode", "text"],
        where="nationalCode LIKE 'S12%'",
    )
    codes, names = fields
    if len(codes) != 32:
        sys.exit(f"expected 32 Scottish council areas, got {len(codes)}")
    shapes = shapely.coverage_simplify(
        [shapely.from_wkb(g) for g in geoms], TOLERANCE_M
    )
    to_wgs84 = Transformer.from_crs(27700, 4326, always_xy=True)

    def ring(r):
        flat = []
        for x, y in r.coords[:-1]:
            lon, lat = to_wgs84.transform(x, y)
            flat += [round(lon * SCALE), round(lat * SCALE)]
        return flat

    councils = []
    for code, name, shape in sorted(zip(codes, names, shapes)):
        polygons = [
            [ring(p.exterior)] + [ring(i) for i in p.interiors]
            for p in shapely.get_parts(shape)
            if p.area >= MIN_PART_M2
        ]
        councils.append({"code": code, "name": name, "polygons": polygons})
    out = {
        "source": (
            f"Derived from OS Boundary-Line {version} Scottish council areas."
            " Contains OS data © Crown copyright and database right 2026."
            " Open Government Licence v3.0"
            " (https://www.nationalarchives.gov.uk/doc/open-government-licence/version/3/)."
        ),
        "download": {
            "url": "https://api.os.uk/downloads/v1/products/BoundaryLine/downloads?area=GB&format=GML&subformat=3&redirect",
            "md5": md5,
        },
        "tolerance_m": TOLERANCE_M,
        "min_part_m2": MIN_PART_M2,
        "scale": SCALE,
        "councils": councils,
    }
    json.dump(out, sys.stdout, ensure_ascii=False, separators=(",", ":"))
    sys.stdout.write("\n")


if __name__ == "__main__":
    main(*sys.argv[1:])
