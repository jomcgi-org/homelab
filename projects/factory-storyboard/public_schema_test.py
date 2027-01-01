"""The check of the publisher against jsonschema and the reader of the pages."""

from copy import deepcopy
import json
from pathlib import Path

import pytest
from jsonschema import Draft7Validator

import public_schema

ROOT = Path(__file__).parent
EXPERIMENTS = json.loads((ROOT / "schema/v1/experiments.schema.json").read_text())
SCHEMA = json.loads((ROOT / "schema/v1/snapshot.schema.json").read_text())
CASES = json.loads((ROOT / "check_cases.json").read_text())
FIXTURES = sorted((ROOT / "fixtures").rglob("*.json"))
VALUES = (None, True, False, 0, 1, -1, 1.5, "", "x", [], {}, [None])
# The mutations on which jsonschema accepts a value that the reader refuses.
# In Python, $ matches before a line break at the end of a text. And jsonschema
# takes an integer that JavaScript cannot hold.
LINE_BREAK = "a line break at the end"
LARGE = "an integer over the safe range"


def kind_of(document):
    return document.get("kind", "manifest")


def nodes(value, path=()):
    """Yield the path of each value in a document."""
    yield path
    if isinstance(value, (dict, list)):
        entries = value.items() if isinstance(value, dict) else enumerate(value)
        for key, item in entries:
            yield from nodes(item, (*path, key))


def at(document, path):
    for key in path:
        document = document[key]
    return document


def mutations(document):
    """Yield (name, changed document) for each change of one place."""

    def replaced(path, value):
        changed = deepcopy(document)
        if not path:
            return value
        at(changed, path[:-1])[path[-1]] = value
        return changed

    for path in nodes(document):
        value = at(document, path)
        for other in VALUES:
            yield f"{path} is {other!r}", replaced(path, deepcopy(other))
        if isinstance(value, dict):
            yield f"{path} has a new field", replaced(path, {**value, "newField": 1})
            for key in value:
                rest = {name: value[name] for name in value if name != key}
                yield f"{path} has no {key}", replaced(path, rest)
                # The names of some objects have a pattern too.
                yield LINE_BREAK, replaced(path, {**rest, key + "\n": value[key]})
        elif isinstance(value, list) and value:
            yield f"{path} has an item twice", replaced(path, [*value, value[0]])
        elif isinstance(value, str):
            yield LINE_BREAK, replaced(path, value + "\n")
            for other in ("!" + value, value + "!", value + "0", value.swapcase()):
                yield f"{path} is {other!r}", replaced(path, other)
        elif isinstance(value, int) and not isinstance(value, bool):
            yield LARGE, replaced(path, 2**53)


def fits(kind, document):
    return public_schema.broken_rule(kind, json.dumps(document).encode()) is None


@pytest.mark.parametrize("path", FIXTURES, ids=lambda path: path.stem[:12])
def test_each_fixture_fits(path):
    body = path.read_bytes()
    assert public_schema.broken_rule(kind_of(json.loads(body)), body) is None


def test_the_check_agrees_with_jsonschema_on_each_mutation():
    differences = set()
    refused = 0
    for path in FIXTURES:
        document = json.loads(path.read_text())
        kind = kind_of(document)
        schema = EXPERIMENTS if kind == "experiments" else SCHEMA
        other = Draft7Validator({"$ref": f"#/definitions/{kind}", **schema})
        for name, changed in mutations(document):
            ours, theirs = fits(kind, changed), other.is_valid(changed)
            refused += not ours
            if ours != theirs:
                # The check follows the reader, which refuses these two.
                assert name in (LINE_BREAK, LARGE) and not ours, (path.name, name)
                differences.add(name)
    assert differences == {LINE_BREAK, LARGE}
    assert refused > 1000


@pytest.mark.parametrize("case", CASES, ids=lambda case: case["name"])
def test_the_check_gives_the_verdict_of_the_reader(case):
    """check-cases.test.mjs holds the reader to the same cases."""
    rule = public_schema.broken_rule(case["kind"], case["json"].encode())
    assert (rule is None) is case["fits"]


@pytest.mark.parametrize(
    "body",
    [b"\xff", b"", b"{", b"[" * 100_000, b"\xef\xbb\xbf{}"],
    ids=["not UTF-8", "empty", "not complete", "very deep", "byte order mark"],
)
def test_a_body_that_is_no_json_document_does_not_fit(body):
    assert public_schema.broken_rule("story", body) == "#/definitions/story"


def test_the_message_counts_the_kinds_and_holds_no_value():
    good = ("id", b'"reading-list"')
    bad = [("id", b'"Private Words"'), ("date", b'"yesterday"'), ("id", b'"X"')]
    with pytest.raises(ValueError) as error:
        public_schema.refuse_misfits([good, *bad])
    assert str(error.value) == (
        "3 of 4 objects do not fit the public schema (id 2, date 1), first rule "
        "#/definitions/id/pattern: this cycle publishes nothing"
    )
    public_schema.refuse_misfits([good])


def load(monkeypatch, path, text):
    """Read a schema file with this text, as the start of a cycle does."""
    path = path / "schema.json"
    if text is not None:
        path.write_text(text)
    monkeypatch.setattr(public_schema, "_FILE", path)
    return public_schema.definitions.__wrapped__()


def test_the_check_reads_the_whole_schema():
    assert public_schema.definitions() == {
        **SCHEMA["definitions"],
        **EXPERIMENTS["definitions"],
    }


@pytest.mark.parametrize(
    "rule",
    [
        {"type": "string", "maxLength": 3},
        {"type": "string", "minimum": 3},
        {"type": "object", "items": {}},
        {"type": "object", "properties": {"a": {"type": "string", "format": "uri"}}},
        {"type": "object", "additionalProperties": {"not": {}}},
        {"type": "array", "items": {"minItems": 1}},
        {"type": "array", "items": {"type": "number"}, "uniqueItems": True},
        {"type": "array", "uniqueItems": True},
        {"type": "boolean"},
        {"type": ["string", "null"]},
        {"oneOf": [{"if": {}}]},
        {"oneOf": [{}], "type": "string"},
        {"$ref": "#/definitions/id", "type": "string"},
        {"$ref": "#/definitions/unknown"},
        {"$ref": "other.json"},
        {"enum": [["a"]]},
        {"const": {}},
        {"type": "string", "pattern": "a$"},
        {"type": "string", "pattern": "^a"},
        {"type": "string", "pattern": r"^\d$"},
        {"type": "string", "pattern": "^a.$"},
        True,
    ],
    ids=json.dumps,
)
def test_a_rule_that_the_check_does_not_know_stops_it(monkeypatch, tmp_path, rule):
    names = {**SCHEMA["definitions"], "text": rule}
    with pytest.raises(ValueError, match="cannot read the public schema"):
        load(monkeypatch, tmp_path, json.dumps({**SCHEMA, "definitions": names}))


def test_an_unknown_keyword_at_the_top_stops_the_check(monkeypatch, tmp_path):
    with pytest.raises(ValueError, match="cannot read the public schema"):
        load(monkeypatch, tmp_path, json.dumps({**SCHEMA, "allOf": []}))


@pytest.mark.parametrize(
    "pattern",
    [
        "^[]a[b]$",
        "^[^]a[b]$",
        "^a++$",
        "^a*+$",
        "^a{1,2}+$",
        "^a{,3}$",
        "^(?>a)$",
        "^(?P<n>a)$",
        "^(?#c)a$",
        "^(?x: a )$",
        "^(?a:a)$",
        "^(?=a)*a$",
        "^(a)?(?(1)b|a)$",
    ],
)
def test_a_pattern_that_only_python_reads_this_way_stops_the_check(
    monkeypatch, tmp_path, pattern
):
    rule = {"type": "string", "pattern": pattern}
    names = {**SCHEMA["definitions"], "text": rule}
    with pytest.raises(
        ValueError, match="public schema: .*pattern can have another meaning"
    ):
        load(monkeypatch, tmp_path, json.dumps({**SCHEMA, "definitions": names}))


@pytest.mark.parametrize(
    "text",
    [
        None,
        "{",
        "[]",
        "{}",
        '{"definitions": {"text": {"type": "string", "pattern": "^(a$"}}}',
    ],
    ids=["absent", "no JSON", "a list", "no definitions", "a broken pattern"],
)
def test_each_fault_of_the_schema_file_gives_one_message(monkeypatch, tmp_path, text):
    with pytest.raises(ValueError, match="^the check cannot read the public schema: "):
        load(monkeypatch, tmp_path, text)


KINDS = ["goal", "issue", "manifest", "session", "story"]


@pytest.mark.parametrize("missing", [KINDS, *([kind] for kind in KINDS)], ids=str)
def test_a_schema_file_without_a_kind_stops_the_check(monkeypatch, tmp_path, missing):
    names = {
        name: rule
        for name, rule in SCHEMA["definitions"].items()
        if name not in missing and missing != KINDS
    }
    with pytest.raises(ValueError) as error:
        load(monkeypatch, tmp_path, json.dumps({**SCHEMA, "definitions": names}))
    assert str(error.value) == (
        "the check cannot read the public schema: ValueError: "
        f"no definition of the kinds {missing}"
    )
