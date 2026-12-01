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
