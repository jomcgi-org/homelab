"""Check factory metric references in Grafana resources and Prometheus rules."""

import ast
import json
import re
from pathlib import Path

PROJECTS = Path("projects")
PLATFORM = PROJECTS / "home-cluster/platform"
METRIC = r"factory_[\w:]+"
GO_NAME = re.compile(r'(\w+Opts)\s*\{\s*Name:\s*(?:(\w+)\s*\+\s*)?"(\w+)"')


def defined_metrics():
    names = set()
    for path in PROJECTS.rglob("*.go"):
        if path.name.endswith("_test.go"):
            continue
        source = path.read_text()
        prefixes = dict(re.findall(r'const (\w+) = "(factory_\w+)"', source))
        for kind, prefix, literal in GO_NAME.findall(source):
            name = prefixes.get(prefix, "") + literal
            names.add(name)
            if kind == "HistogramOpts":
                names.update(name + suffix for suffix in ("_bucket", "_count", "_sum"))
    # The factory broker passes its Prefix to both shared tokenbroker constructors.
    broker = (PROJECTS / "factory/broker/metrics/metrics.go").read_text()
    prefix = re.search(r'const Prefix = "(\w+)"', broker)[1]
    shared = (PROJECTS / "shared/go/tokenbroker/metrics/metrics.go").read_text()
    for suffix in re.findall(
        r'(?:Name:|prometheus.NewDesc\()\s*prefix\s*\+\s*"(_\w+)"', shared
    ):
        names.add(prefix + suffix)
    for path in PROJECTS.rglob("*.py"):
        source = path.read_text()
        if "factory_" not in source or "HELP =" not in source:
            continue
        for node in ast.parse(source).body:
            if isinstance(node, ast.Assign) and any(
                isinstance(target, ast.Name) and target.id == "HELP"
                for target in node.targets
            ):
                prefix = "factory_health_" if "factory_health_{name}" in source else ""
                names.update(prefix + key for key in ast.literal_eval(node.value))
    return names


def generator_files(text):
    """configMapGenerator name -> files entries. CI runs this file with a
    plain python3 that has no YAML module, so read the simple block list."""
    generators, name, in_files = {}, None, False
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if not line.startswith(" "):
            # "" marks the generator section before its first item.
            name = "" if line.startswith("configMapGenerator:") else None
            in_files = False
            continue
        if name is None:
            continue
        if match := re.fullmatch(r"- name:\s*(\S+)", stripped):
            name, in_files = match[1], False
            generators.setdefault(name, [])
        elif stripped == "files:":
            in_files = bool(name)
        elif in_files and (match := re.fullmatch(r"- (\S+)", stripped)):
            generators[name].append(match[1])
        else:
            in_files = False
    return generators


def test_dashboard_metrics():
    resources = PLATFORM / "grafana/resources"
    directory = PLATFORM / "prometheus/resources"
    config = (directory / "kustomization.yaml").read_text()
    generators = generator_files(config)
    if "prometheus-rules" in generators:
        entries = generators["prometheus-rules"]
    else:
        # Older deployments bundle rules.yml with the server configuration.
        entries = [
            entry
            for entry in generators["prometheus-config"]
            if entry.split("=", 1)[0] == "rules.yml"
        ]
    rules = [directory / entry.split("=", 1)[-1] for entry in entries]
    components = re.search(r"^components:\s*\n((?:  - [^\n]+\n?)+)", config, re.M)
    if components:
        for item in components[1].splitlines():
            component = directory / item.strip().removeprefix("- ")
            files = generator_files((component / "kustomization.yaml").read_text())
            rules.extend(
                component / entry.split("=", 1)[-1]
                for entry in files.get("prometheus-rules", [])
            )
    assert rules, "No Prometheus rule files configured"
    defined = defined_metrics()
    for path in rules:
        defined.update(re.findall(r"^\s*- record:\s*(\S+)", path.read_text(), re.M))
    errors = []
    for path in [
        *resources.glob("dashboards/*.json"),
        *resources.glob("runbooks/*.json"),
        *rules,
    ]:
        # Ignore wildcard prefixes used in dashboard descriptions.
        used = set(re.findall(r"\b(" + METRIC + r")\b(?!\*)", path.read_text()))
        for name in sorted(used - defined):
            errors.append(f"{path}: {name}")
    assert not errors, "\n" + "\n".join(errors)


def test_codex_refresh_panel():
    dashboard = PLATFORM / "grafana/resources/dashboards/factory-delivery.json"
    panels = json.loads(dashboard.read_text())["panels"]
    panel = next(panel for panel in panels if panel["title"] == "Codex usage refreshes")
    names = set(re.findall(METRIC, panel["targets"][0]["expr"]))
    assert names == {"factory_broker_codex_usage_refresh_total"}, names


if __name__ == "__main__":
    test_dashboard_metrics()
    test_codex_refresh_panel()
