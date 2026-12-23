"""Read rendered Cilium policies on stdin and print a local DNS coverage inventory."""

import argparse
import re
import sys

import yaml


def applies(selector, workload):
    if selector == workload:
        return True
    labels = workload.get("matchLabels", {})
    return set(selector) <= {"matchLabels"} and all(
        labels.get(key) == value
        for key, value in selector.get("matchLabels", {}).items()
    )


def matches_expression(expression, labels):
    key = expression["key"].removeprefix("k8s:")
    values = expression.get("values", [])
    match expression["operator"]:
        case "In":
            return key in labels and labels[key] in values
        case "NotIn":
            return labels.get(key) not in values
        case "Exists":
            return key in labels
        case "DoesNotExist":
            return key not in labels
        case _:
            return False


def reaches_coredns(rule, namespace):
    if {"all", "cluster"} & set(rule.get("toEntities", [])):
        return True
    # These are the destination labels in resources/baseline.yaml.
    labels = {"io.kubernetes.pod.namespace": "kube-system", "k8s-app": "kube-dns"}
    for peer in rule.get("toEndpoints", []):
        if set(peer) - {"matchLabels", "matchExpressions"}:
            continue
        match = {
            key.removeprefix("k8s:"): value
            for key, value in peer.get("matchLabels", {}).items()
        }
        expressions = peer.get("matchExpressions", [])
        keys = set(match) | {expr["key"].removeprefix("k8s:") for expr in expressions}
        if "io.kubernetes.pod.namespace" not in keys and namespace not in {
            "*",
            "kube-system",
        }:
            continue
        if all(labels.get(key) == value for key, value in match.items()) and all(
            matches_expression(expr, labels) for expr in expressions
        ):
            return True
    # A port-only egress rule applies to every destination.
    return not any(key.startswith("to") and key != "toPorts" for key in rule)


def covers(pattern, name):
    """Compare as Cilium does: a leading `**.` is one label or more."""
    labels = r"([^.]+[.])+" if pattern.startswith("**.") else ""
    rest = re.escape(pattern.removeprefix("**.")).replace(r"\*", "[^.]*")
    return re.fullmatch(labels + rest, name)


def inventory(documents, default_namespace, any_name=True):
    """Yield the DNS coverage of each outside name.

    Port 53 without names declares `*`, because Cilium then allows every name. A
    rule for `*` covers each name. Without `any_name`, it declares `*` instead.
    """
    declarations = set()
    dns = []
    for doc in documents:
        if not doc or doc.get("kind") not in {
            "CiliumNetworkPolicy",
            "CiliumClusterwideNetworkPolicy",
        }:
            continue
        meta = doc["metadata"]
        namespace = (
            meta.get("namespace", default_namespace)
            if doc["kind"] == "CiliumNetworkPolicy"
            else "*"
        )
        for spec in doc.get("specs", []) + ([doc["spec"]] if "spec" in doc else []):
            selector = spec.get("endpointSelector")
            if selector is None:
                continue
            for rule in spec.get("egress", []):
                for fqdn in rule.get("toFQDNs", []):
                    name = (
                        (fqdn.get("matchName") or fqdn["matchPattern"])
                        .lower()
                        .rstrip(".")
                    )
                    if name.split(".")[-3:] != ["svc", "cluster", "local"]:
                        declarations.add(
                            (namespace, meta["name"], yaml.safe_dump(selector), name)
                        )
                if not reaches_coredns(rule, namespace):
                    continue
                for port in rule.get("toPorts", []):
                    protocols = {
                        p.get("protocol", "ANY")
                        for p in port.get("ports", [])
                        if str(p["port"]) == "53"
                    }
                    entries = port.get("rules", {}).get("dns", [])
                    named = [
                        entry
                        for entry in entries
                        if any_name or entry.get("matchPattern") != "*"
                    ]
                    if protocols and (not entries or named != entries):
                        declarations.add(
                            (namespace, meta["name"], yaml.safe_dump(selector), "*")
                        )
                    if protocols & {"ANY", "UDP"}:
                        dns += [(namespace, selector, entry) for entry in named]

    for namespace, policy, serialized, name in sorted(declarations):
        workload = yaml.safe_load(serialized)
        status = "missing"
        for scope, selector, entry in dns:
            if scope not in {"*", namespace} or not applies(selector, workload):
                continue
            if entry.get("matchName", "").lower().rstrip(".") == name:
                status = "explicit"
                break
            pattern = entry.get("matchPattern", "").lower().rstrip(".")
            if pattern == name and "*" not in name:
                status = "explicit"
                break
            if (
                pattern == "*"
                or pattern == name
                or ("*" not in name and covers(pattern, name))
            ):
                status = "wildcard-only"
        yield namespace, policy, name, status


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--namespace", default="default", help="namespace for unqualified policies"
    )
    args = parser.parse_args()
    incomplete = False
    for row in inventory(yaml.safe_load_all(sys.stdin), args.namespace):
        print(*row, sep="\t")
        incomplete |= row[-1] != "explicit"
    sys.exit(int(incomplete))
