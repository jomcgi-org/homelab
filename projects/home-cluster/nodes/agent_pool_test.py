"""Agent nodes (Joe, 2026-12-03, README "Agent nodes"): the joining servers
register with the agent label, and the first server does not."""

import re
from pathlib import Path

import yaml

HERE = Path(__file__).parent
LABEL = "factory.jomcgi.dev/agents=true"
DROP_IN = "/etc/rancher/k3s/config.yaml.d/50-agent-pool.yaml"


def test_the_drop_in_sets_only_the_agent_label():
    assert yaml.safe_load((HERE / "k3s-agent-pool.yaml").read_text()) == {
        "node-label": [LABEL]
    }
    # The shared config sets no node label, so the drop-in is the only one.
    assert "node-label" not in yaml.safe_load((HERE / "k3s-config.yaml").read_text())


def test_install_writes_the_drop_in_only_on_an_agent_node():
    script = (HERE / "install-node.sh").read_text()
    assert (
        f'if [[ "${{FACTORY_AGENT_NODE:-false}}" == true ]]; then\n'
        f'\tinstall -m 0600 "${{HERE}}/k3s-agent-pool.yaml" {DROP_IN}\n'
        f"else\n\trm -f {DROP_IN}\nfi"
    ) in script
    # Before the k3s install, which restarts k3s.
    assert script.index(DROP_IN) < script.index('sh "${tmp}/install.sh" server')


def test_bootstrap_labels_the_joining_servers_only():
    script = (HERE / "bootstrap-nodes.sh").read_text()
    assert ",k3s-agent-pool.yaml," in script
    (first,) = re.findall(r"run_install \"\$\{FIRST\}\" '([^']*)'", script)
    assert "FACTORY_AGENT_NODE=false" in first
    assert "FACTORY_AGENT_NODE=true bash /tmp/factory-node/install-node.sh join" in (
        script
    )
