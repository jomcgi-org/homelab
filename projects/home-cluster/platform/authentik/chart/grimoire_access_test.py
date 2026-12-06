"""Only known people may sign in to Grimoire (HOME-1841).

Factory Authentik takes Discord sign-ups, so the grimoire application admits
members of the discord-<server-id> groups, operators, admins and accounts a
Grimoire enrollment flow created. Campaign creation stays open to all of them.
"""

from pathlib import Path
from textwrap import indent
from types import SimpleNamespace

import pytest
import yaml

BLUEPRINTS = Path(__file__).resolve().parent / "factory-blueprints"
DISCORD = "discord-1501965852042330302"


def entries(name):
    # BaseLoader keeps !Find and !KeyOf as plain lists and strings.
    return yaml.load((BLUEPRINTS / name).read_text(), Loader=yaml.BaseLoader)["entries"]


GRIMOIRE = entries("grimoire/grimoire-auth.yaml")


def access_expression():
    (policy,) = [
        entry
        for entry in GRIMOIRE
        if entry["model"] == "authentik_policies_expression.expressionpolicy"
        and entry.get("id") == "human-access"
    ]
    return policy["attrs"]["expression"]


def discord_groups():
    return {
        entry["identifiers"]["name"]
        for entry in entries("factory-auth.yaml")
        if entry["model"] == "authentik_core.group"
        and "discord_server_id" in entry["attrs"].get("attributes", {})
    }


def allowed(*, groups=(), path="users", active=True, kind="internal", email="a@b.c"):
    user = SimpleNamespace(is_active=active, type=kind, email=email, path=path)
    scope = {
        "request": SimpleNamespace(user=user),
        "ak_is_group_member": lambda member, name: member is user and name in groups,
    }
    exec("def evaluate():\n" + indent(access_expression(), "    "), scope)
    return scope["evaluate"]()


def test_the_application_has_exactly_one_binding_the_access_policy():
    bindings = [
        entry
        for entry in GRIMOIRE
        if entry["model"] == "authentik_policies.policybinding"
        and entry["identifiers"]["target"] == "application"
    ]
    # A second binding would admit on its own when the engine mode is "any".
    assert [entry["identifiers"]["policy"] for entry in bindings] == ["human-access"]
    assert all(entry["attrs"]["negate"] == "false" for entry in bindings)


@pytest.mark.parametrize(
    "groups", [(DISCORD,), ("authentik Admins",), ("factory-operators",)]
)
def test_known_groups_sign_in(groups):
    assert allowed(groups=groups) is True


def test_join_link_and_invitation_enrollees_sign_in():
    assert allowed(path="grimoire") is True
    # Both Grimoire enrollment flows write new users under that path.
    for name in (
        "grimoire/grimoire-auth.yaml",
        "grimoire/optional/grimoire-link-enrollment.yaml",
    ):
        (write,) = [
            entry["attrs"]
            for entry in entries(name)
            if entry["model"] == "authentik_stages_user_write.userwritestage"
        ]
        assert write["user_path_template"] == "grimoire", name


@pytest.mark.parametrize(
    "user",
    [
        # A Discord sign-up in none of the known servers, and the household.
        {"path": "factory/social"},
        {"groups": ("household",)},
        {"groups": ("discord-operators",)},
        # A Grimoire-path account that is disabled, a service or has no email.
        {"path": "grimoire", "active": False},
        {"path": "grimoire", "kind": "service_account"},
        {"path": "grimoire", "email": ""},
        {"groups": (DISCORD,), "active": False},
    ],
)
def test_everyone_else_is_refused(user):
    assert allowed(**user) is False


def test_the_discord_groups_are_the_synced_server_groups():
    expression = access_expression()
    named = {
        line.strip().strip('",')
        for line in expression.splitlines()
        if line.strip().startswith('"discord-')
    }
    assert named == discord_groups()
    assert len(named) == 4
