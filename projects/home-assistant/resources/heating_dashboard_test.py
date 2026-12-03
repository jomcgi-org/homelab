from pathlib import Path

import yaml


def test_each_heating_dial_has_a_fault_row():
    dashboard = yaml.safe_load(
        Path(__file__).with_name("heating-dashboard.yaml").read_text()
    )
    cards = [
        card
        for section in dashboard["views"][0]["sections"]
        for card in section["cards"]
    ]
    expected = sorted(
        "sensor." + card["entity"].removeprefix("climate.") + "_fault_status"
        for card in cards
        if card["type"] == "thermostat"
    )
    [faults] = [
        card for card in cards if card.get("card", {}).get("title") == "Valve faults"
    ]
    assert faults["type"] == "entity-filter"
    assert faults["conditions"] == [
        {"condition": "state", "state_not": ["none", "unknown", "unavailable"]}
    ]
    assert sorted(row["entity"] for row in faults["entities"]) == expected
