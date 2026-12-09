#!/usr/bin/env bash
# Sync k3s kube-apiserver OIDC discovery/JWKS to the in-cluster edge Gateway.
#
# kube-apiserver runs on the host network (so it does not use CoreDNS), and
# nodes/authentication-config.yaml lives in a public repository without the
# cluster-generated CA. This script reads svc/edge-proxy's ClusterIP and
# ClusterTrustBundle/factory-auth-internal, then on each server node:
#
#   1. Renders /etc/rancher/k3s/authentication-config.yaml from
#      nodes/authentication-config.yaml with jwt[0].issuer.certificateAuthority
#      set to the trust bundle PEM (kube-apiserver hot-reloads it without a
#      restart).
#   2. Updates a managed "# factory-auth-internal" line in /etc/hosts mapping
#      factory-auth.jomcgi.dev to edge-proxy's ClusterIP.
#
# Usage:
#   ./sync-internal-auth.sh                   # sync all nodes (default)
#   ./sync-internal-auth.sh --apply           # same as default
#   ./sync-internal-auth.sh --revert          # restore stock config and remove /etc/hosts entry
#   ./sync-internal-auth.sh --render <ca.pem> # print rendered authentication-config.yaml to stdout
#
# Run from an operator host with SSH access to the cluster servers and
# KUBECONFIG set (e.g. KUBECONFIG=~/.kube/factory.yaml).
# Rerun after rotating ClusterTrustBundle/factory-auth-internal or recreating
# svc/edge-proxy.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NODES="${NODES:-}"
AUTH_HOST="${AUTH_HOST:-factory-auth.jomcgi.dev}"
EDGE_NAMESPACE="${EDGE_NAMESPACE:-edge}"
EDGE_SERVICE="${EDGE_SERVICE:-edge-proxy}"
TRUST_BUNDLE_NAME="${TRUST_BUNDLE_NAME:-factory-auth-internal}"
AUTH_CONFIG_SRC="${AUTH_CONFIG_SRC:-${HERE}/authentication-config.yaml}"
AUTH_CONFIG_DEST="${AUTH_CONFIG_DEST:-/etc/rancher/k3s/authentication-config.yaml}"
HOSTS_FILE="${HOSTS_FILE:-/etc/hosts}"
MARKER="# factory-auth-internal"
KUBECTL="${KUBECTL:-kubectl}"
SSH="${SSH:-ssh}"
PYTHON="${PYTHON:-python3}"

usage() {
	echo "usage: $0 [--apply | --revert | --render <ca-pem-file>]" >&2
	exit 2
}

MODE="apply"
RENDER_CA_FILE=""
case "${1:-}" in
"" | --apply)
	[[ $# -le 1 ]] || usage
	MODE="apply"
	;;
--revert)
	[[ $# -eq 1 ]] || usage
	MODE="revert"
	;;
--render)
	[[ $# -eq 2 ]] || usage
	MODE="render"
	RENDER_CA_FILE="$2"
	;;
*)
	usage
	;;
esac

render_auth_config() {
	local src_file="$1"
	local ca_file="$2"
	"${PYTHON}" - "${src_file}" "${ca_file}" "${AUTH_HOST}" <<'PY'
import re
import sys
from pathlib import Path

src_path = Path(sys.argv[1])
ca_path = Path(sys.argv[2])
auth_host = sys.argv[3]

if not re.fullmatch(r"[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?", auth_host):
    sys.exit(f"invalid AUTH_HOST: {auth_host!r}")

src_text = src_path.read_text(encoding="utf-8")
ca_raw = ca_path.read_text(encoding="utf-8").replace("\r\n", "\n").strip()
if "-----BEGIN CERTIFICATE-----" not in ca_raw or "-----END CERTIFICATE-----" not in ca_raw:
    sys.exit("trust bundle does not contain a valid PEM certificate")

lines = src_text.splitlines()
jwt_idx = None
for idx, line in enumerate(lines):
    if re.match(r"^jwt:\s*$", line):
        jwt_idx = idx
        break
if jwt_idx is None:
    sys.exit(f"{src_path}: missing top-level jwt: key")

issuer_idx = None
issuer_key_col = None
for idx in range(jwt_idx + 1, len(lines)):
    m = re.match(r"^(\s*-\s+)(issuer:\s*)$", lines[idx])
    if m:
        issuer_idx = idx
        issuer_key_col = len(m.group(1))
        break
if issuer_idx is None:
    sys.exit(f"{src_path}: missing jwt[0].issuer block")

# Collect the jwt[0].issuer mapping range, stripping any existing
# certificateAuthority key so rendering is idempotent.
field_indent = None
issuer_end = len(lines)
for idx in range(issuer_idx + 1, len(lines)):
    line = lines[idx]
    stripped = line.lstrip(" ")
    if not stripped or stripped.startswith("#"):
        continue
    indent = len(line) - len(stripped)
    if indent <= issuer_key_col:
        issuer_end = idx
        break
    if field_indent is None:
        field_indent = indent

if field_indent is None:
    sys.exit(f"{src_path}: jwt[0].issuer block is empty")

# Exclude trailing blank/comment lines that belong before the next sibling key.
insert_at = issuer_end
while insert_at > issuer_idx + 1 and (
    not lines[insert_at - 1].strip() or lines[insert_at - 1].lstrip(" ").startswith("#")
):
    insert_at -= 1

issuer_lines = []
found_url = False
skip_ca_indent = None
for line in lines[issuer_idx + 1 : insert_at]:
    stripped = line.lstrip(" ")
    indent = len(line) - len(stripped)
    if skip_ca_indent is not None:
        if not stripped or indent > skip_ca_indent:
            continue
        skip_ca_indent = None
    if indent == field_indent and re.match(r"^certificateAuthority\s*:", stripped):
        skip_ca_indent = indent
        continue
    if indent == field_indent and re.match(
        rf"^url:\s*['\"]?https://{re.escape(auth_host)}/", stripped
    ):
        found_url = True
    issuer_lines.append(line)

if not found_url:
    sys.exit(f"{src_path}: jwt[0].issuer.url does not target https://{auth_host}/")

indent_str = " " * field_indent
ca_indent = " " * (field_indent + 2)
ca_block = [f"{indent_str}certificateAuthority: |"]
for ca_line in ca_raw.splitlines():
    ca_block.append(f"{ca_indent}{ca_line}" if ca_line else "")

out_lines = lines[: issuer_idx + 1] + issuer_lines + ca_block + lines[insert_at:]
sys.stdout.write("\n".join(out_lines) + "\n")
PY
}

build_remote_script() {
	local out_script="$1"
	local config_file="$2"
	local cluster_ip="$3"
	"${PYTHON}" - "${out_script}" "${config_file}" "${AUTH_CONFIG_DEST}" "${HOSTS_FILE}" "${AUTH_HOST}" "${MARKER}" "${cluster_ip}" <<'PY'
import ipaddress
import json
import re
import sys
from pathlib import Path

out_script = Path(sys.argv[1])
config_text = Path(sys.argv[2]).read_text(encoding="utf-8")
config_dest = sys.argv[3]
hosts_file = sys.argv[4]
auth_host = sys.argv[5]
marker = sys.argv[6]
cluster_ip = sys.argv[7]

if not re.fullmatch(r"[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?", auth_host):
    sys.exit(f"invalid AUTH_HOST: {auth_host!r}")
if cluster_ip:
    try:
        ipaddress.ip_address(cluster_ip)
    except ValueError:
        sys.exit(f"invalid edge-proxy ClusterIP: {cluster_ip!r}")

payload = {
    "config_text": config_text,
    "config_dest": config_dest,
    "hosts_file": hosts_file,
    "auth_host": auth_host,
    "marker": marker,
    "cluster_ip": cluster_ip,
}

script = f"""import json
import os
import stat
import tempfile
from pathlib import Path

PAYLOAD = json.loads({json.dumps(json.dumps(payload))})

def atomic_write(path: Path, content: str, default_mode: int) -> str:
    if path.exists():
        existing = path.read_text(encoding="utf-8")
        if existing == content:
            return "unchanged"
        mode = stat.S_IMODE(path.stat().st_mode)
    else:
        path.parent.mkdir(parents=True, exist_ok=True)
        mode = default_mode
    fd, tmp_name = tempfile.mkstemp(dir=str(path.parent), prefix=f".{{path.name}}.")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(content)
        os.chmod(tmp_name, mode)
        os.replace(tmp_name, path)
    except BaseException:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise
    return "updated"

config_dest = Path(PAYLOAD["config_dest"])
config_status = atomic_write(config_dest, PAYLOAD["config_text"], 0o644)

hosts_path = Path(PAYLOAD["hosts_file"])
existing_hosts = hosts_path.read_text(encoding="utf-8") if hosts_path.exists() else ""
marker = PAYLOAD["marker"]
kept = [
    line
    for line in existing_hosts.splitlines()
    if not line.rstrip().endswith(marker)
]
if PAYLOAD["cluster_ip"]:
    kept.append(f"{{PAYLOAD['cluster_ip']}} {{PAYLOAD['auth_host']}} {{marker}}")
new_hosts = ("\\n".join(kept) + "\\n") if kept else ""
hosts_status = atomic_write(hosts_path, new_hosts, 0o644)
print(f"authentication-config={{config_status}} hosts={{hosts_status}}")
"""
out_script.write_text(script, encoding="utf-8")
PY
}

if [[ "${MODE}" == "render" ]]; then
	render_auth_config "${AUTH_CONFIG_SRC}" "${RENDER_CA_FILE}"
	exit 0
fi

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

if [[ "${MODE}" == "apply" ]]; then
	cluster_ip="$("${KUBECTL}" -n "${EDGE_NAMESPACE}" get svc "${EDGE_SERVICE}" -o jsonpath='{.spec.clusterIP}')"
	if [[ -z "${cluster_ip}" || "${cluster_ip}" == "None" ]]; then
		echo "failed to read ClusterIP for ${EDGE_NAMESPACE}/${EDGE_SERVICE}" >&2
		exit 1
	fi
	"${KUBECTL}" get clustertrustbundle "${TRUST_BUNDLE_NAME}" -o jsonpath='{.spec.trustBundle}' >"${tmp}/ca.pem"
	if [[ ! -s "${tmp}/ca.pem" ]]; then
		echo "failed to read trustBundle from ClusterTrustBundle/${TRUST_BUNDLE_NAME}" >&2
		exit 1
	fi
	render_auth_config "${AUTH_CONFIG_SRC}" "${tmp}/ca.pem" >"${tmp}/authentication-config.yaml"
	build_remote_script "${tmp}/apply.py" "${tmp}/authentication-config.yaml" "${cluster_ip}"
else
	build_remote_script "${tmp}/apply.py" "${AUTH_CONFIG_SRC}" ""
fi

if [[ -z "${NODES}" ]]; then
	NODES="$("${KUBECTL}" get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[*].metadata.name}')"
fi
read -r -a TARGET_NODES <<<"${NODES}"
if [[ ${#TARGET_NODES[@]} -eq 0 ]]; then
	echo "no target control-plane nodes found (set NODES explicitly or check KUBECONFIG)" >&2
	exit 1
fi
for node in "${TARGET_NODES[@]}"; do
	status="$("${SSH}" "${node}" sudo python3 - <"${tmp}/apply.py")"
	echo "${node}: ${status}"
done
