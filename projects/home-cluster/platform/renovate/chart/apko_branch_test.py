# invariant: HOME-2226-1
"""Run the weekly lock job on a local repository with a fake GitHub API."""

import json
import os
import shutil
import subprocess
from pathlib import Path

import pytest
import yaml

CHART = Path(__file__).resolve().parent
RENOVATE_CONFIG = CHART.parents[4] / "renovate.json"
REPOSITORY = "https://github.com/jomcgi-org/homelab.git"
APP = ("app[bot]", "app@example.org")
PERSON = ("person", "person@example.org")

# Bazel reads the generated module file first, and git does not track that file.
# A person's push can arrive while Bazel runs.
BAZEL = """#!/bin/bash
set -euo pipefail
cat bazel/generated.MODULE.bazel
echo "$LOCKS" >"${!#%.yaml}.lock.json"
eval "$DURING"
"""
NODE = """#!/bin/bash
exec "$NODE" --import "$GITHUB" "$@"
"""

# The part of the GitHub API that the publisher uses. PULLS lists the open PRs.
GITHUB = """
import {readFileSync, writeFileSync} from "node:fs";
globalThis.fetch = async (url, {method, body}) => {
  const {pathname, searchParams} = new URL(url);
  const pulls = JSON.parse(readFileSync(process.env.PULLS, "utf8"));
  let result = [];
  if (pathname === "/graphql") {
    result = {data: {node: {autoMergeRequest: null, mergeQueueEntry: null}}};
  } else if (pathname.endsWith("/pulls") && method === "POST") {
    result = {...JSON.parse(body), user: {type: "Bot"}, labels: [], assignees: []};
    writeFileSync(process.env.PULLS, JSON.stringify([...pulls, result]));
  } else if (pathname.endsWith("/pulls")) {
    result = pulls.filter(({head}) => searchParams.get("head") === `jomcgi-org:${head}`);
  }
  return {ok: true, json: async () => result};
};
"""


def write(path, body):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(body)
    path.chmod(0o755)


class Job:
    """The weekly job, its repository and the clone of a person."""

    def __init__(self, directory):
        self.directory = directory
        self.origin = directory / "origin.git"
        self.person = directory / "person"
        self.pulls = directory / "pulls.json"
        self.pulls.write_text("[]")
        self.attempts = 0
        rendered = subprocess.check_output(
            [
                os.environ.get("HELM_BIN", "helm"),
                "template",
                "renovate",
                CHART,
                "--values",
                CHART / "values-factory.yaml",
            ],
            text=True,
        )
        (self.data,) = (
            doc["data"]
            for doc in yaml.safe_load_all(rendered)
            if doc["kind"] == "ConfigMap"
        )
        for name, body in {
            "bin/bazel": BAZEL,
            "bin/node": NODE,
            "github.mjs": GITHUB,
            "scripts/pull-request.mjs": self.data["pull-request.mjs"],
            "token/token": "token",
            "token/git-author": f"{APP[0]} <{APP[1]}>",
        }.items():
            write(directory / name, body)

        self.git("init", "--bare", "--initial-branch=main", self.origin)
        self.git("clone", self.origin, self.person)
        for name, body in {
            "projects/app/apko.yaml": "contents: {}\n",
            "projects/app/apko.lock.json": "old\n",
            "bazel/sync/bazel-sync": "#!/bin/sh\ntouch bazel/generated.MODULE.bazel\n",
            "bazel/tools/format/run-generators.sh": "#!/bin/sh\n",
            ".gitignore": "generated.MODULE.bazel\n",
        }.items():
            write(self.person / name, body)
        self.git("-C", self.person, "add", ".")
        self.git("-C", self.person, "commit", "--message=main")
        self.git("-C", self.person, "push", "origin", "HEAD:main")

    def git(self, *command):
        name, email = PERSON
        env = dict(
            os.environ,
            GIT_AUTHOR_NAME=name,
            GIT_AUTHOR_EMAIL=email,
            GIT_COMMITTER_NAME=name,
            GIT_COMMITTER_EMAIL=email,
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
        )
        return subprocess.check_output(["git", *command], env=env, text=True).strip()

    def run(self, locks, during=""):
        """Make one attempt. Each attempt is a new Pod with an empty /tmp."""
        self.attempts += 1
        workspace = self.directory / f"attempt-{self.attempts}"
        workspace.mkdir()
        script = (
            self.data["maintain.sh"]
            .replace("/tmp/", f"{workspace}/")
            .replace("/var/run/renovate-token/", f"{self.directory}/token/")
            .replace("/opt/renovate-apko/", f"{self.directory}/scripts/")
        )
        env = dict(
            os.environ,
            PATH=f"{self.directory}/bin{os.pathsep}{os.environ['PATH']}",
            HOME=str(workspace / "home"),
            GIT_CONFIG_NOSYSTEM="1",
            GIT_CONFIG_COUNT="1",
            GIT_CONFIG_KEY_0=f"url.file://{self.origin}.insteadOf",
            GIT_CONFIG_VALUE_0=REPOSITORY,
            NODE=str(Path(shutil.which(os.environ.get("NODE_BIN", "node"))).resolve()),
            GITHUB=str(self.directory / "github.mjs"),
            PULLS=str(self.pulls),
            LOCKS=locks,
            DURING=during,
        )
        return subprocess.run(
            ["bash", "-c", script], env=env, capture_output=True, text=True, timeout=60
        )

    def branch(self):
        """The head branch of the only open PR."""
        (pull,) = json.loads(self.pulls.read_text())
        return pull["head"]

    def head(self, revision):
        return self.git("-C", self.origin, "rev-parse", revision)

    def locks(self, branch):
        return self.git(
            "-C", self.origin, "show", f"{branch}:projects/app/apko.lock.json"
        )

    def commit(self, revision, *options):
        """Commit as the person on top of revision, in their clone only."""
        self.git("-C", self.person, "fetch", "origin", revision)
        self.git("-C", self.person, "checkout", "--detach", "FETCH_HEAD")
        self.git(
            "-C", self.person, "commit", "--allow-empty", "--message=fix", *options
        )
        return self.git("-C", self.person, "rev-parse", "HEAD")

    def push(self, branch):
        """The command that pushes the person's commit."""
        return f"git -C {self.person} push --force origin HEAD:refs/heads/{branch}"


@pytest.fixture
def job(tmp_path):
    job = Job(tmp_path)
    result = job.run("first")
    assert result.returncode == 0, result.stderr
    assert job.locks(job.branch()) == "first"
    return job


def test_the_job_replaces_its_own_commit(job):
    result = job.run("second")
    assert result.returncode == 0, result.stderr
    branch = job.branch()
    assert job.locks(branch) == "second"
    assert job.head(f"{branch}^") == job.head("main")


@pytest.mark.parametrize("options", [[], ["--amend"]], ids=["new", "amended"])
def test_a_commit_that_arrives_during_the_run_stays(job, options):
    branch = job.branch()
    commit = job.commit(branch, *options)
    result = job.run("second", during=job.push(branch))
    assert result.returncode != 0
    assert "stale info" in result.stderr
    assert job.head(branch) == commit

    # Kubernetes starts the Pod again, and the schedule does so each week.
    result = job.run("third")
    assert result.returncode == 0, result.stderr
    assert f"Preserving {branch}" in result.stdout
    assert job.head(branch) == commit


def test_a_branch_that_appears_during_the_run_stays(job):
    branch = job.branch()
    job.git("-C", job.origin, "branch", "--delete", "--force", branch)
    job.pulls.write_text("[]")
    commit = job.commit("main")
    result = job.run("second", during=job.push(branch))
    assert result.returncode != 0
    assert "stale info" in result.stderr
    assert job.head(branch) == commit


def test_renovate_does_not_own_the_branch(job):
    """Renovate deletes a branch that has its prefix but no update."""
    config = json.loads(RENOVATE_CONFIG.read_text())
    assert not job.branch().startswith(config.get("branchPrefix", "renovate/"))
