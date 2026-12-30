"""Guards of the required PR checks: they fail closed on a cold runner, and
they run the exact command that warmed the snapshot."""

import http.server
import json
import os
import re
import subprocess
import threading
import urllib.parse
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).parents[3]
WORKFLOW = ROOT / ".github/workflows/pr-checks.yml"
WARM = ROOT / (
    "projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh/bazel-warm.sh"
)
REMOTE_TEST = ROOT / "bazel/tools/ci/ate-remote-test.sh"


@pytest.fixture(scope="module")
def jobs():
    return yaml.safe_load(WORKFLOW.read_text())["jobs"]


def step_by_name(job, name):
    (step,) = [s for s in job["steps"] if s["name"] == name]
    return step


def run_step(tmp_path, step, *, seed, gazelle):
    """Run a step's script on a stand-in for a runner."""
    out_root = tmp_path / "bazel-out"
    out_root.mkdir()
    if seed:
        (out_root / ".seed-commit").write_text("3164e4df789c0eaa9fe1\n")
    binary = tmp_path / "homelab-gazelle"
    if gazelle:
        binary.write_text("#!/bin/sh\n")
        binary.chmod(0o755)
    output, summary = tmp_path / "output", tmp_path / "summary"
    result = subprocess.run(
        ["bash", "-c", step["run"]],
        env={
            "PATH": os.environ["PATH"],
            "BAZEL_OUTPUT_USER_ROOT": str(out_root),
            "BAZEL_WARM_WORKSPACE": str(tmp_path / "ws"),
            "HOMELAB_GAZELLE_BIN": str(binary),
            "NATIVELINK_ENDPOINT": "grpc://localhost:1",
            "GITHUB_OUTPUT": str(output),
            "GITHUB_STEP_SUMMARY": str(summary),
        },
        capture_output=True,
        text=True,
        timeout=60,
    )
    return result, output, summary


def test_warm_runner_passes_seed_verification(jobs, tmp_path):
    state_step = step_by_name(jobs["pr-checks"], "Verify warm seed")
    result, _, summary = run_step(tmp_path, state_step, seed=True, gazelle=True)
    assert result.returncode == 0, result.stderr
    assert "3164e4df789c" in summary.read_text()


COLD = pytest.mark.parametrize(
    ("seed", "gazelle"), [(False, False), (True, False), (False, True)]
)


@COLD
def test_cold_runner_fails_closed(jobs, tmp_path, seed, gazelle):
    state_step = step_by_name(jobs["pr-checks"], "Verify warm seed")
    result, _, summary = run_step(tmp_path, state_step, seed=seed, gazelle=gazelle)
    assert result.returncode == 1
    assert "::error" in result.stdout
    assert "Failing closed" in summary.read_text()


def test_single_required_job_without_continue_on_error(jobs):
    # Required pr-checks runs in a single homelab-bazel-fork job (one 15 GiB
    # restore per PR) with no continue-on-error and no skip-on-cold bypass.
    assert list(jobs) == ["pr-checks"]
    job = jobs["pr-checks"]
    assert job["name"] == "pr-checks"
    assert job["runs-on"] == "homelab-bazel-fork"
    assert not job.get("continue-on-error")
    assert "head.repo.full_name == github.repository" in job["if"]
    state_step, checks_step, upload_step = job["steps"]
    assert state_step["id"] == "state"
    assert checks_step["id"] == "checks"
    assert "if" not in checks_step
    assert not checks_step.get("continue-on-error")
    assert upload_step["uses"].startswith("actions/upload-artifact@")


@COLD
def test_checks_job_fails_on_a_cold_runner(jobs, tmp_path, seed, gazelle):
    checks_step = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )
    result, _, _ = run_step(tmp_path, checks_step, seed=seed, gazelle=gazelle)
    assert result.returncode == 1
    assert "::error" in result.stdout
    assert not (tmp_path / "ws").exists(), "it stops before it touches the workspace"


def test_a_tag_refresh_leaves_what_the_jobs_look_for(jobs):
    warm = WARM.read_text()
    assert 'out_root="${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}"' in warm
    assert '"${target_rev}" >"${out_root}/.seed-commit"' in warm
    assert 'homelab-gazelle" /usr/bin/homelab-gazelle\n' in warm
    for step in jobs["pr-checks"]["steps"]:
        if "run" not in step:
            continue
        assert "${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}" in step["run"]
        assert "${HOMELAB_GAZELLE_BIN:-/usr/bin/homelab-gazelle}" in step["run"]


def bazel_command(tmp_path, text, start, end, vendor_flags=""):
    """Run a part of a script with a stand-in for Bazel, and return its last call."""
    call, bazel = tmp_path / "call", tmp_path / "bazel"
    bazel.write_text(f"#!/bin/sh\nprintf '%s\\n' \"$@\" >'{call}'\n")
    bazel.chmod(0o755)
    part = text[text.index(start) : text.index(end)]
    part = part.replace("/usr/local/bin/bazel", str(bazel))
    part = part.replace("/tmp/warm-bazel", str(tmp_path / "warm-bazel"))
    subprocess.run(
        ["bash", "-euc", f"vendor_flags=({vendor_flags})\n{part}"],
        cwd=tmp_path,
        env={
            "PATH": os.environ["PATH"],
            "endpoint": "grpc://localhost:1",
            "install_base": "/bazel-install",
            "out_root": "/bazel-out",
            "ws": str(ROOT),
            "warm_tmp": str(tmp_path),
            "merge_base": "main",
            "seed_pid": "",
            "INPUT_TARGET": "",
        },
        check=True,
        timeout=60,
    )
    return call.read_text().splitlines()


@pytest.mark.parametrize("vendor", [[], ["--vendor_dir=/bazel-out/.vendor"]])
def test_checks_run_the_command_that_warmed_the_snapshot(jobs, tmp_path, vendor):
    # A different startup option restarts the server and loses its state.
    checks_step = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )
    run, warm = checks_step["run"], WARM.read_text()
    checks = [
        arg
        for arg in bazel_command(tmp_path, run, 'warm_bazel="', "t_test=", *vendor)
        if not arg.startswith("--profile=")
    ]
    assert "test" in checks and "//projects/..." in checks
    assert [arg for arg in checks if "vendor" in arg] == vendor
    assert checks == bazel_command(
        tmp_path, warm, "bazel_cmd=(", "|| warm_rc=", *vendor
    )


def vendor_shim(text):
    """Return the block that links the bazel-deps image into .vendor."""
    (block,) = re.findall(
        r"^( *)(deps_dir=\"\$\{BAZEL_DEPS_DIR:-/bazel-deps\}\"\n.*?^\1fi\n)",
        text,
        re.MULTILINE | re.DOTALL,
    )
    return [line.strip() for line in block[1].splitlines()]


def test_every_warm_runner_has_the_same_vendor_shim(jobs):
    checks = step_by_name(
        jobs["pr-checks"], "Run PR checks on warm gVisor-fork Bazel runner"
    )["run"]
    warm = vendor_shim(WARM.read_text())
    assert vendor_shim(checks) == warm
    assert vendor_shim(REMOTE_TEST.read_text()) == warm


def run_vendor_shim(tmp_path):
    script = "\n".join(vendor_shim(WARM.read_text()))
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", script + '\necho "${vendor_flags[@]}"'],
        env={
            "PATH": os.environ["PATH"],
            "out_root": str(tmp_path / "out"),
            "BAZEL_DEPS_DIR": str(tmp_path / "deps"),
        },
        capture_output=True,
        text=True,
        check=True,
        timeout=60,
    )
    return result.stdout.strip()


def test_vendor_shim_links_the_deps_image(tmp_path):
    deps, vendor = tmp_path / "deps", tmp_path / "out/.vendor"
    for name in ("+ext+repo", "_registries"):
        (deps / name).mkdir(parents=True)
    for name in ("VENDOR.bazel", "@+ext+repo.marker"):
        (deps / name).touch()
    (deps / "bazel-external").symlink_to("/bazel-out/.vendor/bazel-external")
    # What an earlier image and Bazel leave behind.
    vendor.mkdir(parents=True)
    (vendor / "+ext+old").symlink_to(deps / "+ext+old")
    (vendor / "_registries").symlink_to(tmp_path)
    (vendor / "bazel-external").symlink_to(tmp_path / "output-base/external")

    for _ in range(2):
        assert run_vendor_shim(tmp_path) == f"--vendor_dir={vendor}"
        assert {path.name: os.readlink(path) for path in vendor.iterdir()} == {
            "bazel-external": str(tmp_path / "output-base/external"),
            **{
                name: str(deps / name)
                for name in (
                    *("+ext+repo", "@+ext+repo.marker"),
                    *("_registries", "VENDOR.bazel"),
                )
            },
        }


@pytest.mark.parametrize("deps_dir", [False, True])
def test_vendor_shim_does_nothing_without_a_deps_image(tmp_path, deps_dir):
    if deps_dir:
        (tmp_path / "deps/+ext+repo").mkdir(parents=True)
    assert run_vendor_shim(tmp_path) == ""
    assert not (tmp_path / "out").exists()


@pytest.mark.parametrize("vendor", [[], ["--vendor_dir=/bazel out/.vendor"]])
def test_parity_queries_use_the_vendor_directory(jobs, tmp_path, vendor):
    """A query without the flag drops the vendored repositories from Skyframe."""
    run = step_by_name(
        jobs["pr-checks"], "Run PR checks on warm gVisor-fork Bazel runner"
    )["run"]
    wrapper = run[run.index('warm_bazel="') : run.index("# ---- 4. Fast stdlib")]
    call = bazel_command(
        tmp_path,
        wrapper
        + """export WARM_BAZEL_REMOTE_DOWNLOADER=grpc://d WARM_BAZEL_GOPROXY=p
        WARM_BAZEL_DOWNLOADER_CFG=/cfg "${warm_bazel}" query //some:target
        # end""",
        'warm_bazel="',
        "# end",
        *(f"'{flag}'" for flag in vendor),
    )
    assert call[-1] == "//some:target"
    assert [arg for arg in call if "vendor" in arg] == vendor


def test_warm_and_pr_share_sanitized_bazel_client_env(jobs):
    """Both bazel-warm.sh and pr-checks.yml must invoke Bazel with identical
    `env -i` client env vars so Starlark repo rules stay cached across boot."""
    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    warm = WARM.read_text()
    for token in (
        "env -i",
        '"HOME=${out_root}/.warm-home"',
        '"TMPDIR=${out_root}/.warm-tmp"',
        '"GOPATH=${out_root}/.warm-home/go"',
        '"GOCACHE=${out_root}/.warm-home/go-build"',
        '"USER=root"',
        '"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"',
        '"LANG=C.UTF-8"',
    ):
        assert token in warm, f"missing {token!r} in bazel-warm.sh"
        assert token in checks_run, f"missing {token!r} in pr-checks.yml"
    assert ".docker/config.json" not in checks_run


def test_warm_seed_ends_on_the_test_graph():
    """A build with other output flags after the test command drops the warm
    test graph from the snapshot."""
    warm = WARM.read_text()
    commands = re.findall(r'"\$\{bazel_cmd\[@\]\}" (\w+)', warm)
    assert commands == [
        *("shutdown", "build"),
        *("mod", "info"),
        *("test", "test", "info"),
    ]
    call = warm.index("if ! parity_tools_build")
    assert call < warm.index('"${bazel_cmd[@]}" test')


def run_warm_part(tmp_path, start, end, bazel, **env):
    """Run a part of bazel-warm.sh with a stand-in for its Bazel command."""
    warm = WARM.read_text()
    calls, stand_in = tmp_path / "calls", tmp_path / "bazel"
    calls.touch()
    stand_in.write_text(f"#!/bin/bash\necho \"$*\" >>'{calls}'\n{bazel}\n")
    stand_in.chmod(0o755)
    result = subprocess.run(
        [
            "bash",
            "-euo",
            "pipefail",
            "-c",
            f"bazel_cmd=('{stand_in}')\ndownloader_flags=(--repo_env=GOPROXY=x)\n"
            "vendor_flags=(--vendor_dir=/bazel-out/.vendor)\n"
            + warm[warm.index(start) : warm.index(end)]
            + "\necho the script goes on",
        ],
        env={
            "PATH": os.environ["PATH"],
            "out_root": str(tmp_path / "bazel-out"),
            "warm_tmp": str(tmp_path),
            "ws": str(ROOT),
            "endpoint": "grpc://localhost:1",
            **env,
        },
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert result.returncode == 0, result.stderr
    assert result.stdout.endswith("the script goes on\n")
    return result, calls.read_text().splitlines()


@pytest.mark.parametrize(
    ("limit", "shutdown"),
    [({"BAZEL_WARM_MAX_JVM_RSS_KB": "1"}, True), ({}, False)],
    ids=["over", "under"],
)
@pytest.mark.parametrize("bazel", ["exit 0", "exit 1"])
def test_warm_restarts_a_bazel_server_over_the_rss_limit(
    tmp_path, limit, shutdown, bazel
):
    server = tmp_path / "bazel-out/0123abcd/server"
    server.mkdir(parents=True)
    # This process stands in for the server: more than 1 KiB, less than 3.5 GiB.
    (server / "server.pid.txt").write_text(str(os.getpid()))
    result, calls = run_warm_part(
        tmp_path, "max_jvm_rss_kb=", "# ---- 4b. ", bazel, **limit
    )
    assert re.search(rf"server {os.getpid()} RSS \d+ KiB", result.stdout)
    assert calls == (["shutdown"] if shutdown else [])
    assert ("restarting the Bazel server" in result.stdout) == shutdown


@pytest.mark.parametrize("pid", [None, "", "999999999"])
def test_warm_keeps_going_without_a_bazel_server(tmp_path, pid):
    if pid is not None:
        server = tmp_path / "bazel-out/0123abcd/server"
        server.mkdir(parents=True)
        (server / "server.pid.txt").write_text(pid)
    _, calls = run_warm_part(
        tmp_path,
        "max_jvm_rss_kb=",
        "# ---- 4b. ",
        "exit 0",
        BAZEL_WARM_MAX_JVM_RSS_KB="1",
    )
    assert calls == []


PRUNE = ("prune_external_repos() {", "# ---- 4c. ")


def output_base_with_a_dead_repo(tmp_path):
    external = tmp_path / "output-base/external"
    active = [f"module{n}+" for n in range(12)]
    for name in [*active, "module+ext+dead"]:
        (external / name).mkdir(parents=True)
        (external / f"@{name}.marker").touch()
    lines = "".join(f'{{"canonicalName":"{name}"}}\n' for name in active)
    (tmp_path / "repos").write_text(lines)
    return external


def test_warm_prunes_what_bazel_no_longer_lists(tmp_path):
    external = output_base_with_a_dead_repo(tmp_path)
    result, calls = run_warm_part(
        tmp_path,
        *PRUNE,
        f"case $1 in mod) cat '{tmp_path}/repos' ;; info) echo '{external.parent}' ;; esac",
    )
    assert "pruned 1 dead external repos" in result.stdout
    assert len(list(external.iterdir())) == 24
    assert not (external / "module+ext+dead").exists()

    mod, info = calls
    assert mod.startswith("mod show_repo --all_repos --output=streamed_jsonproto ")
    assert info == "info output_base"
    # Other repository flags than the test command invalidate its graph.
    for flag in (
        "--config=nativelink",
        "--remote_cache=grpc://localhost:1",
        "--repo_env=GOPROXY=x",
        "--vendor_dir=/bazel-out/.vendor",
        "--lockfile_mode=update",
        "--repository_cache=",
        "--repo_contents_cache=",
    ):
        assert flag in mod.split()


@pytest.mark.parametrize("fails", ["mod", "info"])
def test_warm_prunes_nothing_when_bazel_fails(tmp_path, fails):
    external = output_base_with_a_dead_repo(tmp_path)
    result, _ = run_warm_part(
        tmp_path,
        *PRUNE,
        f"cat '{tmp_path}/repos'; [ $1 != {fails} ]",
    )
    assert "WARNING: external prune failed" in result.stderr
    assert (external / "module+ext+dead").exists()


def test_warm_snapshot_holds_no_test_logs(tmp_path):
    bin_dir = tmp_path / "bazel-out/0123abcd/execroot/_main/bazel-out/k8-fastbuild"
    (bin_dir / "testlogs/pkg/a_test").mkdir(parents=True)
    (bin_dir / "bin").mkdir()
    run_warm_part(
        tmp_path,
        "# The server keeps the test results",
        "printf '%s\\n' \"${server_pid}\"",
        "exit 0",
        warm_home=str(tmp_path / "home"),
        warm_tmp=str(tmp_path / "tmp"),
    )
    assert [path.name for path in bin_dir.iterdir()] == ["bin"]


def test_required_workflow_includes_merge_group_and_non_docker_parity_gates(jobs):
    workflow = yaml.safe_load(WORKFLOW.read_text())
    on_block = workflow.get("on", workflow.get(True))
    assert "merge_group" in on_block
    assert workflow["permissions"] == {"contents": "read", "packages": "read"}
    assert "github.event_name == 'merge_group'" in jobs["pr-checks"]["if"]

    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    for gate in (
        "pr_content_scan.py",
        "consumer_dns_inventory",
        "check-invariants",
        "test_source_reachability.py",
        "//bazel/tla:drift",
        "activation.go",
        "collector_optin_test",
        "mirror-chart.py",
        "check_bundles.py",
        "//bazel/tools/format/invariants:check_invariants",
        "bazel-sync --check",
        "check-publishers.sh",
        "check-migration-ordering.sh",
        "check-commit-msg-ascii.sh",
        "validate-hooks-executable.sh",
        "check_readme_structure.py",
        "//bazel/tools/format/doc_links:check_doc_links",
        "check_helm_deps.py",
        "//bazel/helm/gazelle:gazelle_test",
        "--frozen-lockfile",
    ):
        assert gate in checks_run, f"missing parity gate {gate!r} in pr-checks workflow"


def test_format_invariants_and_doc_links_run_from_prebuilt_binaries(jobs):
    """format_invariants and check_doc_links must run directly from materialized
    py_venv_binary outputs in parallel, with venv activation checks before
    skipping parity_tools_build."""
    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    warm = WARM.read_text()
    for target in (
        "//bazel/tools/format/invariants:check_invariants",
        "//bazel/tools/format/doc_links:check_doc_links",
    ):
        assert target in warm, f"missing pre-warm target {target!r} in bazel-warm.sh"
        assert target in checks_run, f"missing build target {target!r} in pr-checks.yml"
    for token in (
        "./bazel-bin/bazel/tools/format/invariants/.check_invariants/bin/activate",
        "./bazel-bin/bazel/tools/format/doc_links/.check_doc_links/bin/activate",
        'spawn_parity_gate "format_invariants"',
        'spawn_parity_gate "check_doc_links"',
    ):
        assert token in checks_run, f"missing {token!r} in pr-checks.yml"


def test_shellcheck_bin_lookup_matches_exact_binary_name(jobs):
    """shellcheck_bin lookup must filter with -name shellcheck so find never
    picks sibling files like shellcheck.repo_mapping."""
    checks_run = step_by_name(
        jobs["pr-checks"],
        "Run PR checks on warm gVisor-fork Bazel runner",
    )["run"]
    lookups = [
        line.strip() for line in checks_run.splitlines() if "shellcheck_bin=" in line
    ]
    assert len(lookups) == 2, f"expected 2 shellcheck_bin lookups, got {lookups}"
    for line in lookups:
        assert "-name shellcheck" in line, f"missing -name shellcheck in {line!r}"


ATTESTATION = "cci-" + "0" * 32
PROFILE = "d" * 64


@pytest.fixture
def artifacts():
    """A stand-in for factory-artifacts that has a record of each key."""

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            url = urllib.parse.urlsplit(self.path)
            key = dict(urllib.parse.parse_qsl(url.query))
            server.calls.append((url.path, key, self.headers.get("Authorization")))
            record = {"attestation_id": ATTESTATION, "schema": "candidate_ci_v1"}
            body = server.body or json.dumps(record | key | server.change).encode()
            self.send_response(server.status)
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    server.calls, server.status, server.body, server.change = [], 200, b"", {}
    thread = threading.Thread(target=server.serve_forever)
    thread.start()
    yield server
    server.shutdown()
    thread.join()
    server.server_close()


def run_start_of_checks(jobs, tmp_path, server, *, event, scan=0, digest=0, **env):
    """Run the content scan and the attestation lookup of the checks step."""
    step = step_by_name(
        jobs["pr-checks"], "Run PR checks on warm gVisor-fork Bazel runner"
    )
    run = step["run"]
    part = run[run.index("# ---- 1b. ") : run.index("# ---- 2. ")]
    repo = tmp_path / "ws"
    tools = repo / "bazel/tools/ci"
    tools.mkdir(parents=True)
    (tools / "pr_content_scan.py").write_text(
        "import os, sys\nprint('scanned', *sys.argv[1:], os.environ['PYTHONPATH'])\n"
        f"sys.exit({scan})\n"
    )
    (tools / "ci_profile_digest.py").write_text(
        f"import sys\nprint('{PROFILE}')\nsys.exit({digest})\n"
    )
    git = ["git", "-c", "user.name=Fixture", "-c", "user.email=test@example.org"]
    for args in (["init", "-q"], ["add", "."], ["commit", "-qm", "head"]):
        subprocess.run([*git, *args], cwd=repo, check=True)
    head, tree = subprocess.check_output(
        ["git", "rev-parse", "HEAD", "HEAD^{tree}"], cwd=repo, text=True
    ).split()
    (tmp_path / "token").write_text("reader\n")
    summary = tmp_path / "summary"
    summary.touch()
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", part + "\necho all the checks run"],
        cwd=repo,
        env={
            "PATH": os.environ["PATH"],
            "EVENT_NAME": event,
            "GITHUB_REPOSITORY": "o/r",
            "GITHUB_STEP_SUMMARY": str(summary),
            "FACTORY_ARTIFACTS_URL": f"http://127.0.0.1:{server.server_port}/",
            "FACTORY_ARTIFACTS_TOKEN_FILE": str(tmp_path / "token"),
            "merge_base": "a" * 40,
            "head_sha": head,
            "CANDIDATE_CI_ENABLED": step["env"]["CANDIDATE_CI_ENABLED"],
            **env,
        },
        capture_output=True,
        text=True,
        timeout=60,
    )
    return result, summary.read_text(), (head, tree)


ON = {"CANDIDATE_CI_ENABLED": "true"}


@pytest.mark.parametrize("event", ["pull_request", "merge_group", "workflow_dispatch"])
def test_each_event_runs_the_content_scan_first(jobs, tmp_path, artifacts, event):
    result, summary, _ = run_start_of_checks(
        jobs, tmp_path, artifacts, event=event, scan=1, **ON
    )
    assert result.returncode == 1
    assert f"scanned {'a' * 40} HEAD projects/jomcgi-site/posts" in result.stdout
    assert "::error title=pr_content_scan" in result.stdout
    assert "all the checks run" not in result.stdout
    assert artifacts.calls == [] and summary == ""


def test_the_content_scan_is_before_each_way_out(jobs):
    run = step_by_name(
        jobs["pr-checks"], "Run PR checks on warm gVisor-fork Bazel runner"
    )["run"]
    assert run.count("pr_content_scan.py") == 1
    assert "exit 0" not in run[: run.index("pr_content_scan.py")]


def test_an_attested_pr_head_ends_the_checks(jobs, tmp_path, artifacts):
    result, summary, (head, tree) = run_start_of_checks(
        jobs, tmp_path, artifacts, event="pull_request", **ON
    )
    assert result.returncode == 0, result.stderr
    assert "scanned" in result.stdout
    assert "all the checks run" not in result.stdout
    assert ATTESTATION in summary and head in summary
    key = {
        "repository": "o/r",
        "merge_base": "a" * 40,
        "head_sha": head,
        "tree_sha": tree,
        "profile_digest": PROFILE,
    }
    assert artifacts.calls == [("/internal/v1/ci-attestations", key, "Bearer reader")]


@pytest.mark.parametrize(
    ("event", "env"),
    [("pull_request", {}), ("merge_group", ON), ("workflow_dispatch", ON)],
    ids=["off by default", "merge queue", "dispatch"],
)
def test_no_lookup_when_all_the_checks_must_run(jobs, tmp_path, artifacts, event, env):
    result, summary, _ = run_start_of_checks(
        jobs, tmp_path, artifacts, event=event, **env
    )
    assert result.returncode == 0, result.stderr
    assert result.stdout.endswith("all the checks run\n")
    assert artifacts.calls == [] and summary == ""


@pytest.mark.parametrize(
    ("answer", "env"),
    [
        ({"status": 404}, {}),
        ({"status": 403}, {}),
        ({"status": 500}, {}),
        ({"body": b"<html>"}, {}),
        ({"body": b"[]"}, {}),
        ({"change": {"head_sha": "f" * 40}}, {}),
        ({"change": {"profile_digest": "e" * 64}}, {}),
        ({"change": {"schema": "candidate_ci_v2"}}, {}),
        ({"change": {"attestation_id": "`id`"}}, {}),
        ({}, {"FACTORY_ARTIFACTS_URL": ""}),
        ({}, {"FACTORY_ARTIFACTS_URL": "http://127.0.0.1:1"}),
        ({}, {"FACTORY_ARTIFACTS_TOKEN_FILE": "/no/token"}),
        ({}, {"digest": 1}),
    ],
)
def test_a_miss_or_an_error_runs_all_the_checks(jobs, tmp_path, artifacts, answer, env):
    for name, value in answer.items():
        setattr(artifacts, name, value)
    result, summary, _ = run_start_of_checks(
        jobs, tmp_path, artifacts, event="pull_request", **ON, **env
    )
    assert result.returncode == 0, result.stderr
    assert result.stdout.endswith("all the checks run\n")
    assert "No usable CI attestation" in result.stderr
    assert summary == ""
