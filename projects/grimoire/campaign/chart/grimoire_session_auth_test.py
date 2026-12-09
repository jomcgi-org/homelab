"""Grimoire sign-in renews in place and a fetch never follows a login redirect.

The login policy is in the edge chart; the API checks the same issuer and
audience.
"""

import os
import subprocess
from pathlib import Path

import yaml

CHART = Path(__file__).resolve().parent
REPO = CHART.parents[3]
EDGE = REPO / "projects/home-cluster/platform/edge/chart"
ISSUER = "https://factory-auth.jomcgi.dev/application/o/grimoire/"


def grimoire_policy():
    command = [
        os.environ.get("HELM_BIN", "helm"),
        "template",
        "edge",
        str(EDGE),
        "--namespace",
        "edge",
    ]
    result = subprocess.run(
        command, capture_output=True, text=True, timeout=120, check=False
    )
    assert result.returncode == 0, result.stderr
    return next(
        doc
        for doc in yaml.safe_load_all(result.stdout)
        if doc
        and doc["kind"] == "SecurityPolicy"
        and doc["metadata"]["name"] == "grimoire-campaign"
    )


def test_oidc_refreshes_tokens_and_answers_fetches_with_401():
    spec = grimoire_policy()["spec"]
    oidc = spec["oidc"]
    # authentik issues a refresh token only for offline_access.
    assert oidc["scopes"] == ["email", "profile", "offline_access"]
    assert oidc["refreshToken"] is True
    # Only fetch/XHR (Sec-Fetch-Mode: cors) skips the login redirect; a page
    # navigation sends "navigate" and still reaches authentik.
    assert oidc["denyRedirect"] == {
        "headers": [{"name": "sec-fetch-mode", "type": "Exact", "value": "cors"}]
    }
    # Envoy writes renewed tokens into the request cookies, so the JWT check
    # keeps reading the same cookie.
    assert oidc["cookieNames"]["idToken"] == "grimoire-id-token"
    assert spec["jwt"]["providers"][0]["extractFrom"] == {
        "cookies": ["grimoire-id-token"]
    }


EDGE_PROXY_REF = [
    {"group": "", "kind": "Service", "name": "edge-proxy", "port": 443, "weight": 1}
]


def test_the_controller_discovers_nothing():
    # The controller has no internet egress, so every endpoint is listed, and
    # Envoy reaches the token endpoint in-cluster through edge-proxy.
    assert grimoire_policy()["spec"]["oidc"]["provider"] == {
        "issuer": ISSUER,
        "authorizationEndpoint": "https://factory-auth.jomcgi.dev/application/o/authorize/",
        "tokenEndpoint": "https://factory-auth.jomcgi.dev/application/o/token/",
        "endSessionEndpoint": ISSUER + "end-session/",
        "backendRefs": EDGE_PROXY_REF,
    }


def test_the_policy_and_the_api_trust_the_same_issuer_and_audience():
    spec = grimoire_policy()["spec"]
    values = yaml.safe_load((CHART / "values.yaml").read_text())["auth"]
    assert values["issuer"] == ISSUER
    assert spec["oidc"]["provider"]["issuer"] == values["issuer"]
    assert spec["oidc"]["clientID"] == values["clientID"]
    (provider,) = spec["jwt"]["providers"]
    assert provider["issuer"] == values["issuer"]
    assert provider["audiences"] == [values["clientID"]]
    assert provider["remoteJWKS"]["uri"] == values["jwksUri"]
    assert provider["remoteJWKS"]["backendRefs"] == EDGE_PROXY_REF
    assert values["jwksUri"] == ISSUER + "jwks/"
    assert values["origin"] == "https://factory-auth.jomcgi.dev"
