"""Generate the standalone MCP output schemas from the REST success responses."""

import json
from pathlib import Path

HERE = Path(__file__).parent
SPEC = HERE.parent / "httpapi" / "openapi.json"
OUTPUT = HERE / "output_schemas.json"


def output_schema(operation, components):
    definitions = {}

    def localize(node):
        if isinstance(node, list):
            return [localize(item) for item in node]
        if not isinstance(node, dict):
            return node
        result = {key: localize(value) for key, value in node.items()}
        if "$ref" in node:
            name = component_name(node["$ref"])
            result["$ref"] = f"#/$defs/{name}"
            if name not in definitions:
                definitions[name] = {}
                definitions[name] = localize(components[name])
        return result

    response = operation["responses"]["200"]["content"]["application/json"]["schema"]
    if set(response) != {"$ref"}:
        raise ValueError("Expected a component reference for the success response")
    ref = response["$ref"]
    root = localize(components[component_name(ref)])
    return {**root, "$defs": definitions}


def component_name(ref):
    prefix = "#/components/schemas/"
    if not ref.startswith(prefix):
        raise ValueError(f"Unsupported schema reference {ref}")
    return ref[len(prefix) :]


def generate():
    spec = json.loads(SPEC.read_text())
    schemas = {}
    for name in ("light", "aurora", "plan", "check"):
        path = spec["paths"][f"/v1/{name}"]
        operation = path["post" if name == "check" else "get"]
        schemas[name] = output_schema(operation, spec["components"]["schemas"])
    return schemas


if __name__ == "__main__":
    OUTPUT.write_text(json.dumps(generate(), indent=2, ensure_ascii=False) + "\n")
