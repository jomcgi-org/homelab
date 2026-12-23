"""A stand-in for ssh, scp, sleep and kubectl, with simulated k3s nodes.

bootstrap_nodes_test.py runs this file in the place of each, with its name as the
first argument. FAKE_STATE names a JSON file with the nodes, and each call
moves its clock. The model keeps what a rerun of the bootstrap depends on:

- The API of a server answers while its etcd member runs and has a quorum in its
  cluster. A dedicated agent has neither: only its address is set.
- An install stops k3s, starts it again, and returns when the API answers. The
  API can need more time until /readyz is ok. Without a quorum, k3s blocks the
  installation for 15 minutes.
- The kubelet reports later, and then every ten seconds. Until then the Node
  shows its old Ready condition, and that turns Unknown 50 seconds after the
  old kubelet stopped.
"""

import json
import os
from pathlib import Path
import re
import shlex
import sys
import time

path = Path(os.environ["FAKE_STATE"])
state = json.loads(path.read_text())
servers = state["servers"]
NODE_FILES = "/tmp/factory-node"
# The token comes over stdin, and only an export gives it to the script.
TOKEN_FROM_STDIN = "sudo bash -c 'read -r K3S_TOKEN && export K3S_TOKEN && "
COMMANDS = {
    "init": r"sudo FACTORY_AGENT_NODE=false bash {script} init",
    "join": TOKEN_FROM_STDIN + r"FACTORY_AGENT_NODE=true bash {script} join {url}'",
    "agent": TOKEN_FROM_STDIN
    + r"FACTORY_AGENT_NODE=(true|false) FACTORY_STORAGE_NODE=(true|false) "
    r"bash {script} agent {url}'",
}
READY = (
    'jsonpath={range .status.conditions[?(@.type=="Ready")]}'
    "{.status} {.lastHeartbeatTime}{end}"
)
ADDRESSES = 'jsonpath={.items[*].status.addresses[?(@.type=="InternalIP")].address}'
SERVER_LABEL = "node-role.kubernetes.io/control-plane"
UNIT = {False: "k3s", True: "k3s-agent"}
POOLS = ["AGENT", "STORAGE"]
ETCD = "/var/lib/rancher/k3s/server/db/etcd"


def finish(code=0, out=""):
    path.write_text(json.dumps(state))
    sys.stdout.write(out)
    sys.exit(code)


def fail(message, code=1):
    sys.stderr.write(message + "\n")
    finish(code)


def quorum(cluster, without=None):
    members = [n for n, s in servers.items() if s["etcd"] and s["cluster"] == cluster]
    up = [n for n in members if servers[n]["up"] and n != without]
    return 2 * len(up) > len(members) + state["lost_members"].get(cluster, 0)


def works(name):
    server = servers[name]
    return server["etcd"] and server["up"] and quorum(server["cluster"])


def healthy(name):
    server = servers[name]
    ready = (server["started"] or 0) + (server["boot"] or 0) + server["unready"]
    return works(name) and not server["mute"] and state["clock"] >= ready


def condition(name):
    """The Ready condition of a Node: its status and its last heartbeat."""
    server = servers[name]
    reports = [report for report in server["reports"] if report[0] <= state["clock"]]
    if not reports:
        return None
    at, status = reports[-1]
    stopped = server["stopped"]
    if stopped is None or stopped < at:
        return status, at + (state["clock"] - at) // 10 * 10
    if state["clock"] > stopped + 50:
        status = "Unknown"
    return status, at + (stopped - at) // 10 * 10


def recovered(name):
    """The node works, and its kubelet said so after the last start."""
    server, seen = servers[name], condition(name)
    if not seen or not (healthy(name) or server["address"]):
        return False
    status, at = seen
    return (status == "True" or not state["cilium"]) and at >= server["started"]


def install(name, mode, command):
    server = servers[name]
    expected = COMMANDS[mode].format(
        script=f"{NODE_FILES}/install-node.sh",
        url=f"https://{state['address']}:6443",
    )
    assert re.fullmatch(expected, command), command
    assert state["copied"].pop(name), "the node has no files"
    state["installs"].append(
        {
            "server": name,
            "mode": mode,
            "worked": works(name),
            "keeps_quorum": quorum(server["cluster"], without=name),
            "recovered": [n for n in servers if n != name and recovered(n)],
            "peers": state["peers"].pop(name),
            "pools": [p for p in POOLS if f"FACTORY_{p}_NODE=true " in command],
        }
    )
    is_agent = server["address"] is not None
    assert is_agent == (mode == "agent")
    if mode != "init":
        assert sys.stdin.readline().strip() == f"{mode}-token"
        assert server["etcd"] or works(state["first"])
    if server["refuses"]:
        fail("install-node.sh stopped before it changed k3s")
    if not server["etcd"]:
        # Without data, init starts a cluster of its own.
        first = servers[state["first"]]["cluster"]
        server.update(etcd=not is_agent, cluster=name if mode == "init" else first)
    state["clock"] += 20
    if server["up"]:
        server["stopped"] = state["clock"]
    server.update(started=state["clock"], up=False)
    if server["boot"] is None:
        fail(f"Job for {UNIT[is_agent]}.service failed")
    server.update(up=True, mute=False)
    if not is_agent and not works(name):
        state["clock"] += 900
        fail("Job for k3s.service failed: no etcd leader")
    state["clock"] += server["boot"]
    if server["report"] is not None:
        at = state["clock"] + server["report"]
        ready = "True" if state["cilium"] else "False"
        server["reports"] += [[at, "False"], [at + server["settle"], ready]]
    finish()


def remote_kubectl(name, args):
    state["calls"] += 1
    server = servers[name]
    if not works(name) or server["mute"] or state["calls"] in state["refused"]:
        fail("The connection to the server was refused")
    if name == state["election"]:
        state["election_ends"] = state["election_ends"] or state["clock"] + 9
        if state["clock"] < state["election_ends"]:
            fail("etcdserver: leader changed")
    if args == ["get", "--raw", "/readyz"]:
        finish(out="ok") if healthy(name) else fail("readyz check failed")
    if args == ["get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}"]:
        finish(out=f"uid-of-{server['cluster']}")
    lookup = ["--ignore-not-found", "-o", "name"]
    if args == ["-n", "kube-system", "get", "ds/cilium", *lookup]:
        if state["refused_lookups"]:
            state["refused_lookups"] -= 1
            fail("etcdserver: leader changed")
        finish(out="daemonset.apps/cilium\n" if state["cilium"] else "")
    if args[:2] == ["get", "nodes"]:
        nodes = {
            n: s["address"]
            for n, s in servers.items()
            if condition(n) and s["cluster"] == server["cluster"]
        }
        if args[2:] == ["-l", SERVER_LABEL, "-o", "name"]:
            finish(out="".join(f"node/{n}\n" for n, ip in nodes.items() if not ip))
        assert args[2:] == ["-l", f"!{SERVER_LABEL}", "-o", ADDRESSES], args
        finish(out=" ".join(f"{ip} 2001:db8::1" for ip in nodes.values() if ip))
    assert args[:2] == ["get", "node"], args
    node, seen = args[2], condition(args[2])
    if args[3:] == lookup:
        finish(out=f"node/{node}\n" if seen else "")
    assert args[3:] == ["-o", READY], args
    if not seen:
        fail("not found")
    if servers[node]["dies"] and recovered(node):
        servers[node].update(up=False, stopped=state["clock"])
    at = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(seen[1]))
    finish(out=f"{seen[0]} {at}")


def ssh(args):
    if args[0] == "-G":
        finish(out=f"user example\nhostname {servers[args[1]]['address']}\n")
    if args[0] == "-n":
        args = args[1:]
        sys.stdin = open(os.devnull)
    name, command = args[0], " ".join(args[1:])
    if name == state["no_power"]:
        fail("connect: No route to host", 255)
    if command.startswith(f"rm -rf {NODE_FILES}"):
        state["peers"].pop(name, None)
        state["copied"][name] = False
        finish()
    if command == f"cat >{NODE_FILES}/extra-node-ips":
        state["peers"][name] = sys.stdin.read()
        finish()
    for mode in ("init", "join", "agent"):
        if f"{NODE_FILES}/install-node.sh {mode}" in command:
            install(name, mode, command)
    if command.startswith("sudo k3s kubectl "):
        remote_kubectl(name, shlex.split(command)[3:])
    server = servers[name]
    unit = UNIT[server["address"] is not None]
    if command == (
        f"systemctl show --timestamp=unix -p ExecMainStartTimestamp --value {unit}"
    ):
        finish(out=f"@{server['started']}\n")
    if command == f"systemctl show -p ActiveState --value {unit}":
        finish(out=server["unit"] or ("active\n" if server["up"] else "inactive\n"))
    if data := re.fullmatch(
        f"sudo test ! -d {ETCD}(/member/wal)? \\|\\| echo etcd", command
    ):
        exists = server["etcd"] or (server["leftover"] and not data[1])
        finish(out="etcd\n" if exists else "")
    if command == "sudo cat /var/lib/rancher/k3s/server/token":
        finish(out="join-token\n") if server["etcd"] else fail("No such file")
    if command.startswith("sudo k3s token create --ttl 1h "):
        finish(out="agent-token\n") if works(name) else fail("no answer")
    if command == "sudo cat /etc/rancher/k3s/k3s.yaml":
        if state["copy_breaks"]:
            sys.stdout.write(state["kubeconfig"][:40])
            fail("Connection closed", 255)
        finish(out=state["kubeconfig"])
    sys.exit(f"unexpected command on {name}: {command}")


def kubectl(args):
    config = Path(os.environ["KUBECONFIG"]).read_text()
    works = state["kubeconfig_works"] and state["address"] in config
    if args == ["get", "nodes", "-o", "wide"] and works:
        finish()
    internal_auth = (
        ["get", "clustertrustbundle", "factory-auth-internal"],
        ["-n", "edge", "get", "svc", "edge-proxy"],
    )
    if args in internal_auth and internal_auth.index(args) in state["internal_auth"]:
        finish()
    fail("no answer")


tool, args = sys.argv[1], sys.argv[2:]
state["clock"] += int(args[0]) if tool == "sleep" else 1
if tool in ("ssh", "scp"):
    options = []
    while args[0] == "-o":
        options.append(args[1])
        args = args[2:]
    # Without these, a node that freezes holds the run for hours.
    assert {"ServerAliveInterval=15", "ServerAliveCountMax=8"} <= set(options)
if tool == "ssh":
    ssh(args)
elif tool == "scp":
    node, folder = args[-1].split(":")
    assert folder == f"{NODE_FILES}/"
    if node == state["disk_full"]:
        fail("scp: write remote: No space left on device")
    state["copied"][node] = any(arg.endswith("/install-node.sh") for arg in args)
elif tool == "kubectl":
    kubectl(args)
finish()
