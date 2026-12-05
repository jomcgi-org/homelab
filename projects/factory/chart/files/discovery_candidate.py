"""Build the isolated coder from the same Helm render as the proposed rollout."""

import copy
import hashlib
import json

NAMESPACE = "factory-r-homelab"


def candidate(documents):
    resources = {
        (d["kind"], d["metadata"]["name"]): d
        for d in documents
        if d and d["metadata"].get("namespace") == NAMESPACE
    }
    agent = resources["Agent", "homelab-codex"]["spec"]
    harness = resources["Harness", agent["harnessRef"]["name"]]["spec"]
    policy = resources["EgressPolicy", "github-git"]["spec"]
    destinations = policy["destinations"]
    # The staged policy must attach authentication only to the Harness push rewrite.
    rewrites = [
        env["value"].removeprefix("url.").removesuffix("/.pushInsteadOf")
        for env in harness["env"]
        if env["name"].startswith("GIT_CONFIG_KEY_")
        and env["value"].startswith("url.https://")
        and env["value"].endswith("/.pushInsteadOf")
    ]
    if len(rewrites) != 1 or rewrites[0] == "https://github.com":
        raise ValueError("candidate requires one guarded push rewrite")
    receiver_origin = rewrites[0]
    if destinations != [
        {"origin": "https://github.com"},
        {
            "origin": receiver_origin,
            "authentication": {
                "header": "Authorization",
                "prefix": "Basic ",
                "secretKeyRef": {"name": "github-git", "key": "basic"},
            },
        },
    ]:
        raise ValueError("candidate requires receiver-scoped Git authentication")
    receiver = resources["Deployment", "factory-push-guard"]["spec"]["template"]["spec"]
    container = next(c for c in receiver["containers"] if c["name"] == "receiver")
    pins = [container["image"], container["args"]]
    refs = agent["egressPolicyRefs"]
    if {"name": "github-git"} not in refs:
        raise ValueError("shared coder must select github-git")
    # Cover the Git settings, policy, workspace image and selected egress routes.
    encoded = json.dumps([harness, policy, refs], sort_keys=True).encode()
    digest = hashlib.sha256(encoded).hexdigest()
    name = "push-canary-" + digest[:24]

    def resource(kind, spec):
        return {
            "apiVersion": "api.kagent.dev/v1alpha3",
            "kind": kind,
            "metadata": {"name": name, "namespace": NAMESPACE},
            "spec": copy.deepcopy(spec),
        }

    workspace = resource("Harness", harness)
    workspace["spec"]["env"].append({"name": "FACTORY_PUSH_CANDIDATE", "value": digest})
    isolated = resource("Agent", agent)
    isolated["spec"]["harnessRef"]["name"] = name
    for ref in isolated["spec"]["egressPolicyRefs"]:
        if ref["name"] == "github-git":
            ref["name"] = name
    return digest, [workspace, resource("EgressPolicy", policy), isolated], pins
