"""Unit tests for campaign services whose hub route tests arrive with the router.

The two behaviour tests are copied from hub-final ``initiative_test.py`` and
``voices_test.py``. The remaining tests in those files drive the campaign
router, which this package does not contain yet.
"""

import importlib
from uuid import uuid4

import pytest

from grimoire.initiative import InitiativeSetRequest
from grimoire.voices import speaker_ref


def test_request_model_normalises_labels():
    parsed = InitiativeSetRequest(entries=[{"label": "  Orc  ", "initiative": 2}])
    assert parsed.entries[0].label == "Orc"


def test_speaker_refs_are_canonical_and_campaign_scoped():
    campaign, other, npc = str(uuid4()), str(uuid4()), str(uuid4())
    ref = speaker_ref(campaign, npc)
    assert ref.startswith("ref:") and len(ref) == 24
    assert speaker_ref(campaign.upper(), npc.upper()) == ref
    assert speaker_ref(other, npc) != ref
    assert speaker_ref(campaign, "narrator") == "narrator"
    assert speaker_ref(campaign, "Free label") == "Free label"


@pytest.mark.parametrize(
    "module",
    [
        "character_facts",
        "handouts",
        "play_embeddings",
        "session_events",
        "sheets",
    ],
)
def test_service_imports_without_hub_packages(module):
    importlib.import_module(f"grimoire.{module}")


def test_handout_bucket_defaults_without_the_worker_module(monkeypatch):
    from grimoire.handouts import handout_bucket

    monkeypatch.delenv("GRIMOIRE_S3_BUCKET", raising=False)
    assert handout_bucket() == "grimoire"
    monkeypatch.setenv("GRIMOIRE_S3_BUCKET", "other")
    assert handout_bucket() == "other"
