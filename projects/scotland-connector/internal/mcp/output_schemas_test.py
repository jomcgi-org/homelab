import json

from generate_schemas import OUTPUT, generate
from jsonschema import Draft202012Validator


def test_schemas_match_openapi():
    assert json.loads(OUTPUT.read_text()) == generate()


def test_check_structured_content():
    schema = json.loads(OUTPUT.read_text())["check"]
    validator = Draft202012Validator(schema)
    validator.validate(
        {
            "data": {
                "items": [
                    {"activity": "walk", "date": "2026-10-20", "error": "Unknown walk"}
                ]
            },
            "meta": {
                "api_version": "v1",
                "generated_at": "2026-10-20T12:00:00Z",
                "as_of": "2026-10-20T12:00:00Z",
                "forecast_fetched_at": None,
                "data_version": "fixture",
                "method_url": "/v1/method",
                "sources": [],
            },
        }
    )


def test_aurora_structured_content_with_missing_weather_hours():
    at = "2026-12-01T23:00:00Z"
    schema = json.loads(OUTPUT.read_text())["aurora"]
    Draft202012Validator(schema).validate(
        {
            "data": {
                "at": at,
                "policy": "aurora-point-v1",
                "verdict": "unknown",
                "why": "Missing weather hours",
                "weather": {"issued_at": at, "collected_at": at, "hours": None},
                "evidence": {
                    source: {"status": "unknown", "why": "No supporting sample"}
                    for source in ("noaa", "weather", "terrain", "darkness")
                },
            },
            "meta": {
                "api_version": "v1",
                "generated_at": at,
                "as_of": at,
                "forecast_fetched_at": None,
                "data_version": "fixture",
                "method_url": "/v1/method",
                "sources": [],
            },
        }
    )


def test_plan_car_free_access():
    defs = json.loads(OUTPUT.read_text())["plan"]["$defs"]
    schema = defs["Walk"]["properties"]["access"]
    Draft202012Validator(schema).validate(
        {
            "from": "Bus Station",
            "from_lat": 57.48,
            "from_lon": -4.22,
            "from_point_km": 0.4,
            "leave": "07:00:00",
            "services": ["12"],
            "stop": "Road End",
            "arrive": "07:50:00",
            "depart_stop": "Road End",
            "depart": "19:00:00",
            "note": "first bus there and last bus back; timetable, not live",
        }
    )
