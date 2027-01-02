# invariant: PLAT-2
"""Every application signs in; no edge route forwards the edge access token.

The kube API route validates its bearer token. The GitHub webhook route is
the approved exception: signed POSTs from GitHub's hook ranges only."""

from copy import deepcopy
import os
from pathlib import Path
import subprocess

import pytest
import yaml

# The Discord servers with an artifact folder (values.yaml artifacts.servers).
SERVERS = [
    "185442367703220224",
    "1290668195249917964",
    "1501965852042330302",
    "1512814732392927463",
    "1579434484175208529",
]


@pytest.fixture(scope="module")
def docs():
    return render_edge()


def render_edge(*args):
    result = subprocess.run(
        [
            os.environ["HELM_BIN"],
            "template",
            "edge",
            str(Path(__file__).parent),
            "--namespace",
            "edge",
            *args,
        ],
        capture_output=True,
        text=True,
        check=True,
    )
    return {
        (d["kind"], d["metadata"]["name"]): d
        for d in yaml.safe_load_all(result.stdout)
        if d
    }


INTERNAL_OIDC_BACKEND = [
    {"group": "", "kind": "Service", "name": "edge-proxy", "port": 443, "weight": 1}
]


def assert_gateway_route_namespaces(listeners):
    assert [listener["name"] for listener in listeners] == ["http", "auth-internal"]
    http, auth_internal = listeners
    namespaces = http["allowedRoutes"]["namespaces"]
    assert namespaces["from"] == "Selector"
    [requirement] = namespaces["selector"]["matchExpressions"]
    assert requirement["key"] == "kubernetes.io/metadata.name"
    assert requirement["operator"] == "In"
    assert set(requirement["values"]) == {
        "edge",
        "argocd",
        "factory",
        "grafana",
        "factory-landing",
        "grimoire",
    }
    assert auth_internal["hostname"] == "factory-auth.jomcgi.dev"
    assert auth_internal["allowedRoutes"] == {
        "kinds": [{"group": "gateway.networking.k8s.io", "kind": "HTTPRoute"}],
        "namespaces": {"from": "Same"},
    }


def test_gateway_route_namespaces(docs):
    assert_gateway_route_namespaces(docs["Gateway", "edge"]["spec"]["listeners"])


def test_extra_route_namespace_fails(docs):
    listeners = deepcopy(docs["Gateway", "edge"]["spec"]["listeners"])
    selector = listeners[0]["allowedRoutes"]["namespaces"]["selector"]
    selector["matchExpressions"][0]["values"].append("unassigned")
    with pytest.raises(AssertionError):
        assert_gateway_route_namespaces(listeners)


def test_argo_cd_never_removes_the_gateway_sign_in(docs):
    """Without it, a route with no policy of its own answers without a sign-in."""
    metadata = docs["SecurityPolicy", "edge-authentik-oidc"]["metadata"]
    assert metadata["annotations"] == {
        "argocd.argoproj.io/sync-options": "Prune=false,Delete=false"
    }


def test_edge_guards(docs):
    policy = docs["SecurityPolicy", "edge-authentik-oidc"]["spec"]
    assert policy["targetRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "Gateway",
            "name": "edge",
        }
    ]
    assert policy["oidc"]["clientID"] == "factory-edge"
    assert policy["oidc"]["clientSecret"] == {"name": "edge-oidc-client"}
    assert policy["oidc"]["provider"] == {
        "issuer": "https://factory-auth.jomcgi.dev/application/o/factory-edge/",
        "authorizationEndpoint": "https://factory-auth.jomcgi.dev/application/o/authorize/",
        "tokenEndpoint": "https://factory-auth.jomcgi.dev/application/o/token/",
        "endSessionEndpoint": "https://factory-auth.jomcgi.dev/application/o/factory-edge/end-session/",
        "backendRefs": INTERNAL_OIDC_BACKEND,
    }
    assert policy["oidc"]["scopes"] == ["openid", "email", "profile"]
    assert policy["oidc"]["redirectURL"] == "https://%REQ(:authority)%/oauth2/callback"
    assert policy["oidc"]["logoutPath"] == "/oauth2/logout"
    assert policy["oidc"]["cookieConfig"] == {"sameSite": "Lax"}
    assert policy["oidc"]["refreshToken"] is False
    assert not policy["oidc"].get("forwardAccessToken", False)
    assert "forwardIDToken" not in policy["oidc"]
    assert policy["oidc"].get("disableTokenEncryption", False) is False
    cookie = policy["oidc"]["cookieNames"]["idToken"]
    issuer = policy["oidc"]["provider"]["issuer"]
    assert policy["jwt"]["providers"] == [
        {
            "name": "authentik",
            "issuer": issuer,
            "audiences": [policy["oidc"]["clientID"]],
            "remoteJWKS": {
                "uri": issuer + "jwks/",
                "cacheDuration": "300s",
                "backendRefs": INTERNAL_OIDC_BACKEND,
            },
            "claimToHeaders": [{"claim": "sub", "header": "X-Runbook-User"}],
            "extractFrom": {"cookies": [cookie]},
        }
    ]
    assert policy["authorization"] == {
        "defaultAction": "Deny",
        "rules": [
            {
                "name": "deny-t3-fallback",
                "action": "Deny",
                "principal": {
                    "headers": [{"name": ":authority", "values": ["t3.jomcgi.dev"]}]
                },
            },
            {
                "name": "allow-operators",
                "action": "Allow",
                "principal": {
                    "jwt": {
                        "provider": "authentik",
                        "claims": [
                            {
                                "name": "groups",
                                "valueType": "StringArray",
                                "values": ["authentik Admins", "factory-operators"],
                            }
                        ],
                    }
                },
            },
        ],
    }
    route_path = Path(
        os.environ.get(
            "RUNBOOKS_ROUTE",
            Path(__file__).resolve().parents[2]
            / "grafana/resources/runbooks-route.yaml",
        )
    )
    route = yaml.safe_load(route_path.read_text())
    assert route["metadata"]["namespace"] == "grafana"
    assert route["spec"]["hostnames"] == ["factory-runbooks.jomcgi.dev"]
    # HOME-338 criterion 1: the runbook site refuses anyone without an
    # `authentik Admins` sign-in. The route attaches to the edge Gateway, so the
    # Gateway policy above (default Deny, allow only that group) covers it.
    # A route-level SecurityPolicy would replace that policy, and none targets
    # this route. Edge admission lets only the edge namespace create one.
    assert route["spec"]["parentRefs"] == [
        {**policy["targetRefs"][0], "namespace": "edge"}
    ]
    assert policy["targetRefs"] == [
        {"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "edge"}
    ]
    assert policy["oidc"]["provider"]["issuer"].startswith(
        "https://factory-auth.jomcgi.dev/"
    )
    runbook_auth = policy["authorization"]
    assert runbook_auth["defaultAction"] == "Deny"
    assert [
        (rule["action"], claim["name"], claim["values"])
        for rule in runbook_auth["rules"]
        for claim in rule["principal"].get("jwt", {}).get("claims", [])
    ] == [("Allow", "groups", ["authentik Admins", "factory-operators"])]
    for (kind, _), doc in docs.items():
        if kind == "SecurityPolicy":
            assert all(
                ref.get("name") != route["metadata"]["name"]
                or ref.get("kind") != "HTTPRoute"
                for ref in doc["spec"].get("targetRefs", [])
            )
    sentinel = docs["HTTPRoute", "oidc-sentinel"]["spec"]
    assert sentinel["hostnames"] == ["factory.jomcgi.dev"]
    assert sentinel["rules"][0]["matches"][0]["path"]["value"] == "/oauth2-sentinel"
    assert (
        docs["HTTPRouteFilter", "oidc-sentinel"]["spec"]["directResponse"]["statusCode"]
        == 404
    )
    route = docs["HTTPRoute", "authentik"]["spec"]
    assert route["hostnames"] == ["factory-auth.jomcgi.dev"]
    assert (
        route["rules"][0]["filters"][0]["extensionRef"]["name"] == "authentik-forbidden"
    )
    assert (
        docs["HTTPRouteFilter", "authentik-forbidden"]["spec"]["directResponse"][
            "statusCode"
        ]
        == 403
    )


def test_authentik_publishes_only_the_sign_in_api(docs):
    def prefixes(*paths):
        return [{"path": {"type": "PathPrefix", "value": path}} for path in paths]

    # The third rule is the page in test_bosun_completion_page.
    blocked, public, _ = docs["HTTPRoute", "authentik"]["spec"]["rules"]
    # The public rule ends with "/", so only this rule closes the rest of the
    # API. A method or a header in one of its matches would open that path.
    assert blocked["matches"] == prefixes(
        "/if/admin",
        "/if/user",
        "/api/v3",
        "/if/flow/initial-setup",
        "/api/v3/flows/executor/initial-setup",
        # A user's email is their Grimoire subject (HOME-1841): the settings
        # flow, which can write it, is not public.
        "/if/flow/default-user-settings-flow",
        "/api/v3/flows/executor/default-user-settings-flow",
    )
    assert public["matches"] == prefixes(
        "/api/v3/flows/executor",
        "/api/v3/root/config",
        "/api/v3/core/brands/current",
        "/",
    )
    # Authentik trusts X-Forwarded-For. Cloudflare sets CF-Connecting-IP, and
    # its value replaces what a client on the internet sent.
    assert public["filters"] == [
        {
            "type": "RequestHeaderModifier",
            "requestHeaderModifier": {
                "set": [
                    {"name": "X-Forwarded-Proto", "value": "https"},
                    {"name": "X-Forwarded-For", "value": "%REQ(CF-Connecting-IP)%"},
                ]
            },
        }
    ]


def test_bosun_completion_page(docs):
    rules = docs["HTTPRoute", "authentik"]["spec"]["rules"]
    match = {"path": {"type": "Exact", "value": "/bosun/application-complete"}}
    (rule,) = [r for r in rules if match in r["matches"]]
    ref = rule["filters"][0]["extensionRef"]
    response = docs[ref["kind"], ref["name"]]["spec"]["directResponse"]
    assert response["statusCode"] == 200
    assert "Bosun sign-up complete" in response["body"]["inline"]


def test_no_edge_route_forwards_the_access_token(docs):
    policies = {
        name: doc for (kind, name), doc in docs.items() if kind == "SecurityPolicy"
    }
    # Additional overrides could bypass sign-in or send a foreign bearer to
    # ArgoCD, Grafana, itsaplan or the landing page.
    assert set(policies) == {
        "edge-authentik-oidc",
        "authentik-no-gateway-oidc",
        "t3-authentik-oidc",
        "home-assistant-authentik-oidc",
        "home-manager-authentik-oidc",
        "home-manager-cal-no-gateway-oidc",
        "artifact-admins",
        *(f"artifact-server-{server}" for server in SERVERS),
        "artifact-lib-no-gateway-oidc",
        "artifact-share-no-gateway-oidc",
        "gallery-index",
        "gallery-admins",
        *(f"gallery-server-{server}" for server in SERVERS),
        "hindsight-index",
        "hindsight-admins",
        *(f"hindsight-server-{server}" for server in SERVERS),
        "kube-api-authentik-jwt",
        "github-hooks-public",
        # The Grimoire login and its anonymous join landing
        # (projects/grimoire/campaign/chart/grimoire_browser_lane_test.py).
        "grimoire-campaign",
        "grimoire-campaign-invitation-public",
        "roam-admins",
        "session-mesh-own-oidc",
    }
    assert {p["metadata"]["namespace"] for p in policies.values()} == {"edge"}
    for name, policy in policies.items():
        oidc = policy["spec"].get("oidc") or {}
        assert not oidc.get("forwardAccessToken"), name
    assert policies["authentik-no-gateway-oidc"]["spec"] == {
        "targetRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "name": "authentik",
            }
        ],
        "authorization": {"defaultAction": "Allow"},
    }
    assert ("HTTPRoute", "kagent") not in docs
    assert ("ReferenceGrant", "edge-kagent-ui") not in docs


def test_home_assistant_admits_admins_and_household_on_the_entire_host(docs):
    route = docs["HTTPRoute", "home-assistant"]["spec"]
    assert route["hostnames"] == ["ha.jomcgi.dev"]
    ((backend,),) = [rule["backendRefs"] for rule in route["rules"]]
    assert backend == {
        "group": "",
        "kind": "Service",
        "name": "home-assistant",
        "namespace": "home-assistant",
        "port": 8123,
        "weight": 1,
    }
    policy = docs["SecurityPolicy", "home-assistant-authentik-oidc"]["spec"]
    gateway = docs["SecurityPolicy", "edge-authentik-oidc"]["spec"]
    assert policy["targetRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "HTTPRoute",
            "name": "home-assistant",
        }
    ]
    assert policy["oidc"] == gateway["oidc"]
    assert policy["authorization"]["defaultAction"] == "Deny"
    admins, household = policy["authorization"]["rules"]
    assert admins["principal"]["jwt"]["claims"] == [
        {"name": "groups", "valueType": "StringArray", "values": ["authentik Admins"]}
    ]
    assert household["action"] == "Allow"
    assert household["principal"]["jwt"]["claims"] == [
        {"name": "groups", "valueType": "StringArray", "values": ["household"]}
    ]


def test_household_is_admitted_on_household_routes_only(docs):
    allowed = {"home-assistant-authentik-oidc", "home-manager-authentik-oidc"}
    for (kind, name), doc in docs.items():
        if kind == "SecurityPolicy" and name not in allowed:
            assert "household" not in str(doc.get("spec", {}))


def test_artifacts_are_sandboxed_and_each_server_folder_admits_its_group(docs):
    route = docs["HTTPRoute", "artifact"]["spec"]
    assert route["hostnames"] == ["artifact.jomcgi.dev"]
    rules = {rule["name"]: rule for rule in route["rules"]}
    assert list(rules) == [f"server-{s}" for s in SERVERS] + ["admins"]
    for name, rule in rules.items():
        prefix = "/" if name == "admins" else "/" + name.removeprefix("server-") + "/"
        assert rule["matches"] == [{"path": {"type": "PathPrefix", "value": prefix}}]
        assert rule["backendRefs"] == [
            {
                "group": "",
                "kind": "Service",
                "name": "garage-web",
                "namespace": "garage",
                "port": 3902,
                "weight": 1,
            }
        ]
        assert rule["filters"] == rules["admins"]["filters"]
    filters = {f["type"]: f for f in rules["admins"]["filters"]}
    assert filters["URLRewrite"]["urlRewrite"] == {
        "hostname": "bosun-artifacts.web.garage.internal"
    }
    assert filters["RequestHeaderModifier"]["requestHeaderModifier"] == {
        "remove": ["Cookie", "Authorization"]
    }
    response = filters["ResponseHeaderModifier"]["responseHeaderModifier"]
    headers = {h["name"]: h["value"] for h in response["set"]}
    csp = dict(
        (d.split()[0], d.split()[1:])
        for d in headers.pop("Content-Security-Policy").split("; ")
    )
    assert csp["sandbox"] == ["allow-scripts", "allow-popups"]
    assert csp["default-src"] == ["'none'"]
    assert csp["connect-src"] == ["'none'"]
    assert csp["form-action"] == ["'none'"]
    assert csp["base-uri"] == ["'none'"]
    # Only script-src, style-src and font-src name a network source: the
    # libraries path on this host, nothing else.
    lib = "https://artifact.jomcgi.dev/_lib/"
    assert csp.pop("script-src") == ["'unsafe-inline'", "'unsafe-eval'", lib]
    assert csp.pop("style-src") == ["'unsafe-inline'", lib]
    assert csp.pop("font-src") == ["data:", lib]
    for values in csp.values():
        for v in values:
            assert v in {
                "allow-scripts",
                "allow-popups",
                "'none'",
                "'unsafe-inline'",
                "data:",
                "blob:",
            }, v
    assert headers == {
        "X-Content-Type-Options": "nosniff",
        "Referrer-Policy": "no-referrer",
        "Cross-Origin-Resource-Policy": "same-origin",
    }
    assert response["remove"] == ["Set-Cookie", "Access-Control-Allow-Origin"]

    # One policy per rule. Each merges into the gateway policy, so it keeps
    # that sign-in and session, and replaces only the authorization.
    gateway = docs["SecurityPolicy", "edge-authentik-oidc"]["spec"]
    admins = {
        "name": "groups",
        "valueType": "StringArray",
        "values": ["authentik Admins"],
    }
    for rule in rules:
        server = rule.removeprefix("server-")
        name = "artifact-admins" if rule == "admins" else f"artifact-server-{server}"
        policy = docs["SecurityPolicy", name]["spec"]
        assert policy["targetRefs"] == [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "name": "artifact",
                "sectionName": rule,
            }
        ]
        assert policy["mergeType"] == "JSONMerge"
        assert "oidc" not in policy
        assert policy["jwt"] == gateway["jwt"]
        assert policy["authorization"]["defaultAction"] == "Deny"
        allowed = [
            (r["action"], r["principal"]["jwt"]["claims"])
            for r in policy["authorization"]["rules"]
        ]
        expected = [("Allow", [admins])]
        if rule != "admins":
            expected.append(("Allow", [{**admins, "values": [f"discord-{server}"]}]))
        assert allowed == expected
    # A server group is admitted on its own folder/prefix only.
    for (kind, name), doc in docs.items():
        if kind == "SecurityPolicy":
            for server in SERVERS:
                if f"discord-{server}" in str(doc["spec"]):
                    assert name in {
                        f"artifact-server-{server}",
                        f"hindsight-server-{server}",
                        "hindsight-index",
                        f"gallery-server-{server}",
                        "gallery-index",
                    }
    egress = docs["CiliumNetworkPolicy", "proxy"]["spec"]["egress"]
    garage = [
        r
        for r in egress
        if any(
            e.get("matchLabels", {}).get("k8s:io.kubernetes.pod.namespace") == "garage"
            for e in r.get("toEndpoints", [])
        )
    ]
    assert garage == [
        {
            "toEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "garage",
                        "app.kubernetes.io/name": "garage",
                    }
                }
            ],
            "toPorts": [
                {
                    "ports": [
                        {"port": "3902", "protocol": "TCP"},
                        {"port": "3900", "protocol": "TCP"},
                    ]
                }
            ],
        }
    ]


def test_artifact_libraries_are_public_read_only_and_from_their_own_bucket(docs):
    route = docs["HTTPRoute", "artifact-lib"]["spec"]
    assert route["hostnames"] == ["artifact.jomcgi.dev"]
    (rule,) = route["rules"]
    assert rule["matches"] == [
        {"path": {"type": "PathPrefix", "value": "/_lib/"}, "method": "GET"}
    ]
    filters = {f["type"]: f for f in rule["filters"]}
    # The libraries bucket, never the artifacts bucket.
    assert filters["URLRewrite"]["urlRewrite"] == {
        "hostname": "bosun-libs.web.garage.internal",
        "path": {"type": "ReplacePrefixMatch", "replacePrefixMatch": "/"},
    }
    assert filters["RequestHeaderModifier"]["requestHeaderModifier"] == {
        "remove": ["Cookie", "Authorization"]
    }
    response = filters["ResponseHeaderModifier"]["responseHeaderModifier"]
    headers = {h["name"]: h["value"] for h in response["set"]}
    artifact = docs["HTTPRoute", "artifact"]["spec"]["rules"][0]["filters"]
    (artifact_headers,) = [
        f["responseHeaderModifier"]["set"]
        for f in artifact
        if f["type"] == "ResponseHeaderModifier"
    ]
    # The self-test page gets the artifact pages' sandbox.
    assert (
        headers["Content-Security-Policy"]
        == {h["name"]: h["value"] for h in artifact_headers}["Content-Security-Policy"]
    )
    assert headers["Cross-Origin-Resource-Policy"] == "cross-origin"
    assert headers["Access-Control-Allow-Origin"] == "*"
    assert response["remove"] == ["Set-Cookie"]
    # Only this route skips sign-in, and only by name.
    policy = docs["SecurityPolicy", "artifact-lib-no-gateway-oidc"]["spec"]
    assert policy == {
        "targetRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "name": "artifact-lib",
            }
        ],
        "authorization": {"defaultAction": "Allow"},
    }


def test_prefix_rewrites_have_exactly_one_path_prefix_match(docs):
    # Gateway API CEL rule: a rule whose URLRewrite uses replacePrefixMatch
    # must have exactly one match, and it must be a PathPrefix. The API
    # server refuses the whole route otherwise, and Argo stops syncing edge.
    for (kind, name), doc in docs.items():
        if kind != "HTTPRoute":
            continue
        for rule in doc["spec"].get("rules", []):
            rewrites = [
                f["urlRewrite"].get("path", {})
                for f in rule.get("filters", [])
                if f["type"] == "URLRewrite"
            ]
            if any(p.get("type") == "ReplacePrefixMatch" for p in rewrites):
                matches = rule.get("matches", [])
                assert len(matches) == 1, name
                assert matches[0]["path"]["type"] == "PathPrefix", name


def test_share_links_reach_only_the_artifact_bucket_with_host_kept(docs):
    route = docs["HTTPRoute", "artifact-share"]["spec"]
    assert route["hostnames"] == ["artifact.jomcgi.dev"]
    # One rule per method: the API server admits replacePrefixMatch only
    # with exactly one PathPrefix match in its rule.
    get, head = route["rules"]
    assert get["matches"] == [
        {"path": {"type": "PathPrefix", "value": "/s"}, "method": "GET"}
    ]
    assert head["matches"] == [
        {"path": {"type": "PathPrefix", "value": "/s"}, "method": "HEAD"}
    ]
    assert (
        get["filters"] == head["filters"] and get["backendRefs"] == head["backendRefs"]
    )
    rule = get
    filters = {f["type"]: f for f in rule["filters"]}
    # Only the path prefix changes; Host stays artifact.jomcgi.dev, which
    # the presigned signature covers (discord/artifacts/share.go).
    assert filters["URLRewrite"]["urlRewrite"] == {
        "path": {
            "type": "ReplacePrefixMatch",
            "replacePrefixMatch": "/bosun-artifacts",
        }
    }
    assert filters["RequestHeaderModifier"]["requestHeaderModifier"] == {
        "remove": ["Cookie", "Authorization"]
    }
    response = filters["ResponseHeaderModifier"]["responseHeaderModifier"]
    headers = {h["name"]: h["value"] for h in response["set"]}
    artifact = {
        f["type"]: f
        for f in docs["HTTPRoute", "artifact"]["spec"]["rules"][0]["filters"]
    }
    sandbox = {
        h["name"]: h["value"]
        for h in artifact["ResponseHeaderModifier"]["responseHeaderModifier"]["set"]
    }
    assert headers == {
        **sandbox,
        "X-Robots-Tag": "noindex, nofollow",
        "Cache-Control": "private, no-store",
    }
    assert response["remove"] == ["Set-Cookie", "Access-Control-Allow-Origin"]
    assert rule["backendRefs"] == [
        {
            "group": "",
            "kind": "Service",
            "name": "garage",
            "namespace": "garage",
            "port": 3900,
            "weight": 1,
        }
    ]
    # No sign-in: the signature is the credential, and Garage checks it.
    assert docs["SecurityPolicy", "artifact-share-no-gateway-oidc"]["spec"] == {
        "targetRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "name": "artifact-share",
            }
        ],
        "authorization": {"defaultAction": "Allow"},
    }


def test_t3_requires_admin_group_on_the_entire_host(docs):
    route = docs["HTTPRoute", "t3"]["spec"]
    assert route["hostnames"] == ["t3.jomcgi.dev"]
    assert route["rules"] == [
        {
            "matches": [{"path": {"type": "PathPrefix", "value": "/"}}],
            "timeouts": {"request": "0s", "backendRequest": "0s"},
            "backendRefs": [
                {
                    "group": "",
                    "kind": "Service",
                    "name": "t3-relay",
                    "namespace": "t3",
                    "port": 8080,
                    "weight": 1,
                }
            ],
        }
    ]
    policy = docs["SecurityPolicy", "t3-authentik-oidc"]["spec"]
    gateway = docs["SecurityPolicy", "edge-authentik-oidc"]["spec"]
    assert policy["targetRefs"] == [
        {"group": "gateway.networking.k8s.io", "kind": "HTTPRoute", "name": "t3"}
    ]
    assert policy["oidc"] == gateway["oidc"]
    assert policy["jwt"] == gateway["jwt"]
    assert policy["authorization"]["defaultAction"] == "Deny"
    (rule,) = policy["authorization"]["rules"]
    assert rule["action"] == "Allow"
    assert rule["principal"]["jwt"]["claims"] == [
        {"name": "groups", "valueType": "StringArray", "values": ["authentik Admins"]}
    ]


def test_kube_api_requires_an_authentik_token_from_a_kube_group(docs):
    issuer = "https://factory-auth.jomcgi.dev/application/o/factory-kubectl/"
    policy = docs["SecurityPolicy", "kube-api-authentik-jwt"]
    assert policy["metadata"]["namespace"] == "edge"
    assert policy["spec"] == {
        "targetRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "name": "kube-api",
            }
        ],
        "jwt": {
            "providers": [
                {
                    "name": "authentik",
                    "issuer": issuer,
                    "audiences": ["factory-kubectl"],
                    "remoteJWKS": {
                        "uri": issuer + "jwks/",
                        "cacheDuration": "300s",
                        "backendRefs": INTERNAL_OIDC_BACKEND,
                    },
                }
            ]
        },
        "authorization": {
            "defaultAction": "Deny",
            "rules": [
                {
                    "name": "kube-groups",
                    "action": "Allow",
                    "principal": {
                        "jwt": {
                            "provider": "authentik",
                            "claims": [
                                {
                                    "name": "groups",
                                    "valueType": "StringArray",
                                    "values": [
                                        "authentik Admins",
                                        "factory-operators",
                                        "factory-kube-viewers",
                                        "factory-kube-sessions",
                                    ],
                                }
                            ],
                        }
                    },
                }
            ],
        },
    }
    route = docs["HTTPRoute", "kube-api"]
    assert route["metadata"]["namespace"] == "edge"
    assert route["spec"]["hostnames"] == ["factory-kube.jomcgi.dev"]
    (rule,) = route["spec"]["rules"]
    assert "filters" not in rule
    assert rule["backendRefs"] == [
        {
            "group": "",
            "kind": "Service",
            "name": "kubernetes",
            "namespace": "default",
            "port": 443,
            "weight": 1,
        }
    ]
    grant = docs["ReferenceGrant", "edge-kube-api"]
    assert grant["metadata"]["namespace"] == "default"
    assert grant["spec"]["from"] == [
        {"group": "gateway.networking.k8s.io", "kind": "HTTPRoute", "namespace": "edge"}
    ]
    assert grant["spec"]["to"] == [
        {"group": "", "kind": "Service", "name": "kubernetes"}
    ]
    tls = docs["BackendTLSPolicy", "edge-kube-api"]
    assert tls["metadata"]["namespace"] == "default"
    assert tls["spec"]["validation"] == {
        "caCertificateRefs": [
            {"group": "", "kind": "ConfigMap", "name": "kube-root-ca.crt"}
        ],
        "hostname": "kubernetes.default.svc",
    }


def test_proxy_has_no_kagent_egress(docs):
    egress = docs["CiliumNetworkPolicy", "proxy"]["spec"]["egress"]
    kagent = [
        rule
        for rule in egress
        if any(
            endpoint.get("matchLabels", {}).get("k8s:io.kubernetes.pod.namespace")
            == "kagent"
            for endpoint in rule.get("toEndpoints", [])
        )
    ]
    assert kagent == []
    apiserver = [rule for rule in egress if "toEntities" in rule]
    assert apiserver == [
        {
            "toEntities": ["kube-apiserver"],
            "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
        }
    ]


def test_edge_hostnames_are_owned_and_published():
    platform = Path(__file__).resolve().parents[2]
    admission = Path(
        os.environ.get(
            "EDGE_ADMISSION", platform / "edge-admission/resources/policies.yaml"
        )
    )
    resources = list(yaml.safe_load_all(admission.read_text()))
    policies = {
        doc["metadata"]["name"]: doc
        for doc in resources
        if doc["kind"] == "ValidatingAdmissionPolicy"
    }
    validations = policies["factory-edge-routes"]["spec"]["validations"]
    assert {
        "expression": "request.namespace in ['edge', 'factory-landing'] || "
        "!has(object.spec.hostnames) || "
        "!object.spec.hostnames.exists(h, h == 'factory.jomcgi.dev')",
        "message": "Only edge and factory-landing may route factory.jomcgi.dev.",
    } in validations
    for host in (
        "factory-kube.jomcgi.dev",
        "github-hooks.jomcgi.dev",
        "home.jomcgi.dev",
        "ha.jomcgi.dev",
        "grimoire.jomcgi.dev",
        "hindsight.jomcgi.dev",
        "gallery.jomcgi.dev",
        "roam.jomcgi.dev",
        "mesh-auth.jomcgi.dev",
        "jomcgi.app",
        "*.jomcgi.app",
    ):
        assert {
            "expression": "request.namespace == 'edge' || "
            "!has(object.spec.hostnames) || "
            f"!object.spec.hostnames.exists(h, h == '{host}')",
            "message": f"Only the edge namespace may route {host}.",
        } in validations
    assert (
        policies["factory-edge-envoy-resources"]["spec"]["validations"][0]["expression"]
        == "request.namespace == 'edge'"
    )
    for doc in resources:
        if doc["kind"] == "ValidatingAdmissionPolicy":
            assert doc["spec"]["failurePolicy"] == "Fail"
        else:
            assert doc["spec"]["validationActions"] == ["Deny"]
    tunnel = Path(
        os.environ.get("EDGE_TUNNEL", platform / "edge-tunnel/resources/route.yaml")
    )
    tunnel_routes = [doc for doc in yaml.safe_load_all(tunnel.read_text()) if doc]
    # The HTTPRoute CRD refuses more than 16 hostnames on one route.
    for doc in tunnel_routes:
        assert len(doc["spec"]["hostnames"]) <= 16, doc["metadata"]["name"]
        assert doc["metadata"]["annotations"] == {"factory.jomcgi.dev/publish": "true"}
        assert doc["spec"]["rules"] == tunnel_routes[0]["spec"]["rules"]
        assert doc["spec"]["parentRefs"] == tunnel_routes[0]["spec"]["parentRefs"]
    hostnames = [h for doc in tunnel_routes for h in doc["spec"]["hostnames"]]
    assert len(hostnames) == len(set(hostnames))
    route = tunnel_routes[0]
    assert route["metadata"]["namespace"] == "edge"
    assert any(
        rule["message"] == "Only edge/t3 and the edge tunnel may route t3.jomcgi.dev."
        for rule in validations
    )
    assert {
        "factory-kube.jomcgi.dev",
        "github-hooks.jomcgi.dev",
        "home.jomcgi.dev",
        "ha.jomcgi.dev",
        "grimoire.jomcgi.dev",
        "hindsight.jomcgi.dev",
        "gallery.jomcgi.dev",
        "roam.jomcgi.dev",
        "mesh-auth.jomcgi.dev",
        "jomcgi.app",
        "*.jomcgi.app",
    } <= set(hostnames)
    assert "notes.jomcgi.dev" not in set(hostnames)
    assert "friends.jomcgi.dev" not in set(hostnames)
    assert "factory-trips.jomcgi.dev" not in set(hostnames)
    assert "factory-agents.jomcgi.dev" not in set(hostnames)
    assert "t3.jomcgi.dev" in route["spec"]["hostnames"]
    assert route["spec"]["rules"] == [
        {
            "matches": [{"path": {"type": "PathPrefix", "value": "/"}}],
            "backendRefs": [
                {
                    "group": "",
                    "kind": "Service",
                    "name": "edge-proxy",
                    "port": 80,
                    "weight": 1,
                }
            ],
        }
    ]


def test_github_hooks_admit_only_post_from_github_without_sign_in(docs):
    # Joe's decision (HOME-1096, 2026-12-03): no Authentik on this route. The
    # edge admits only POST to the exact path from GitHub's hook ranges; the
    # receiver checks the HMAC signature.
    route = docs["HTTPRoute", "github-hooks"]
    assert route["metadata"]["namespace"] == "edge"
    assert route["spec"] == {
        "parentRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "Gateway",
                "name": "edge",
            }
        ],
        "hostnames": ["github-hooks.jomcgi.dev"],
        "rules": [
            {
                "matches": [
                    {
                        "path": {"type": "Exact", "value": "/webhooks/github"},
                        "method": "POST",
                    }
                ],
                "timeouts": {"request": "10s"},
                "backendRefs": [
                    {
                        "group": "",
                        "kind": "Service",
                        "name": "factory-github-receiver",
                        "namespace": "factory",
                        "port": 8080,
                        "weight": 1,
                    }
                ],
            }
        ],
    }
    policy = docs["SecurityPolicy", "github-hooks-public"]["spec"]
    assert policy["targetRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "HTTPRoute",
            "name": "github-hooks",
        }
    ]
    assert set(policy) == {"targetRefs", "authorization"}
    auth = policy["authorization"]
    assert auth["defaultAction"] == "Deny"
    deny_workers, deny_cross_zone, allow = auth["rules"]
    assert deny_workers["action"] == deny_cross_zone["action"] == "Deny"
    assert allow["action"] == "Allow"
    assert set(allow["principal"]) == {"clientCIDRs"}
    assert set(allow["principal"]["clientCIDRs"]) == {
        "9.234.98.160/28",
        "9.234.98.176/28",
        "9.234.106.48/28",
        "140.82.112.0/20",
        "143.55.64.0/20",
        "185.199.108.0/22",
        "192.30.252.0/22",
        "2606:50c0::/32",
        "2a0a:a440::/29",
    }
    grant = docs["ReferenceGrant", "edge-github-hooks"]
    assert grant["metadata"]["namespace"] == "factory"
    assert grant["spec"]["to"] == [
        {"group": "", "kind": "Service", "name": "factory-github-receiver"}
    ]
    egress = docs["CiliumNetworkPolicy", "proxy"]["spec"]["egress"]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory",
                    "app.kubernetes.io/name": "factory-github-receiver",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    } in egress


def test_edge_access_log(docs):
    access_log = docs["EnvoyProxy", "edge"]["spec"]["telemetry"]["accessLog"]
    assert access_log == {
        "settings": [
            {
                "format": {
                    "type": "JSON",
                    "json": {
                        "route": "%ROUTE_NAME%",
                        "status": "%RESPONSE_CODE%",
                        "request_id": "%REQ(X-REQUEST-ID)%",
                    },
                },
                "sinks": [{"type": "File", "file": {"path": "/dev/stdout"}}],
            }
        ]
    }


def test_envoy_disruption_budget(docs):
    provider = docs["EnvoyProxy", "edge"]["spec"]["provider"]["kubernetes"]
    assert provider["envoyPDB"] == {"maxUnavailable": 1}


def test_cloudflared_disruption_budget():
    platform = Path(__file__).resolve().parents[2]
    path = Path(
        os.environ.get(
            "CLOUDFLARED_PDB", platform / "factory-edge/resources/cloudflared-pdb.yaml"
        )
    )
    budget = yaml.safe_load(path.read_text())
    assert budget["kind"] == "PodDisruptionBudget"
    assert budget["metadata"]["namespace"] == "cfgate-system"
    assert budget["spec"]["maxUnavailable"] == 1
    assert budget["spec"]["selector"] == {
        "matchLabels": {
            "app.kubernetes.io/name": "cloudflared",
            "app.kubernetes.io/instance": "factory",
        }
    }


def test_auth_internal_listener_and_client_ip_scope(docs):
    listeners = {
        listener["name"]: listener
        for listener in docs["Gateway", "edge"]["spec"]["listeners"]
    }
    assert listeners["auth-internal"] == {
        "name": "auth-internal",
        "protocol": "HTTPS",
        "port": 443,
        "hostname": "factory-auth.jomcgi.dev",
        "tls": {
            "mode": "Terminate",
            "certificateRefs": [
                {
                    "group": "",
                    "kind": "Secret",
                    "name": "factory-auth-internal-tls",
                }
            ],
        },
        "allowedRoutes": {
            "kinds": [{"group": "gateway.networking.k8s.io", "kind": "HTTPRoute"}],
            "namespaces": {"from": "Same"},
        },
    }
    # The address rule of the GitHub hook route reads this address. A client can
    # send X-Forwarded-For, and an early header change could copy it.
    assert docs["ClientTrafficPolicy", "edge-client-ip"]["spec"] == {
        "targetRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "Gateway",
                "name": "edge",
                "sectionName": "http",
            }
        ],
        "clientIPDetection": {"customHeader": {"name": "CF-Connecting-IP"}},
    }


def test_factory_auth_internal_pki_and_backend_tls(docs):
    assert docs["Issuer", "factory-auth-internal-bootstrap"]["spec"] == {
        "selfSigned": {}
    }
    ca_cert = docs["Certificate", "factory-auth-internal-ca"]["spec"]
    assert ca_cert["isCA"] is True
    assert ca_cert["duration"] == "87600h"
    assert ca_cert["renewBefore"] == "8760h"
    assert ca_cert["secretName"] == "factory-auth-internal-ca"
    assert ca_cert["issuerRef"] == {
        "group": "cert-manager.io",
        "kind": "Issuer",
        "name": "factory-auth-internal-bootstrap",
    }
    assert docs["Issuer", "factory-auth-internal-ca"]["spec"] == {
        "ca": {"secretName": "factory-auth-internal-ca"}
    }
    leaf = docs["Certificate", "factory-auth-internal-tls"]["spec"]
    assert leaf["dnsNames"] == ["factory-auth.jomcgi.dev"]
    assert leaf["secretName"] == "factory-auth-internal-tls"
    assert leaf["issuerRef"] == {
        "group": "cert-manager.io",
        "kind": "Issuer",
        "name": "factory-auth-internal-ca",
    }
    cm = docs["ConfigMap", "factory-auth-internal-ca"]
    assert cm["metadata"]["namespace"] == "edge"
    assert "data" not in cm

    tls = docs["BackendTLSPolicy", "edge-factory-auth-internal"]
    assert tls["metadata"]["namespace"] == "edge"
    assert tls["spec"] == {
        "targetRefs": [{"group": "", "kind": "Service", "name": "edge-proxy"}],
        "validation": {
            "caCertificateRefs": [
                {"group": "", "kind": "ConfigMap", "name": "factory-auth-internal-ca"}
            ],
            "hostname": "factory-auth.jomcgi.dev",
        },
    }

    grimoire = docs["SecurityPolicy", "grimoire-campaign"]["spec"]
    assert grimoire["oidc"]["provider"]["backendRefs"] == INTERNAL_OIDC_BACKEND
    assert grimoire["jwt"]["providers"][0]["remoteJWKS"]["backendRefs"] == (
        INTERNAL_OIDC_BACKEND
    )

    app_path = Path(
        os.environ.get(
            "EDGE_APPLICATION",
            Path(__file__).resolve().parents[1] / "application.yaml",
        )
    )
    app = yaml.safe_load(app_path.read_text())
    assert {
        "kind": "ConfigMap",
        "name": "factory-auth-internal-ca",
        "jsonPointers": ["/data"],
    } in app["spec"]["ignoreDifferences"]


def test_factory_auth_trust_sync_job_rbac_and_network_policy(docs):
    role = docs["Role", "factory-auth-trust-sync"]
    assert role["metadata"]["namespace"] == "edge"
    assert role["rules"] == [
        {
            "apiGroups": [""],
            "resources": ["secrets"],
            "resourceNames": ["factory-auth-internal-ca", "factory-auth-internal-tls"],
            "verbs": ["get"],
        },
        {
            "apiGroups": [""],
            "resources": ["configmaps"],
            "resourceNames": ["factory-auth-internal-ca"],
            "verbs": ["get", "update", "patch"],
        },
    ]
    cluster_role = docs["ClusterRole", "factory-auth-trust-sync"]
    assert cluster_role["rules"] == [
        {
            "apiGroups": ["certificates.k8s.io"],
            "resources": ["clustertrustbundles"],
            "verbs": ["create"],
        },
        {
            "apiGroups": ["certificates.k8s.io"],
            "resources": ["clustertrustbundles"],
            "resourceNames": ["factory-auth-internal"],
            "verbs": ["get", "update", "patch"],
        },
    ]
    job = docs["Job", "factory-auth-trust-sync"]
    assert job["metadata"]["namespace"] == "edge"
    # Argo CD cannot compare a changed Job that is not a hook, and the failed
    # comparison stops every sync.
    assert job["metadata"]["annotations"] == {
        "argocd.argoproj.io/hook": "Sync",
        "argocd.argoproj.io/hook-delete-policy": "BeforeHookCreation",
    }
    # Without a deadline, a pod that cannot start holds the sync open.
    assert job["spec"]["activeDeadlineSeconds"] == 900
    pod = job["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == "factory-auth-trust-sync"
    assert pod["securityContext"]["runAsNonRoot"] is True
    (container,) = pod["containers"]
    assert container["image"].startswith(
        "docker.io/library/python:3.13-alpine3.22@sha256:"
    )
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["allowPrivilegeEscalation"] is False

    cnp = docs["CiliumNetworkPolicy", "factory-auth-trust-sync"]
    assert cnp["metadata"]["namespace"] == "edge"
    assert cnp["spec"] == {
        "endpointSelector": {
            "matchLabels": {"app.kubernetes.io/name": "factory-auth-trust-sync"}
        },
        "egress": [
            {
                "toEntities": ["kube-apiserver"],
                "toPorts": [{"ports": [{"port": "6443", "protocol": "TCP"}]}],
            }
        ],
    }


def test_proxy_network_policy_uses_auth_internal_without_cloudflare_hairpin(docs):
    proxy = docs["CiliumNetworkPolicy", "proxy"]["spec"]
    egress = proxy["egress"]
    assert not any("toFQDNs" in rule for rule in egress)
    assert not any(
        any(
            ep.get("matchLabels", {}).get("k8s:k8s-app") == "kube-dns"
            for ep in rule.get("toEndpoints", [])
        )
        for rule in egress
    )
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "gateway.envoyproxy.io/owning-gateway-name": "edge",
                    "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "10443", "protocol": "TCP"}]}],
    } in egress

    ingress = proxy["ingress"]
    assert ingress == [
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "cfgate-system",
                        "app.kubernetes.io/name": "cloudflared",
                        "app.kubernetes.io/managed-by": "cfgate",
                    }
                }
            ],
            "toPorts": [{"ports": [{"port": "10080", "protocol": "TCP"}]}],
        },
        {
            "fromEndpoints": [
                {
                    "matchLabels": {
                        "gateway.envoyproxy.io/owning-gateway-name": "edge",
                        "gateway.envoyproxy.io/owning-gateway-namespace": "edge",
                    }
                },
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "argocd",
                        "app.kubernetes.io/name": "argocd-server",
                    }
                },
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "grafana",
                        "app.kubernetes.io/name": "grafana",
                    }
                },
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-itsaplan",
                        "app.kubernetes.io/component": "api",
                    }
                },
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "factory",
                        "app.kubernetes.io/name": "factory-broker",
                    }
                },
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "grimoire",
                        "app.kubernetes.io/name": "grimoire-campaign",
                    }
                },
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "session-mesh",
                        "app.kubernetes.io/name": "session-mesh",
                    }
                },
                {
                    "matchLabels": {
                        "k8s:io.kubernetes.pod.namespace": "home-assistant",
                        "app.kubernetes.io/name": "home-assistant",
                    }
                },
            ],
            "toPorts": [{"ports": [{"port": "10443", "protocol": "TCP"}]}],
        },
        {
            "fromEntities": ["host", "remote-node"],
            "toPorts": [{"ports": [{"port": "10443", "protocol": "TCP"}]}],
        },
    ]


def test_the_tunnel_accepts_routes_from_the_edge_namespace():
    # The tunnel Gateway selects this label. Without it, cfgate finds no
    # published hostname and deletes all its DNS records.
    chart = Path(__file__).resolve().parent
    app = yaml.safe_load(
        Path(
            os.environ.get("EDGE_APPLICATION", chart.parent / "application.yaml")
        ).read_text()
    )
    assert app["spec"]["syncPolicy"]["managedNamespaceMetadata"] == {
        "labels": {"factory.jomcgi.dev/edge": "true"}
    }


def test_deployed_library_route_requires_corpus_workload():
    chart = Path(__file__).resolve().parent
    corpus_app = Path(
        os.environ.get(
            "CORPUS_APPLICATION",
            chart.parents[4] / "projects/grimoire/corpus/deploy/application.yaml",
        )
    )

    def overrides(application):
        source = yaml.safe_load(application.read_text())["spec"]["source"]
        helm = source["helm"]
        # Other value sources need their Argo precedence accounted for here.
        assert set(helm) <= {"releaseName", "valuesObject"}
        return helm.get("valuesObject", {})

    edge = overrides(
        Path(os.environ.get("EDGE_APPLICATION", chart.parent / "application.yaml"))
    )
    defaults = yaml.safe_load((chart / "values.yaml").read_text())
    route_enabled = edge.get("grimoire", {}).get(
        "libraryRouteEnabled", defaults["grimoire"]["libraryRouteEnabled"]
    )
    if route_enabled:
        assert overrides(corpus_app).get("enabled") is True, (
            "Enable the corpus Application workload before routing /library"
        )


def test_staged_grimoire_library_route(docs):
    key = ("HTTPRoute", "grimoire-corpus")
    assert key not in docs
    result = subprocess.check_output(
        [
            os.environ["HELM_BIN"],
            "template",
            "edge",
            str(Path(__file__).parent),
            "--namespace",
            "edge",
            "--set",
            "grimoire.libraryRouteEnabled=true",
        ],
        text=True,
    )
    enabled = {
        (d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(result) if d
    }
    policy = enabled["SecurityPolicy", "grimoire-corpus"]["spec"]
    assert policy["targetRefs"] == [
        {"group": "gateway.networking.k8s.io", "kind": "HTTPRoute", "name": key[1]}
    ]
    assert policy["oidc"]["clientID"] == "factory-edge"
    assert (
        policy["oidc"]["redirectURL"]
        == "https://grimoire.jomcgi.dev/library/oauth2/callback"
    )
    assert policy["oidc"]["clientSecret"] == {"name": "edge-oidc-client"}
    assert policy["authorization"]["defaultAction"] == "Deny"
    route = enabled[key]
    assert route["spec"]["parentRefs"] == [
        {"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "edge"}
    ]
    assert route["metadata"]["namespace"] == "edge"
    assert route["spec"]["hostnames"] == ["grimoire.jomcgi.dev"]
    (rule,) = route["spec"]["rules"]
    assert rule["matches"] == [{"path": {"type": "PathPrefix", "value": "/library"}}]
    (backend,) = rule["backendRefs"]
    assert (backend["namespace"], backend["name"], backend["port"]) == (
        "grimoire",
        "grimoire-corpus",
        8080,
    )
    grant = enabled["ReferenceGrant", "edge-grimoire-corpus"]
    assert grant["metadata"]["namespace"] == "grimoire"
    assert grant["spec"] == {
        "from": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "namespace": "edge",
            }
        ],
        "to": [{"group": "", "kind": "Service", "name": "grimoire-corpus"}],
    }
    corpus_egress = {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "grimoire",
                    "app.kubernetes.io/name": "grimoire-corpus",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    }
    proxy = ("CiliumNetworkPolicy", "proxy")
    assert corpus_egress not in docs[proxy]["spec"]["egress"]
    assert corpus_egress in enabled[proxy]["spec"]["egress"]


@pytest.mark.parametrize(
    ("viewer", "service", "header"),
    [
        ("hindsight", "bosun-hindsight-view", "X-Hindsight-Groups"),
        ("gallery", "bosun-gallery", "X-Gallery-Groups"),
    ],
)
def test_discord_viewer_is_locked_per_server_with_strict_csp(
    docs, viewer, service, header
):
    route = docs["HTTPRoute", viewer]["spec"]
    assert route["hostnames"] == [f"{viewer}.jomcgi.dev"]
    assert route["parentRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "Gateway",
            "name": "edge",
            "sectionName": "http",
        }
    ]
    rules = {rule["name"]: rule for rule in route["rules"]}
    assert list(rules) == [f"server-{s}" for s in SERVERS] + ["index", "admins"]
    for name, rule in rules.items():
        if name == "admins":
            assert rule["matches"] == [{"path": {"type": "PathPrefix", "value": "/"}}]
        elif name == "index":
            want = [
                {"path": {"type": "Exact", "value": "/"}},
                {"path": {"type": "Exact", "value": "/_static/app.css"}},
            ]
            if viewer == "gallery":
                want.append(
                    {"path": {"type": "Exact", "value": "/_static/favicon.svg"}}
                )
            assert rule["matches"] == want
        else:
            server = name.removeprefix("server-")
            assert rule["matches"] == [
                {"path": {"type": "PathPrefix", "value": f"/{server}/"}},
                {"path": {"type": "Exact", "value": f"/{server}"}},
            ]
        assert rule["backendRefs"] == [
            {
                "group": "",
                "kind": "Service",
                "name": service,
                "namespace": "factory-discord",
                "port": 8080,
                "weight": 1,
            }
        ]
        assert rule["filters"] == rules["admins"]["filters"]
    filters = {f["type"]: f for f in rules["admins"]["filters"]}
    assert filters["RequestHeaderModifier"]["requestHeaderModifier"] == {
        "remove": ["Cookie", "Authorization"]
    }
    response = filters["ResponseHeaderModifier"]["responseHeaderModifier"]
    headers = {h["name"]: h["value"] for h in response["set"]}
    assert headers == {
        "Content-Security-Policy": (
            "default-src 'none'; script-src 'self'; style-src 'self'; "
            "img-src 'self'; font-src 'self'; connect-src 'self'; "
            "form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
        ),
        "X-Content-Type-Options": "nosniff",
        "Referrer-Policy": "no-referrer",
        "Cross-Origin-Resource-Policy": "same-origin",
        "X-Frame-Options": "DENY",
    }
    assert response["remove"] == ["Set-Cookie", "Access-Control-Allow-Origin"]

    gateway = docs["SecurityPolicy", "edge-authentik-oidc"]["spec"]
    admins = {
        "name": "groups",
        "valueType": "StringArray",
        "values": ["authentik Admins"],
    }
    for rule in rules:
        server = rule.removeprefix("server-")
        name = f"{viewer}-{rule}"
        policy_doc = docs["SecurityPolicy", name]
        assert (
            policy_doc["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]
            == (
                docs["HTTPRoute", viewer]["metadata"]["annotations"][
                    "argocd.argoproj.io/sync-wave"
                ]
            )
        )
        policy = policy_doc["spec"]
        assert policy["targetRefs"] == [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "name": viewer,
                "sectionName": rule,
            }
        ]
        assert policy["mergeType"] == "JSONMerge"
        assert "oidc" not in policy
        if rule == "index":
            expected_jwt = deepcopy(gateway["jwt"])
            expected_jwt["providers"][0]["claimToHeaders"].append(
                {"claim": "edge_groups", "header": header}
            )
            assert policy["jwt"] == expected_jwt
        else:
            assert policy["jwt"] == gateway["jwt"]
        assert policy["authorization"]["defaultAction"] == "Deny"
        allowed = [
            (r["action"], r["principal"]["jwt"]["claims"])
            for r in policy["authorization"]["rules"]
        ]
        expected = [("Allow", [admins])]
        if rule == "index":
            expected.append(
                ("Allow", [{**admins, "values": [f"discord-{s}" for s in SERVERS]}])
            )
        elif rule != "admins":
            expected.append(("Allow", [{**admins, "values": [f"discord-{server}"]}]))
        assert allowed == expected

    egress = docs["CiliumNetworkPolicy", "proxy"]["spec"]["egress"]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "factory-discord",
                    "app.kubernetes.io/name": service,
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    } in egress


def test_session_mesh_delegates_only_to_the_mesh_sidecar(docs):
    route = ("HTTPRoute", "session-mesh")
    policy = ("SecurityPolicy", "session-mesh-own-oidc")
    proxy = ("CiliumNetworkPolicy", "proxy")
    assert docs[route]["metadata"]["namespace"] == "edge"
    assert docs[route]["spec"] == {
        "parentRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "Gateway",
                "name": "edge",
                "sectionName": "http",
            }
        ],
        "hostnames": ["mesh-auth.jomcgi.dev", "jomcgi.app", "*.jomcgi.app"],
        "rules": [
            {
                "matches": [{"path": {"type": "PathPrefix", "value": "/"}}],
                "timeouts": {"request": "0s", "backendRequest": "0s"},
                "backendRefs": [
                    {
                        "group": "",
                        "kind": "Service",
                        "name": "session-mesh-session-mesh-ingress",
                        "namespace": "session-mesh",
                        "port": 8080,
                        "weight": 1,
                    }
                ],
            }
        ],
    }
    assert docs[policy]["metadata"]["namespace"] == "edge"
    assert docs[policy]["spec"] == {
        "targetRefs": [
            {
                "group": "gateway.networking.k8s.io",
                "kind": "HTTPRoute",
                "name": "session-mesh",
            }
        ],
        "authorization": {"defaultAction": "Allow"},
    }
    mesh = {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "session-mesh",
                    "app.kubernetes.io/name": "session-mesh",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    }
    disabled = render_edge("--set", "sessionMesh.enabled=false")
    assert route not in disabled and policy not in disabled
    before = disabled[proxy]["spec"]
    after = deepcopy(docs[proxy]["spec"])
    assert mesh not in before["egress"]
    after["egress"].remove(mesh)
    assert after == before


def test_roam_can_be_disabled():
    result = subprocess.run(
        [
            os.environ["HELM_BIN"],
            "template",
            "edge",
            str(Path(__file__).parent),
            "--namespace",
            "edge",
            "--set",
            "roam.enabled=false",
        ],
        capture_output=True,
        text=True,
        check=True,
    )
    disabled_docs = {
        (d["kind"], d["metadata"]["name"]): d
        for d in yaml.safe_load_all(result.stdout)
        if d
    }
    assert ("HTTPRoute", "roam") not in disabled_docs
    assert ("SecurityPolicy", "roam-admins") not in disabled_docs


def test_roam_enabled_enforces_admins_headers_and_strict_widget_csp(docs):
    route = docs["HTTPRoute", "roam"]["spec"]
    assert route["hostnames"] == ["roam.jomcgi.dev"]
    rules = {r["name"]: r for r in route["rules"]}
    assert set(rules) == {"widget-frame", "app"}
    assert rules["widget-frame"]["timeouts"] == {
        "request": "0s",
        "backendRequest": "0s",
    }
    assert rules["app"]["timeouts"] == {"request": "0s", "backendRequest": "0s"}

    wf_resp = next(
        f["responseHeaderModifier"]
        for f in rules["widget-frame"]["filters"]
        if f["type"] == "ResponseHeaderModifier"
    )
    wf_headers = {h["name"]: h["value"] for h in wf_resp["set"]}
    assert "connect-src 'none'" in wf_headers["Content-Security-Policy"]
    assert "https://artifact.jomcgi.dev/_lib/" in wf_headers["Content-Security-Policy"]
    assert "sandbox allow-scripts allow-modals" in wf_headers["Content-Security-Policy"]
    assert wf_resp["remove"] == ["Set-Cookie", "Access-Control-Allow-Origin"]

    gateway = docs["SecurityPolicy", "edge-authentik-oidc"]["spec"]
    guard = docs["SecurityPolicy", "roam-admins"]
    assert guard["metadata"]["annotations"] == {
        "argocd.argoproj.io/sync-wave": "1",
        "argocd.argoproj.io/sync-options": "Prune=false,Delete=false",
    }
    policy = guard["spec"]
    assert policy["mergeType"] == "JSONMerge"
    assert "oidc" not in policy
    assert policy["authorization"]["defaultAction"] == "Deny"
    assert policy["authorization"]["rules"] == [
        {
            "name": "allow-admins",
            "action": "Allow",
            "principal": {
                "jwt": {
                    "provider": "authentik",
                    "claims": [
                        {
                            "name": "groups",
                            "valueType": "StringArray",
                            "values": ["authentik Admins"],
                        }
                    ],
                }
            },
        }
    ]
    expected_jwt = deepcopy(gateway["jwt"])
    expected_jwt["providers"][0]["claimToHeaders"].extend(
        [
            {"claim": "sub", "header": "X-Roam-User"},
            {"claim": "name", "header": "X-Roam-Name"},
            {"claim": "edge_groups", "header": "X-Roam-Groups"},
        ]
    )
    assert policy["jwt"] == expected_jwt

    egress = docs["CiliumNetworkPolicy", "proxy"]["spec"]["egress"]
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "roam",
                    "app.kubernetes.io/name": "roam",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8799", "protocol": "TCP"}]}],
    } in egress


def test_home_manager_requires_a_separate_host_and_a_narrow_calendar_prefix():
    with pytest.raises(subprocess.CalledProcessError):
        render_edge("--set", "homeAssistant.hostname=home.jomcgi.dev")
    with pytest.raises(subprocess.CalledProcessError):
        render_edge("--set", "homeManager.calPath=/")


def test_home_manager_cutover_keeps_the_calendar_separate(docs):
    proxy = ("CiliumNetworkPolicy", "proxy")
    assistant = docs["HTTPRoute", "home-assistant"]["spec"]
    assert assistant["hostnames"] == ["ha.jomcgi.dev"]
    backend = [
        {
            "group": "",
            "kind": "Service",
            "namespace": "home-manager",
            "name": "home-manager",
            "port": 8080,
            "weight": 1,
        }
    ]
    for name in ["home-manager", "home-manager-cal"]:
        route = docs["HTTPRoute", name]["spec"]
        assert route["hostnames"] == ["home.jomcgi.dev"]
        assert route["parentRefs"] == assistant["parentRefs"]
        (rule,) = route["rules"]
        assert rule["backendRefs"] == backend

    (app,) = docs["HTTPRoute", "home-manager"]["spec"]["rules"]
    assert app["matches"] == [{"path": {"type": "PathPrefix", "value": "/"}}]
    assert app["filters"] == [
        {
            "type": "RequestHeaderModifier",
            "requestHeaderModifier": {"remove": ["Cookie", "Authorization"]},
        }
    ]
    auth = docs["SecurityPolicy", "home-manager-authentik-oidc"]["spec"]
    assert auth["targetRefs"] == [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "HTTPRoute",
            "name": "home-manager",
        }
    ]
    household = docs["SecurityPolicy", "home-assistant-authentik-oidc"]["spec"]
    assert auth["oidc"] == household["oidc"]
    assert auth["authorization"] == household["authorization"]
    (provider,) = auth["jwt"]["providers"]
    assert provider["extractFrom"] == {"cookies": ["factory-edge-id-token"]}
    claims = {
        "X-Home-User": "sub",
        "X-Home-Name": "name",
        "X-Home-Email": "email",
        "X-Home-Groups": "edge_groups",
    }
    assert {item["header"]: item["claim"] for item in provider["claimToHeaders"]} == {
        "X-Runbook-User": "sub",
        **claims,
    }

    (cal,) = docs["HTTPRoute", "home-manager-cal"]["spec"]["rules"]
    assert cal["matches"] == [
        {"method": method, "path": {"type": "PathPrefix", "value": "/cal/"}}
        for method in ["GET", "HEAD"]
    ]
    request, response = cal["filters"]
    assert request["type"] == "RequestHeaderModifier"
    assert set(request["requestHeaderModifier"]["remove"]) == {
        "Cookie",
        "Authorization",
        *claims,
    }
    assert response["type"] == "ResponseHeaderModifier"
    assert {
        item["name"]: item["value"]
        for item in response["responseHeaderModifier"]["set"]
    } == {
        "Cache-Control": "private, no-store",
        "X-Robots-Tag": "noindex, nofollow",
        "Referrer-Policy": "no-referrer",
        "X-Content-Type-Options": "nosniff",
    }
    targets = [
        {
            "group": "gateway.networking.k8s.io",
            "kind": "HTTPRoute",
            "name": "home-manager-cal",
        }
    ]
    assert docs["SecurityPolicy", "home-manager-cal-no-gateway-oidc"]["spec"] == {
        "targetRefs": targets,
        "authorization": {"defaultAction": "Allow"},
    }
    assert docs["BackendTrafficPolicy", "home-manager-cal"]["spec"] == {
        "targetRefs": targets,
        "rateLimit": {
            "type": "Local",
            "local": {"rules": [{"limit": {"requests": 60, "unit": "Minute"}}]},
        },
    }
    for key in [
        ("HTTPRoute", "home-manager"),
        ("HTTPRoute", "home-manager-cal"),
        ("SecurityPolicy", "home-manager-authentik-oidc"),
        ("SecurityPolicy", "home-manager-cal-no-gateway-oidc"),
        ("BackendTrafficPolicy", "home-manager-cal"),
    ]:
        assert (
            docs[key]["metadata"]
            .get("annotations", {})
            .get("argocd.argoproj.io/sync-wave")
            == "1"
        ), key
    assert {
        "toEndpoints": [
            {
                "matchLabels": {
                    "k8s:io.kubernetes.pod.namespace": "home-manager",
                    "app.kubernetes.io/name": "home-manager",
                }
            }
        ],
        "toPorts": [{"ports": [{"port": "8080", "protocol": "TCP"}]}],
    } in docs[proxy]["spec"]["egress"]
    disabled = render_edge(
        "--set", "homeManager.enabled=false,homeAssistant.hostname=home.jomcgi.dev"
    )
    assert not any(name.startswith("home-manager") for _, name in disabled)
    assert "home-manager" not in str(disabled[proxy]["spec"])
