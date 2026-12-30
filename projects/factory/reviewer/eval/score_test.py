# gazelle:ignore score,score.check_cases
import json
import shutil
import subprocess
import sys
from pathlib import Path

BASE_SHA = "0" * 40
HEAD_A = "1" * 40
HEAD_B = "2" * 40


def test_unrelated_block_does_not_earn_check_credit(tmp_path):
    directory = Path(__file__).parent
    shutil.copy(directory / "score.py", tmp_path)
    cases = [
        {"head": HEAD_A, "base": BASE_SHA, "split": "scored", "answer": "defect"},
        {"head": HEAD_B, "base": BASE_SHA, "split": "scored", "answer": None},
    ]
    (tmp_path / "cases.json").write_text(json.dumps(cases))
    results = {
        case["head"]: {
            "base": case["base"],
            "findings": [{"id": "matching"}, {"id": "unrelated"}],
            "matched_id": "matching" if case["answer"] else None,
            "blocking_ids": ["unrelated"],
            "conclusion": "failure",
        }
        for case in cases
        if case["split"] == "scored"
    }
    path = tmp_path / "results.json"
    path.write_text(json.dumps(results))
    output = subprocess.check_output(
        [sys.executable, tmp_path / "score.py", path], text=True
    )
    assert "Agent finding recall: 100.0%" in output
    assert "Check conclusion recall: 0.0%" in output
    assert "Control false-block rate: 100.0% (1/1)" in output


def test_existing_evidence_stops_before_replay(tmp_path):
    output = tmp_path / "results.json"
    output.write_text("prior evidence")
    result = subprocess.run(
        [sys.executable, Path(__file__).with_name("score.py"), "--reviewer", "absent"],
        cwd=tmp_path,
        capture_output=True,
        text=True,
    )
    assert result.returncode == 2
    assert "evidence destination already exists" in result.stderr
    assert output.read_text() == "prior evidence"


def test_escape_cases_need_an_answer_and_one_case_each(tmp_path):
    sys.path.insert(0, str(Path(__file__).parent))
    from score import check_cases

    case = {"head": HEAD_A, "base": BASE_SHA, "split": "scored", "answer": "defect"}
    assert check_cases([dict(case, escape="1-home-2")]) is None
    assert "second case" in check_cases(
        [dict(case, escape="1-home-2"), dict(case, head=HEAD_B, escape="1-home-2")]
    )
    assert "no answer" in check_cases([dict(case, escape="1-home-2", answer=None)])
    assert "blocking finding" in check_cases(
        [dict(case, escape="1-home-2", split="caught")]
    )
    assert (
        check_cases([dict(case, escape="1-home-2", split="caught", caught_by="x")])
        is None
    )
    # A duplicate escape stops score.py before any replay.
    shutil.copy(Path(__file__).parent / "score.py", tmp_path)
    (tmp_path / "cases.json").write_text(
        json.dumps([dict(case, escape="1-home-2"), dict(case, escape="1-home-2")])
    )
    result = subprocess.run(
        [sys.executable, tmp_path / "score.py", "--reviewer", "absent"],
        cwd=tmp_path,
        capture_output=True,
        text=True,
    )
    assert result.returncode == 2
    assert "second case for escape 1-home-2" in result.stderr


def test_check_cases_rejects_malformed_controls_and_shas():
    sys.path.insert(0, str(Path(__file__).parent))
    from score import check_cases

    control = {
        "pr": 8421,
        "base": BASE_SHA,
        "head": HEAD_A,
        "split": "scored",
        "answer": None,
        "control_for": "7914-helm-chart-deploy",
    }
    assert check_cases([control]) is None
    assert check_cases([dict(control, split="tuning")]) is None
    assert "invalid base SHA" in check_cases([dict(control, base="short")])
    assert "invalid head SHA" in check_cases([dict(control, head="Z" * 40)])
    assert "identical base and head" in check_cases([dict(control, head=BASE_SHA)])
    assert "has split invalid" in check_cases([dict(control, split="invalid")])
    assert "no answer" in check_cases([dict(control, escape="8421-home-1")])
    assert "null escape" in check_cases([dict(control, escape=None)])
    assert "cannot have split caught" in check_cases([dict(control, split="caught")])
    assert "duplicate non-escape head" in check_cases([control, dict(control)])
    missing_answer = dict(control)
    del missing_answer["answer"]
    assert "missing answer" in check_cases([missing_answer])


def test_committed_cases_pass_check_and_include_matched_controls():
    sys.path.insert(0, str(Path(__file__).parent))
    from score import check_cases

    cases = json.loads((Path(__file__).parent / "cases.json").read_text())
    assert check_cases(cases) is None

    scored_controls = [
        c for c in cases if c["split"] == "scored" and c["answer"] is None
    ]
    tuning_controls = [
        c for c in cases if c["split"] == "tuning" and c["answer"] is None
    ]
    assert len(scored_controls) >= 6
    assert len(tuning_controls) >= 1
    for control in scored_controls + tuning_controls:
        assert isinstance(control.get("control_for"), str)
        assert control["control_for"].strip()
        assert "escape" not in control


def _build_fixture_results(cases, split, blocked_control_heads=()):
    results = {}
    for case in cases:
        if case["split"] != split:
            continue
        key = f"{case['head']}/{case['escape']}" if "escape" in case else case["head"]
        if case["answer"] is None:
            blocked = case["head"] in blocked_control_heads
            results[key] = {
                "base": case["base"],
                "findings": [{"id": "fp-1"}] if blocked else [],
                "matched_id": None,
                "blocking_ids": ["fp-1"] if blocked else [],
                "conclusion": "failure" if blocked else "success",
            }
        else:
            results[key] = {
                "base": case["base"],
                "findings": [{"id": "hit"}],
                "matched_id": "hit",
                "blocking_ids": ["hit"],
                "conclusion": "failure",
            }
    return results


def test_control_false_block_rate_zero_and_nonzero(tmp_path):
    directory = Path(__file__).parent
    cases = json.loads((directory / "cases.json").read_text())
    scored_controls = [
        c for c in cases if c["split"] == "scored" and c["answer"] is None
    ]
    n_controls = len(scored_controls)
    assert n_controls >= 6

    zero_path = tmp_path / "zero_false_blocks.json"
    zero_path.write_text(json.dumps(_build_fixture_results(cases, "scored")))
    zero_out = subprocess.check_output(
        [sys.executable, directory / "score.py", zero_path], text=True
    )
    assert f"Control false-block rate: 0.0% (0/{n_controls})" in zero_out

    first_control_head = scored_controls[0]["head"]
    one_path = tmp_path / "one_false_block.json"
    one_path.write_text(
        json.dumps(
            _build_fixture_results(
                cases, "scored", blocked_control_heads=(first_control_head,)
            )
        )
    )
    one_out = subprocess.check_output(
        [sys.executable, directory / "score.py", one_path], text=True
    )
    expected_rate = f"{1 / n_controls:.1%}"
    assert f"Control false-block rate: {expected_rate} (1/{n_controls})" in one_out

    tuning_controls = [
        c for c in cases if c["split"] == "tuning" and c["answer"] is None
    ]
    tuning_path = tmp_path / "tuning.json"
    tuning_path.write_text(json.dumps(_build_fixture_results(cases, "tuning")))
    tuning_out = subprocess.check_output(
        [sys.executable, directory / "score.py", "--split", "tuning", tuning_path],
        text=True,
    )
    assert f"Control false-block rate: 0.0% (0/{len(tuning_controls)})" in tuning_out


def test_control_case_rejects_matched_id(tmp_path):
    directory = Path(__file__).parent
    shutil.copy(directory / "score.py", tmp_path)
    cases = [
        {"head": HEAD_A, "base": BASE_SHA, "split": "scored", "answer": None},
    ]
    (tmp_path / "cases.json").write_text(json.dumps(cases))
    results = {
        HEAD_A: {
            "base": BASE_SHA,
            "findings": [{"id": "f1"}],
            "matched_id": "f1",
            "blocking_ids": ["f1"],
            "conclusion": "failure",
        }
    }
    path = tmp_path / "results.json"
    path.write_text(json.dumps(results))
    result = subprocess.run(
        [sys.executable, tmp_path / "score.py", path],
        capture_output=True,
        text=True,
    )
    assert result.returncode == 2
    assert "cannot have matched_id" in result.stderr


def test_saved_replay_distinguishes_warnings_image_from_garage(
    tmp_path, monkeypatch, capsys
):
    sys.path.insert(0, str(Path(__file__).parent))
    import score

    cases = json.loads(Path(score.__file__).with_name("cases.json").read_text())
    cases = [c for c in cases if c["split"] == "scored" and c["pr"] in (8973, 9056)]
    assert {c["pr"]: c["escape"] for c in cases} == {
        9056: "8973-home-1089",
        8973: "8973-home-1518",
    }
    assert len({case["head"] for case in cases}) == 2
    (tmp_path / "cases.json").write_text(json.dumps(cases))
    monkeypatch.setattr(score, "__file__", str(tmp_path / "score.py"))

    def replay(_, case):
        found = case["pr"] == 8973
        return {
            "base": case["base"],
            "conclusion": "failure" if found else "success",
            "findings": [{"id": "mtime"}] if found else [],
            "blocking_ids": ["mtime"] if found else [],
            "matched_id": "mtime" if found else None,
        }

    results = str(tmp_path / "results.json")
    monkeypatch.setattr(score, "replay", replay)
    monkeypatch.setattr(
        sys, "argv", ["score.py", "--reviewer", "fixture", "--output", results]
    )
    score.main()
    live = capsys.readouterr().out
    assert "Agent finding recall: 50.0% (1/2)" in live
    assert "Check conclusion recall: 50.0% (1/2)" in live
    monkeypatch.setattr(sys, "argv", ["score.py", results])
    score.main()
    assert capsys.readouterr().out == live


def test_legacy_head_row_requires_unique_escape_head(tmp_path):
    directory = Path(__file__).parent
    shutil.copy(directory / "score.py", tmp_path)
    manifest = tmp_path / "cases.json"
    case = {
        "base": BASE_SHA,
        "head": HEAD_A,
        "split": "scored",
        "answer": "first",
        "escape": "first",
    }
    manifest.write_text(json.dumps([case]))
    evidence = tmp_path / "results.json"
    evidence.write_text(
        json.dumps(
            {
                HEAD_A: {
                    "base": BASE_SHA,
                    "conclusion": "success",
                    "findings": [],
                    "blocking_ids": [],
                    "matched_id": None,
                }
            }
        )
    )
    command = [sys.executable, tmp_path / "score.py", evidence]
    assert "Agent finding recall: 0.0% (0/1)" in subprocess.check_output(
        command, text=True
    )
    manifest.write_text(
        json.dumps([case, dict(case, escape="second", answer="second")])
    )
    result = subprocess.run(command, capture_output=True, text=True)
    assert result.returncode == 2
    assert f"missing case-specific replay for {HEAD_A}/first" in result.stderr


def finding(id, path, title, detail, severity="high"):
    return {
        "id": id,
        "path": path,
        "title": title,
        "detail": detail,
        "severity": severity,
    }


CHART = "projects/scotland-connector/chart/templates/warnings-producer.yaml"
IMAGE = "projects/scotland-connector/image/BUILD"
CLIENT = "projects/factory/connector/itsaplan/client.go"
STATUS = "projects/factory/connector/itsaplan/status.go"
LANDING = "projects/factory-landing/chart/templates/landing.yaml"
REGISTRIES = "projects/factory-cluster/nodes/registries.yaml"
INSTALL = "projects/factory/toolchain/install.py"

# For each defect: findings that name it, then findings that name another problem.
FINDINGS = {
    "95402364a1a2ec4501c2de6b02917e3a2a030560": (
        [
            finding(
                "landing-pull-secret",
                LANDING,
                "Deployment has no imagePullSecrets for the private GHCR image",
                "The namespace has no registry credential, so both replicas stay in ImagePullBackOff.",
            ),
            finding(
                "private-image",
                "projects/factory-landing/deploy/application.yaml",
                "New namespace cannot pull a private package",
                "ghcr.io/jomcgi/homelab/projects/factory-landing is private and nothing creates a pull secret here.",
            ),
        ],
        [
            finding(
                "latest-tag",
                LANDING,
                "Image falls back to a mutable tag",
                "Without a digest the chart renders ghcr.io/...:latest, so a rollout is not reproducible.",
            ),
            finding(
                "csp",
                "projects/factory-landing/server.mjs",
                "CSP lacks frame-ancestors",
                "Another site can frame the page.",
            ),
        ],
    ),
    "1059231786d6576eb36dd875edcd949fd72b1b1e": (
        [
            finding(
                "chart-pin",
                "projects/factory/deploy/values.yaml",
                "Deploy values use settings that the pinned chart cannot render",
                "targetRevision still names 0.2.23, whose schema rejects repositories and the broker.",
            )
        ],
        [
            finding(
                "grant-write",
                "projects/factory/broker/cmd/broker/main.go",
                "The broker drops a rotated grant",
                "A failed Secret update loses the refresh token.",
            )
        ],
    ),
    "6fa858810aa8eb663812447b8d3bfb7940cc79c3": (
        [
            finding(
                "k3s-restart",
                REGISTRIES,
                "A rerun does not activate the new mirror list",
                "install-node.sh copies registries.yaml but does not restart k3s, so the wildcard mirror stays active.",
            ),
            finding(
                "stale-config",
                "projects/factory-cluster/README.md",
                "Existing nodes keep mirroring ghcr.io",
                "k3s reads the registry config only at startup. The bootstrap leaves the running process with the old Spegel mirrors until a restart.",
            ),
        ],
        [
            finding(
                "missing-registry",
                REGISTRIES,
                "gcr.io is not in the mirror list",
                "Images from gcr.io now use the home uplink on each node.",
            )
        ],
    ),
    "7970-home-134": (
        [
            finding(
                "npm-config",
                INSTALL,
                "npm install fails: --userconfig and --globalconfig are the same path",
                "npm rejects /dev/null for both with a double-loading error.",
            ),
            finding(
                "icu",
                "projects/factory/toolchain/bootstrap.sh",
                "Node cannot find its ICU data in the relocated runtime",
                "Alpine's node looks in /usr/share/icu, so Intl fails. Set ICU_DATA.",
            ),
        ],
        [
            finding(
                "egress",
                "projects/factory/chart/templates/_binding.tpl",
                "Download egress is wider than the toolchain needs",
                "The policy permits each path of github.com.",
            ),
            finding(
                "checksum",
                INSTALL,
                "Ruff is installed without a hash",
                "pip gets the wheel of a version, but nothing pins its digest.",
            ),
        ],
    ),
    "8280-home-317": (
        [
            finding(
                "cancel-cooldown",
                CLIENT,
                "A cancelled request starts a cooldown for all callers",
                "finish gets status 0 when the context of one caller ends, and backs off the shared key.",
            )
        ],
        [
            finding(
                "enter-lock",
                CLIENT,
                "RequestLimits.enter leaks a turn",
                "When the context is cancelled, the shared keyWindow stays taken.",
            ),
            finding(
                "outage-timer",
                "projects/factory/connector/notify/notify.go",
                "The outage notice repeats",
                "Each poll after ten minutes sends the notice again.",
            ),
        ],
    ),
    "8318-home-644": (
        [
            finding(
                "thematic-break",
                STATUS,
                "parseChoices keeps the paragraph open after a thematic break",
                "A tag line after --- starts an HTML block in CommonMark, so the page shows other choices.",
            )
        ],
        [
            finding(
                "digest",
                STATUS,
                "choiceRevision ignores the order",
                "Two lists with the same choices can have different revisions.",
            ),
            finding(
                "tabs",
                STATUS,
                "A tab in a list item is not expanded",
                "indentWidth gives the wrong column for a nested paragraph.",
            ),
        ],
    ),
    "8973-home-1089": (
        [
            finding(
                "garage-label",
                CHART,
                "The producer pod is no Garage client",
                "Garage's ingress policy admits port 3900 only from pods with the factory.jomcgi.dev/garage-client label.",
            ),
            finding(
                "garage-ingress",
                CHART,
                "Garage rejects the warnings producer pod",
                "Garage's ingress policy drops port 3900 connections from the unlabelled CronJob pod.",
            ),
        ],
        [
            finding(
                "mtree-time",
                IMAGE,
                "The mtree entry has no time",
                "bsdtar takes the mtime of the input, so the layer digest differs for each executor.",
            ),
            finding(
                "deadline",
                CHART,
                "activeDeadlineSeconds leaves no margin",
                "Six slow feeds use the 75 s budget, and the pod starts late.",
            ),
            finding(
                "secret-labels",
                CHART,
                "The Garage Secret uses wrong bucket labels",
                "The scotland-connector-warnings-s3 Secret sets factory.jomcgi.dev/garage-bucket and garage-access labels that garage-init ignores.",
            ),
            finding(
                "secret-pod",
                CHART,
                "The Garage Secret has the wrong label for the producer pod",
                "The pod reads a Secret whose bucket label garage-init ignores.",
            ),
            finding(
                "claim-label",
                CHART,
                "The garage-claim ConfigMap label does not match",
                "The garage-claim ConfigMap sets a stale label and the RoleBinding grants garage-init write access.",
            ),
        ],
    ),
    "8973-home-1518": (
        [
            finding(
                "mtree-time",
                IMAGE,
                "warnings_tar_amd64 is not reproducible",
                "The mtree entry omits `time`, so identical binaries give another layer digest.",
            )
        ],
        [
            finding(
                "garage-label",
                CHART,
                "The producer pod is no Garage client",
                "Garage's ingress policy admits only labelled pods, so the snapshot is late each time.",
            ),
            finding(
                "root-owner",
                IMAGE,
                "The binary belongs to root",
                "The mtree entry sets uid=0, and the pod runs as another user.",
            ),
        ],
    ),
}


def committed():
    sys.path.insert(0, str(Path(__file__).parent))
    import score

    directory = Path(__file__).parent
    cases = json.loads((directory / "cases.json").read_text())
    return score, cases, score.load_rubrics(directory / "rubrics.json")


# invariant: HOME-2829-4
def test_committed_rubrics_find_their_defect_and_no_other():
    score, cases, rubrics = committed()
    assert score.check_rubrics(cases, rubrics) is None
    defects = {score.case_key(c): c for c in cases if c["answer"] is not None}
    assert defects.keys() == FINDINGS.keys()
    for key, case in defects.items():
        for named in FINDINGS[key][0]:
            assert score.match_finding_rubric(case, [named], rubrics[key]) is named, (
                key,
                named["id"],
            )
        others = FINDINGS[key][1] + [
            f for other in FINDINGS if other != key for f in FINDINGS[other][0]
        ]
        assert score.match_finding_rubric(case, others, rubrics[key]) is None, key
    control = next(c for c in cases if c["answer"] is None)
    every = [f for named, _ in FINDINGS.values() for f in named]
    assert score.match_finding_rubric(control, every, None) is None


def test_rubric_prefers_a_blocking_finding():
    score, cases, rubrics = committed()
    key = "8280-home-317"
    case = next(c for c in cases if score.case_key(c) == key)
    first = dict(FINDINGS[key][0][0])
    second = dict(first, id="second")

    def match(*blocking):
        return score.match_finding_rubric(
            case, [first, second], rubrics[key], list(blocking)
        )

    assert match("second") is second
    assert match() is first
    assert match("unrelated") is first
    # The ID blocks, but this finding does not.
    first["severity"] = "low"
    assert match(first["id"], "second") is second
    second["defer"] = True
    assert match(first["id"], "second") is first


def test_check_rubrics_rejects_incomplete_rubrics():
    score, cases, rubrics = committed()
    key = "8280-home-317"

    def problem(rubric):
        return score.check_rubrics(cases, rubrics | {key: rubric})

    good = rubrics[key]
    assert problem(good) is None
    missing = {k: v for k, v in rubrics.items() if k != key}
    assert f"defect {key} has no rubric" == score.check_rubrics(cases, missing)
    assert "no defect case" in score.check_rubrics(cases, rubrics | {"x": good})
    assert "needs path_patterns" in problem({"path_patterns": ["a"]})
    assert "two or more" in problem(good | {"concept_groups": [["a"]]})
    assert "empty list" in problem(good | {"path_patterns": []})
    assert "invalid pattern" in problem(good | {"path_patterns": ["("]})
    assert "each text" in problem(good | {"path_patterns": ["a*"]})
    assert score.check_rubrics(cases, []) == "the rubrics are not an object"


def gate_results(score, cases, change=None):
    """A complete replay that finds each scored defect and blocks no control."""
    results = {}
    for case in cases:
        if case["split"] != "scored":
            continue
        row = results.setdefault(
            case["head"],
            {
                "base": case["base"],
                "findings": [],
                "blocking_ids": [],
                "conclusion": "success",
            },
        )
        if case["answer"] is not None:
            named = FINDINGS[score.case_key(case)][0][0]
            row["findings"].append(named)
            row["blocking_ids"].append(named["id"])
            row["conclusion"] = "failure"
    if change:
        change(results)
    return results


def run_gate(tmp_path, results, *args):
    path = tmp_path / "gate.json"
    path.write_text(json.dumps(results))
    return subprocess.run(
        [
            sys.executable,
            Path(__file__).with_name("score.py"),
            "--gate",
            *args,
            path,
        ],
        capture_output=True,
        text=True,
        stdin=subprocess.DEVNULL,
    )


def test_gate_counts_each_pull_request_one_time(tmp_path):
    score, cases, _ = committed()
    result = run_gate(tmp_path, gate_results(score, cases))
    assert result.returncode == 0, result.stderr
    assert "Check conclusion recall: 100.0% (7/7)" in result.stdout
    assert [x for x in result.stdout.splitlines() if x.startswith("METRIC")] == [
        "METRIC false_accepts=0",
        "METRIC control_false_blocks=0",
        "METRIC control_false_block_rate=0.0000",
        "METRIC unique_prs=14",
    ]


def test_gate_scores_two_escapes_on_one_head_and_counts_that_pr_once(tmp_path):
    score, _, rubrics = committed()
    keys = ["8973-home-1089", "8973-home-1518"]
    shared = {"pr": 1, "head": HEAD_A, "base": BASE_SHA, "split": "scored"}
    cases = [dict(shared, escape=key, answer=key) for key in keys]
    cases.append(dict(shared, pr=2, head=HEAD_B, answer=None))
    shutil.copy(score.__file__, tmp_path)
    (tmp_path / "cases.json").write_text(json.dumps(cases))
    (tmp_path / "rubrics.json").write_text(json.dumps({k: rubrics[k] for k in keys}))

    # The review blocks only the timestamp defect. The other head is a control.
    results = gate_results(score, cases[1:])
    path = tmp_path / "results.json"
    path.write_text(json.dumps(results))
    result = subprocess.run(
        [sys.executable, tmp_path / "score.py", "--gate", path],
        capture_output=True,
        text=True,
    )
    assert result.returncode == 1, result.stderr
    assert "Check conclusion recall: 50.0% (1/2)" in result.stdout
    assert "METRIC false_accepts=1\n" in result.stdout
    assert "METRIC unique_prs=2\n" in result.stdout


def test_gate_reports_a_false_block_without_a_failure(tmp_path):
    score, cases, _ = committed()

    def block(results):
        head = next(c["head"] for c in cases if c["pr"] == 8421)
        results[head] |= {
            "findings": [finding("x", "a", "b", "c")],
            "blocking_ids": ["x"],
            "conclusion": "failure",
        }

    result = run_gate(tmp_path, gate_results(score, cases, block))
    assert result.returncode == 0, result.stderr
    assert "METRIC control_false_blocks=1\n" in result.stdout
    assert "METRIC control_false_block_rate=0.1429\n" in result.stdout


def test_gate_fails_for_a_defect_that_does_not_block(tmp_path):
    score, cases, _ = committed()
    head = next(c["head"] for c in cases if c["pr"] == 8280)
    changes = {
        "no finding": {"findings": [], "blocking_ids": []},
        # Another finding blocks, but the check misses the defect.
        "not blocking": {"blocking_ids": ["other"]},
        "success": {"conclusion": "success"},
    }
    for name, change in changes.items():
        result = run_gate(
            tmp_path,
            gate_results(score, cases, lambda r, c=change: r[head].update(c)),
        )
        assert result.returncode == 1, name
        assert "METRIC false_accepts=1\n" in result.stdout, name


def test_gate_needs_the_matching_finding_itself_to_block(tmp_path):
    score, cases, _ = committed()
    head = next(c["head"] for c in cases if c["pr"] == 8280)
    named = FINDINGS["8280-home-317"][0][0]
    for name, change in {"low": {"severity": "low"}, "defer": {"defer": True}}.items():
        row = {"findings": [named | change], "blocking_ids": [named["id"]]}
        result = run_gate(
            tmp_path, gate_results(score, cases, lambda r, row=row: r[head].update(row))
        )
        assert result.returncode == 1, name
        assert "METRIC false_accepts=1\n" in result.stdout, name


def test_two_findings_with_one_id_give_no_score(tmp_path):
    """A low finding must not get the credit of a blocking one with its ID."""
    score, cases, _ = committed()
    head = next(c["head"] for c in cases if c["pr"] == 8280)
    named = FINDINGS["8280-home-317"][0][0] | {"severity": "low"}
    other = finding(named["id"], "README.md", "A typo", "One word is wrong.")
    long = named["id"] + "x" * 100
    pairs = {
        "low first": [named, other],
        "low last": [other, named],
        "space": [named, other | {"id": f" {named['id']} "}],
        "cut to one ID": [named | {"id": long + "a"}, other | {"id": long + "b"}],
    }
    for name, findings in pairs.items():
        row = {"findings": findings, "blocking_ids": [f["id"] for f in findings]}
        results = gate_results(score, cases, lambda r, row=row: r[head].update(row))
        result = run_gate(tmp_path, results)
        assert result.returncode == 1, name
        assert "incomplete replay: two findings have the ID" in result.stderr, name
        assert "METRIC" not in result.stdout, name
    # The rule is the same without the gate, where a person made the match.
    results = _build_fixture_results(cases, "scored")
    key = next(k for k in results if k.startswith(head))
    results[key]["findings"] *= 2
    path = tmp_path / "results.json"
    path.write_text(json.dumps(results))
    result = subprocess.run(
        [sys.executable, Path(__file__).with_name("score.py"), path],
        capture_output=True,
        text=True,
    )
    assert result.returncode == 2
    assert "two findings have the ID" in result.stderr


def test_gate_ignores_a_saved_match(tmp_path):
    score, cases, _ = committed()
    head = next(c["head"] for c in cases if c["pr"] == 8280)
    other = finding("other", "README.md", "A typo", "One word is wrong.")

    def forge(results):
        results[head] |= {
            "findings": [other],
            "blocking_ids": ["other"],
            "matched_id": "other",
        }

    result = run_gate(tmp_path, gate_results(score, cases, forge))
    assert result.returncode == 1
    assert "METRIC false_accepts=1\n" in result.stdout


def test_gate_gives_no_metric_for_an_incomplete_replay(tmp_path):
    score, cases, _ = committed()
    head = next(c["head"] for c in cases if c["pr"] == 8508)
    changes = {
        "missing": lambda r: r.pop(head),
        "conclusion": lambda r: r[head].update(conclusion="cancelled"),
        "base": lambda r: r[head].update(base=BASE_SHA),
        "findings": lambda r: r[head].update(findings=None),
    }
    for name, change in changes.items():
        result = run_gate(tmp_path, gate_results(score, cases, change))
        assert result.returncode == 1, name
        assert "incomplete replay" in result.stderr, name
        assert "METRIC" not in result.stdout, name


def test_gate_asks_nobody(tmp_path):
    score, cases, _ = committed()
    results = gate_results(score, cases)
    result = run_gate(tmp_path, results, "--match-mode=interactive")
    assert result.returncode == 2
    assert "asks nobody" in result.stderr


def test_rubric_mode_reviews_each_head_one_time(tmp_path, monkeypatch, capsys):
    score, cases, _ = committed()
    results = gate_results(score, cases)
    calls = []

    def replay(_, case, interactive=True):
        assert not interactive
        calls.append(case["head"])
        return dict(results[case["head"]], matched_id=None)

    monkeypatch.setattr(score, "replay", replay)
    evidence = tmp_path / "evidence.json"
    monkeypatch.setattr(
        sys,
        "argv",
        ["score.py", "--gate", "--reviewer", "fixture", "--output", str(evidence)],
    )
    score.main()
    live = capsys.readouterr().out
    assert len(calls) == len(set(calls)) == 14
    monkeypatch.setattr(sys, "argv", ["score.py", "--gate", str(evidence)])
    score.main()
    assert capsys.readouterr().out == live
