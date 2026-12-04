import json
from pathlib import Path


def test_substrate_actor_panels():
    dashboard = Path(__file__).parent / "dashboards/factory-agents.json"
    panels = json.loads(dashboard.read_text())["panels"]
    row = next(
        i for i, panel in enumerate(panels) if panel["title"] == "Agent Substrate"
    )
    assert panels[row]["type"] == "row"
    targets = [target for panel in panels[row + 1 :] for target in panel["targets"]]
    for operation in ("create", "suspend", "restore", "error"):
        assert any(operation in target["expr"] for target in targets)
