#!/usr/bin/env bash
# Callers resolve the base; this runner owns only guard order and arguments.
set -euo pipefail
if [[ $# -ne 2 || -z "$1" || -z "$2" ]]; then
	echo "usage: ratchets.sh base head" >&2
	exit 2
fi
bash bazel/tools/git/check-commit-msg-ascii.sh --all "$1" "$2"
python3 ./bazel/tools/ci/check_state_machines.py
python3 ./bazel/tools/ci/chart_version_guard.py "$1" "$2"
python3 ./bazel/tools/ci/source_ratchet.py "$1" "$2"
if [[ -d projects/home-cluster/nodes ]]; then
	bash bazel/tools/ci/factory-node-controls.sh
fi
if [[ -d projects/home-cluster/platform/grafana ]]; then
	python3 bazel/tools/ci/dashboard_metrics.py
fi
