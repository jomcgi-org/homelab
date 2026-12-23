"""Run bootstrap-nodes.sh against the simulated nodes of fake_servers.py.

etcd loses its quorum when two of three servers are down. Thus a working server
may restart only while the other two work, in the same cluster.
"""

import json
import os
from pathlib import Path
import random
import shutil
import subprocess
import sys
from types import SimpleNamespace

import pytest

HERE = Path(__file__).parent
FIRST, *JOINERS = SERVERS = ["server-a", "server-b", "server-c"]
ORDER = [("server-a", "init"), ("server-b", "join"), ("server-c", "join")]
AGENTS = [("agent-a", "agent"), ("agent-b", "agent"), ("storage-a", "agent")]
ADDRESS = "198.51.100.10"
NOW = 1_800_000_000
KUBECONFIG = """apiVersion: v1
clusters:
- cluster:
    server: https://127.0.0.1:6443
  name: default
current-context: default
"""

# After a start, k3s needs "boot" seconds until the API answers, and "unready"
# more until /readyz is ok. The kubelet reports "report" seconds after the boot,
# and is Ready after "settle" more. None: never. The API of a "mute" server does
# not answer until an install, while its etcd member works. A failed join leaves
# an etcd directory without data ("leftover"). An install that "refuses" stops
# before it changes k3s. "unit" is the state of k3s in systemd, when it is
# neither active nor inactive.
WORKING = {
    "etcd": True,
    "leftover": False,
    "cluster": "old",
    "up": True,
    "mute": False,
    "started": NOW - 90000,
    "stopped": None,
    "reports": [[NOW - 200, "True"]],
    "boot": 40,
    "unready": 0,
    "report": 3,
    "settle": 6,
    "dies": False,
    "refuses": False,
    "unit": None,
    "address": None,
}
DOWN = {**WORKING, "up": False, "stopped": NOW - 100}
MUTE = {**WORKING, "mute": True}
EMPTY = {**WORKING, "etcd": False, "up": False, "started": None, "reports": []}
OLD_AGENT = {**WORKING, "etcd": False, "address": "198.51.100.21"}
NEW_AGENT = {**EMPTY, "address": "198.51.100.22"}
STORAGE = {**OLD_AGENT, "address": "198.51.100.23"}


@pytest.fixture
def kubeconfig(tmp_path):
    return tmp_path / "kube" / "factory.yaml"


@pytest.fixture
def bootstrap(tmp_path, kubeconfig):
    script = shutil.copy(HERE / "bootstrap-nodes.sh", tmp_path)
    synced = tmp_path / "synced"
    (tmp_path / "sync-internal-auth.sh").write_text(
        'echo "${NODES} with $(grep server: "${KUBECONFIG}")" >"${HOME}/synced"\n'
    )
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    for name in ("ssh", "scp", "sleep", "kubectl"):
        tool = bin_dir / name
        tool.write_text(
            f'#!/bin/sh\nexec "{sys.executable}" -IS "{HERE}/fake_servers.py" {name} "$@"\n'
        )
        tool.chmod(0o755)
    path = tmp_path / "state.json"
    env = {
        **os.environ,
        "PATH": f"{bin_dir}:{os.environ['PATH']}",
        "HOME": str(tmp_path),
        "FAKE_STATE": str(path),
        "FIRST": FIRST,
        "FIRST_IP": ADDRESS,
        "KUBECONFIG_OUT": str(kubeconfig),
    }

    def run(servers=(), agents=(), storage=(), skipped=(), joiners=JOINERS, **options):
        joined = dict(agents) | dict(storage) | dict(skipped)
        state = {
            "servers": {name: WORKING for name in SERVERS} | dict(servers) | joined,
            "clock": NOW,
            "first": FIRST,
            "address": ADDRESS,
            "peers": {},
            "copied": {},
            "disk_full": None,
            "kubeconfig": KUBECONFIG,
            "copy_breaks": False,
            "kubeconfig_works": True,
            "cilium": True,
            "no_power": None,
            "calls": 0,
            "refused": [],
            "refused_lookups": 0,
            "lost_members": {},
            "internal_auth": [],
            "election": None,
            "election_ends": None,
            "installs": [],
        }
        path.write_text(json.dumps(state | options))
        result = subprocess.run(
            ["bash", script],
            env={
                **env,
                "JOINERS": " ".join(joiners),
                "AGENTS": " ".join(agents),
                "STORAGE_NODES": " ".join(storage),
            },
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
        )
        installs = json.loads(path.read_text())["installs"]
        # The address of each dedicated node, also of one that the run skips.
        peers = {node["address"] for node in joined.values()}
        for index, install in enumerate(installs):
            # Each node that this run changed works again before the next change.
            needed = {before["server"] for before in installs[:index]}
            if install["worked"]:
                needed |= set(SERVERS) - {install["server"]}
                assert install["keeps_quorum"], install
            assert needed <= set(install["recovered"]), install
            assert set(install["peers"].replace(",", " ").split()) == peers
            # The first server runs no agent workloads, a storage node neither.
            pool = "STORAGE" if install["server"] in storage else "AGENT"
            assert install["pools"] == [pool] * (install["server"] != FIRST)
        return SimpleNamespace(
            code=result.returncode,
            stderr=result.stderr,
            installs=[(i["server"], i["mode"]) for i in installs],
            synced=synced.read_text() if synced.exists() else None,
        )

    return run


def test_a_rerun_restarts_the_servers_one_at_a_time(bootstrap, kubeconfig):
    result = bootstrap()
    assert result.code == 0, result.stderr
    assert result.installs == ORDER
    assert kubeconfig.stat().st_mode & 0o777 == 0o600
    assert kubeconfig.read_text() == KUBECONFIG.replace("127.0.0.1", ADDRESS).replace(
        ": default\n", ": factory\n"
    )


def test_a_first_install_needs_no_network_plugin(bootstrap):
    servers = {name: EMPTY for name in SERVERS}
    result = bootstrap(servers, {"agent-a": NEW_AGENT}, cilium=False)
    assert result.code == 0, result.stderr
    assert "the next firewall admits only the agents that this run" in result.stderr
    assert result.installs == ORDER + AGENTS[:1]


def test_a_first_install_needs_each_node_in_the_cluster(bootstrap):
    servers = {name: EMPTY for name in SERVERS}
    agents = {"agent-a": {**NEW_AGENT, "report": None}, "agent-b": NEW_AGENT}
    result = bootstrap(servers, agents, cilium=False)
    assert result.code != 0
    assert "agent-a did not come back" in result.stderr
    assert result.installs == ORDER + AGENTS[:1]


def test_a_short_leader_election_does_not_mean_down(bootstrap):
    result = bootstrap(election="server-c")
    assert result.code == 0, result.stderr
    assert result.installs == ORDER


def test_agents_and_storage_nodes_follow_one_at_a_time(bootstrap):
    agents = {"agent-a": OLD_AGENT, "agent-b": NEW_AGENT}
    result = bootstrap(agents=agents, storage={"storage-a": STORAGE})
    assert result.code == 0, result.stderr
    assert result.installs == ORDER + AGENTS


# A leader election can refuse two requests in a row.
@pytest.mark.parametrize(
    "servers, refused", [({}, []), ({}, [7, 8]), ({"server-c": DOWN}, [])]
)
def test_the_firewalls_keep_the_agents_that_a_run_skips(bootstrap, servers, refused):
    skipped = {"agent-a": OLD_AGENT, "storage-a": STORAGE}
    result = bootstrap(servers, {"agent-b": NEW_AGENT}, (), skipped, refused=refused)
    assert result.code == 0, result.stderr
    assert sorted(result.installs) == sorted(ORDER + AGENTS[1:2])


def test_the_firewalls_do_not_lose_an_agent_when_no_server_can_name_it(bootstrap):
    result = bootstrap(skipped={"agent-a": OLD_AGENT}, refused=[7, 8, 9])
    assert result.code != 0
    assert "server-c stopped answering" in result.stderr
    assert result.installs == []


@pytest.mark.parametrize("server_b, first", [(WORKING, []), (DOWN, ORDER[1:2])])
def test_the_quorum_counts_a_server_that_the_run_leaves_out(bootstrap, server_b, first):
    """The API answers, and names server-c, only after server-b is back."""
    servers = {"server-b": server_b, "server-c": DOWN}
    result = bootstrap(servers, joiners=["server-b"])
    assert result.code != 0
    assert "server-c is a server of this cluster, but JOINERS" in result.stderr
    assert result.installs == first


def test_an_agent_that_is_off_keeps_nothing_from_the_servers(bootstrap, kubeconfig):
    options = {"no_power": "agent-a", "internal_auth": [0, 1]}
    result = bootstrap(agents={"agent-a": OLD_AGENT}, **options)
    assert result.code != 0
    assert "No route to host" in result.stderr
    assert result.installs == ORDER
    assert kubeconfig.exists()
    assert result.synced == (
        f"server-a server-b server-c with     server: https://{ADDRESS}:6443\n"
    )


@pytest.mark.parametrize("present", [[], [0], [1]])
def test_the_internal_ca_waits_for_the_edge(bootstrap, present):
    result = bootstrap(internal_auth=present)
    assert result.code == 0, result.stderr
    assert result.synced is None


@pytest.mark.parametrize("pool", ["agents", "storage"])
@pytest.mark.parametrize(
    "fault, message",
    [
        ({"report": None}, "agent-a did not come back"),
        ({"refuses": True}, "install-node.sh stopped before it changed k3s"),
    ],
)
def test_a_dedicated_node_that_does_not_come_back_stops_the_run(
    bootstrap, pool, fault, message
):
    nodes = {"agent-a": OLD_AGENT | fault, "agent-b": NEW_AGENT}
    result = bootstrap(**{pool: nodes})
    assert result.code != 0
    assert message in result.stderr
    assert result.installs == ORDER + AGENTS[:1]


def test_a_node_that_cannot_take_the_files_stops_the_run(bootstrap):
    result = bootstrap(disk_full="server-b")
    assert result.code != 0
    assert "No space left on device" in result.stderr
    assert result.installs == ORDER[:1]


def test_an_agent_without_an_address_changes_nothing(bootstrap):
    result = bootstrap(agents={"agent-a": {**OLD_AGENT, "address": "agent-a"}})
    assert result.code != 0
    assert "agent-a SSH HostName (agent-a) is not an IPv4 address" in result.stderr
    assert result.installs == []


def test_a_slow_start_of_the_api_does_not_mean_down(bootstrap):
    result = bootstrap({name: {**WORKING, "unready": 60} for name in SERVERS})
    assert result.code == 0, result.stderr
    assert result.installs == ORDER


def test_a_refused_lookup_is_not_a_first_install(bootstrap):
    slow = {**WORKING, "report": 30, "settle": 40}
    result = bootstrap({name: slow for name in SERVERS}, refused_lookups=2)
    assert result.code == 0, result.stderr
    assert result.installs == ORDER


@pytest.mark.parametrize("server", SERVERS)
def test_a_server_that_is_down_goes_first(bootstrap, server):
    result = bootstrap({server: DOWN})
    assert result.code == 0, result.stderr
    assert result.installs == sorted(ORDER, key=lambda install: install[0] != server)


@pytest.mark.parametrize(
    "fault, message",
    [
        ({"boot": None}, "k3s.service failed"),
        # Its Node stays Ready for 50 seconds, but no kubelet reports.
        ({"report": None}, "server-a did not come back"),
        ({"dies": True}, "server-a is down again"),
        # The old k3s still runs, so the node looks well.
        ({"refuses": True}, "install-node.sh stopped before it changed k3s"),
    ],
)
def test_a_server_that_does_not_come_back_stops_the_run(bootstrap, fault, message):
    result = bootstrap({FIRST: WORKING | fault})
    assert result.code != 0
    assert message in result.stderr
    assert result.installs == ORDER[:1]


def test_the_last_server_must_keep_working_too(bootstrap):
    last = {"server-c": {**WORKING, "dies": True}}
    result = bootstrap(last, agents={"agent-a": OLD_AGENT})
    assert result.code != 0
    assert "server-c is down again" in result.stderr
    assert result.installs == ORDER


def test_a_server_without_power_stops_the_run(bootstrap):
    result = bootstrap({"server-c": DOWN}, no_power="server-c")
    assert result.code != 0
    assert "No route to host" in result.stderr
    assert result.installs == []


def test_a_server_without_power_does_not_hide_one_that_is_stopped(bootstrap):
    result = bootstrap({"server-b": DOWN, "server-c": DOWN}, no_power="server-b")
    assert result.code != 0
    assert "No route to host" in result.stderr
    assert result.installs == ORDER[2:]


@pytest.mark.parametrize(
    "others",
    [
        {"server-b": WORKING, "server-c": DOWN},
        # An API that fails a few checks does not mean that the member is down.
        {"server-b": MUTE, "server-c": DOWN},
        {"server-b": MUTE, "server-c": {**DOWN, "unit": "failed\n"}},
        # systemd starts server-b again in a moment.
        {"server-b": {**DOWN, "unit": "activating\n"}, "server-c": DOWN},
    ],
)
def test_a_server_that_runs_does_not_go_before_one_that_is_off(bootstrap, others):
    result = bootstrap(others, refused=[1, 2, 3])
    assert result.code == 0, result.stderr
    assert result.installs[0] == ("server-c", "join")
    assert sorted(result.installs) == ORDER


def test_servers_that_run_behind_a_mute_api_stay_as_they_are(bootstrap):
    result = bootstrap({"server-a": MUTE, "server-c": MUTE})
    assert result.code != 0
    assert "server-a server-c: the API does not answer, and k3s is" in result.stderr
    assert result.installs == []


def test_a_first_server_in_a_cluster_of_its_own_stops_the_run(bootstrap, kubeconfig):
    """k3s starts that cluster by itself when only its etcd data is lost."""
    alone = {**WORKING, "cluster": "new"}
    result = bootstrap({FIRST: alone}, lost_members={"old": 1})
    assert result.code != 0
    assert "server-b answers for another cluster" in result.stderr
    assert result.installs == []
    assert not kubeconfig.exists()


def test_a_server_does_not_join_the_new_cluster_of_the_first_one(bootstrap):
    """The old cluster has no quorum, so only the new one answers."""
    servers = {FIRST: {**WORKING, "cluster": "new"}, "server-b": DOWN}
    result = bootstrap(servers, lost_members={"old": 1})
    assert result.code != 0
    assert "server-b has etcd data, but it is no server of" in result.stderr
    assert result.installs == []


def test_a_server_that_is_off_can_hold_the_only_etcd_data(bootstrap):
    servers = {FIRST: EMPTY, "server-b": DOWN, "server-c": EMPTY}
    result = bootstrap(servers, no_power="server-b")
    assert result.code != 0
    assert "No route to host" in result.stderr
    assert result.installs == []


@pytest.mark.parametrize("leftover", [False, True])
@pytest.mark.parametrize("others", [WORKING, DOWN])
def test_an_empty_first_server_does_not_start_a_second_cluster(
    bootstrap, others, leftover
):
    first = {**EMPTY, "leftover": leftover}
    result = bootstrap({FIRST: first, **{name: others for name in JOINERS}})
    assert result.code != 0
    assert "server-a has no etcd data, but server-b does" in result.stderr
    assert result.installs == []


@pytest.mark.parametrize("fault", [{"copy_breaks": True}, {"kubeconfig_works": False}])
def test_only_a_kubeconfig_that_works_replaces_the_old_one(
    bootstrap, kubeconfig, fault
):
    kubeconfig.parent.mkdir()
    kubeconfig.write_text("old")
    result = bootstrap(**fault)
    assert result.code != 0
    assert result.installs == ORDER
    assert kubeconfig.read_text() == "old"
    assert list(kubeconfig.parent.iterdir()) == [kubeconfig]


@pytest.mark.parametrize("seed", range(8))
def test_a_working_server_restarts_only_while_the_others_work(bootstrap, seed):
    """The bootstrap fixture checks this for each install of each run."""
    rng = random.Random(seed)

    def slow(node):
        most = {"boot": 90, "unready": 40, "report": 30, "settle": 30}
        return node | {key: rng.randint(0, limit) for key, limit in most.items()}

    down = rng.choice([None, *SERVERS])
    servers = {name: slow(DOWN if name == down else WORKING) for name in SERVERS}
    agents = {"agent-a": slow(OLD_AGENT), "agent-b": slow(NEW_AGENT)}
    fault = rng.choice([{}, {}, {"boot": None}, {"report": None}, {"dies": True}])
    servers[rng.choice(SERVERS)].update(fault)
    # One refused request in four never makes a server look down. More can do that.
    noisy = rng.random() < 0.4
    refused = [
        i for i in range(1, 2000) if (noisy or i % 4 == 1) and rng.random() < 0.3
    ]
    result = bootstrap(servers, agents, {"storage-a": slow(STORAGE)}, refused=refused)
    assert len(set(result.installs)) == len(result.installs)
    if result.code == 0:
        assert sorted(result.installs[:3]) == ORDER
        assert result.installs[3:] == AGENTS
    if not fault and not noisy:
        assert result.code == 0, result.stderr
