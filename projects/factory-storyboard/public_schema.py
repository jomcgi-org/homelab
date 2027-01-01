"""Check each public object against its versioned schema.

A page shows an object only when schema/validate.ts accepts it, so this module
gives the same answer as that reader. Python and JavaScript differ in some
places. Each comment that starts with "Reader:" marks one, and check_cases.json
holds both sides to the same verdicts.
"""

from collections import Counter
from functools import cache
import json
from pathlib import Path
import re

_FILE = Path(__file__).parent / "schema" / "v1" / "snapshot.schema.json"
_EXPERIMENTS = _FILE.with_name("experiments.schema.json")
_HEADER = {"$schema", "$id", "title", "description", "oneOf", "definitions"}
_REF = "#/definitions/"
# The kinds of the documents that a cycle publishes.
_KINDS = {"manifest", "story", "goal", "issue", "session"}
# The keywords that the check reads, for each type.
_KEYWORDS = {
    "object": {
        "properties",
        "patternProperties",
        "propertyNames",
        "required",
        "additionalProperties",
    },
    "array": {"items", "uniqueItems"},
    "string": {"pattern"},
    "integer": {"minimum", "maximum"},
    "number": {"minimum", "maximum"},
}
# The patterns that the check permits. A pattern starts with ^ and ends with $,
# and it has no other $, no plain dot and no escape such as \d.
_PORTABLE = re.compile(r"\^(?:[^\\$.]|\\[.{}])*\$")
# It also has none of these forms, which Python and JavaScript read in two ways,
# or which only one of them has: a group other than (?:, a possessive repeat, an
# empty class, and a repeat with no lower bound. check-cases.test.mjs compiles
# each pattern of the schema as the reader does.
_NOT_PORTABLE = re.compile(r"\(\?(?!:)|[+*?}]\+|\[\^?\]|\{,")
_MAX_SAFE_INTEGER = 2**53 - 1


def _load(document, kinds=_KINDS):
    """Return the definitions of a schema that the check can read in full."""

    def refuse(reason):
        raise ValueError(reason)

    if unknown := document.keys() - _HEADER:
        refuse(f"unknown keywords {sorted(unknown)}")
    names = document["definitions"]

    def strings_only(schema):
        name = schema.get("$ref", "").removeprefix(_REF)
        return names.get(name, schema).get("type") == "string"

    def walk(schema):
        if not isinstance(schema, dict):
            refuse("a rule is not an object")
        keys = schema.keys() - {"description"}
        # The reader ignores each keyword beside $ref and oneOf, and each
        # keyword of another type. The check refuses them, so no rule is lost.
        if "$ref" in keys:
            known = {"$ref"}
            name = schema["$ref"].removeprefix(_REF)
            if schema["$ref"] != _REF + name or name not in names:
                refuse("a $ref names no definition")
        elif "oneOf" in keys:
            known = {"oneOf"}
        else:
            known = {"const", "enum"}
            if "type" in keys:
                if schema["type"] not in tuple(_KEYWORDS):
                    refuse(f"unknown type {schema['type']!r}")
                known |= {"type"} | _KEYWORDS[schema["type"]]
        if unknown := keys - known:
            refuse(f"unknown keywords {sorted(unknown)}")
        for value in [schema.get("const"), *schema.get("enum", [])]:
            # Reader: === compares two objects by identity, so none is equal.
            if isinstance(value, (dict, list)):
                refuse("const and enum need plain values")
        if "pattern" in keys:
            pattern = schema["pattern"]
            if not _PORTABLE.fullmatch(pattern) or _NOT_PORTABLE.search(pattern):
                refuse("a pattern can have another meaning in the reader")
            re.compile(pattern)
        if schema.get("uniqueItems") and not strings_only(schema.get("items", {})):
            # Reader: it compares the JSON text of two items.
            refuse("uniqueItems needs items that are strings")
        children = [*schema.get("oneOf", []), *schema.get("properties", {}).values()]
        for pattern, rule in schema.get("patternProperties", {}).items():
            walk({"type": "string", "pattern": pattern})
            children.append(rule)
        children += [schema[key] for key in ("items", "propertyNames") if key in keys]
        if not isinstance(schema.get("additionalProperties", True), bool):
            children.append(schema["additionalProperties"])
        for child in children:
            walk(child)

    for schema in names.values():
        walk(schema)
    if missing := kinds - names.keys():
        refuse(f"no definition of the kinds {sorted(missing)}")
    return names


@cache
def definitions():
    """Read the schema file. Each fault of the file raises the same message."""
    try:
        snapshot = _load(json.loads(_FILE.read_text()))
        experiments = _load(json.loads(_EXPERIMENTS.read_text()), {"experiments"})
        if snapshot.keys() & experiments.keys():
            raise ValueError("duplicate public schema definition")
        return {**snapshot, **experiments}
    except Exception as error:
        raise ValueError(
            f"the check cannot read the public schema: {type(error).__name__}: {error}"
        ) from error


@cache
def _pattern(source):
    # Reader: $ matches only at the end of a text. In Python, $ also matches
    # before a line break at the end, and \Z does not.
    return re.compile(source[:-1] + r"\Z")


def _equal(value, constant):
    # Reader: true is not 1. In Python, True == 1.
    return value == constant and isinstance(value, bool) == isinstance(constant, bool)


def _broken(schema, value, at):
    """Return the path of the first rule that the value breaks, or None."""
    if "$ref" in schema:
        name = schema["$ref"].removeprefix(_REF)
        return _broken(definitions()[name], value, _REF + name)
    if "oneOf" in schema:
        fits = [_broken(branch, value, at) is None for branch in schema["oneOf"]]
        return None if sum(fits) == 1 else f"{at}/oneOf"
    if "const" in schema and not _equal(value, schema["const"]):
        return f"{at}/const"
    if "enum" in schema and not any(_equal(value, item) for item in schema["enum"]):
        return f"{at}/enum"
    kind = schema.get("type")
    if kind == "object":
        if not isinstance(value, dict):
            return f"{at}/type"
        if any(name not in value for name in schema.get("required", [])):
            return f"{at}/required"
        named = schema.get("properties", {})
        others = schema.get("additionalProperties", True)
        for name, item in value.items():
            rule = None
            if "propertyNames" in schema:
                rule = _broken(schema["propertyNames"], name, f"{at}/propertyNames")
            if rule:
                return rule
            matched = name in named
            if matched and (
                rule := _broken(named[name], item, f"{at}/properties/{name}")
            ):
                return rule
            for pattern, child in schema.get("patternProperties", {}).items():
                if _pattern(pattern).search(name):
                    matched = True
                    if rule := _broken(child, item, f"{at}/patternProperties"):
                        return rule
            if not matched and others is False:
                return f"{at}/additionalProperties"
            if not matched and others is not True:
                if rule := _broken(others, item, f"{at}/additionalProperties"):
                    return rule
    elif kind == "array":
        if not isinstance(value, list):
            return f"{at}/type"
        for item in value if "items" in schema else []:
            if rule := _broken(schema["items"], item, f"{at}/items"):
                return rule
        if schema.get("uniqueItems") and len(set(value)) != len(value):
            return f"{at}/uniqueItems"
    elif kind == "string":
        if not isinstance(value, str):
            return f"{at}/type"
        if "pattern" in schema and not _pattern(schema["pattern"]).search(value):
            return f"{at}/pattern"
    elif kind in ("integer", "number"):
        # Each number is a float here, so a bool is not one. NaN cannot occur.
        if not isinstance(value, float) or abs(value) == float("inf"):
            return f"{at}/type"
        # Reader: 1.0 is an integer, and 2 ** 53 is not a safe one.
        if kind == "integer" and not (
            value.is_integer() and abs(value) <= _MAX_SAFE_INTEGER
        ):
            return f"{at}/type"
        if value < schema.get("minimum", value):
            return f"{at}/minimum"
        if value > schema.get("maximum", value):
            return f"{at}/maximum"
    return None


def _constant(name):
    # Reader: JSON.parse refuses NaN, Infinity and -Infinity.
    raise ValueError("not a JSON number")


def broken_rule(kind, body):
    """Return the path in the schema of the first rule that the bytes of an
    object break, or None. The path holds names of the schema only."""
    whole = _REF + kind
    schema = definitions()[kind]
    try:
        # Reader: each number of JavaScript is a double, also a long integer.
        value = json.loads(
            body.decode(), parse_int=float, parse_float=float, parse_constant=_constant
        )
        return _broken(schema, value, whole)
    except (ValueError, RecursionError):
        # Not UTF-8, not JSON, or nested too deep to check.
        return whole


def refuse_misfits(bodies):
    """Raise when one of the (kind, body) pairs does not fit the schema.

    The message names kinds, counts and one path in the schema. It holds no
    part of an object.
    """
    found = [(kind, broken_rule(kind, body)) for kind, body in bodies]
    misfits = [(kind, rule) for kind, rule in found if rule]
    if misfits:
        counts = Counter(kind for kind, _ in misfits)
        kinds = ", ".join(f"{kind} {count}" for kind, count in counts.items())
        raise ValueError(
            f"{len(misfits)} of {len(found)} objects do not fit the public schema "
            f"({kinds}), first rule {misfits[0][1]}: this cycle publishes nothing"
        )
