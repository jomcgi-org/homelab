"""Tests for the source ratchet (the rules removed with custom Semgrep, #4777)."""

from __future__ import annotations

import subprocess
import textwrap

import source_ratchet as ratchet


def _rules(path: str, text: str) -> list[str]:
    return [f.rule for f in ratchet.scan(path, textwrap.dedent(text))]


def _new(path: str, before: str | None, after: str) -> list[str]:
    after = textwrap.dedent(after)
    before = textwrap.dedent(before) if before is not None else None
    return [f.rule for _, f in ratchet.new_findings([(path, before)], [(path, after)])]


# --- image-digest ---------------------------------------------------------

VALUES = "projects/svc/deploy/values.yaml"


def test_digest_on_our_image_is_flagged():
    assert _rules(
        VALUES,
        """\
        image:
          repository: ghcr.io/jomcgi/homelab/projects/svc/image
          tag: "main@sha256:abc"
        """,
    ) == ["image-digest"]


def test_inline_digest_on_our_image_is_flagged():
    assert _rules(VALUES, 'image: "ghcr.io/jomcgi/homelab/x@sha256:abc"\n') == [
        "image-digest"
    ]


def test_third_party_digest_pin_is_fine():
    assert (
        _rules(
            VALUES,
            """\
            image:
              repository: envoyproxy/envoy
              tag: "v1.39-latest@sha256:abc"
            """,
        )
        == []
    )


def test_build_time_digest_placeholder_is_fine():
    assert (
        _rules(
            VALUES,
            """\
            image:
              repository: ghcr.io/jomcgi/homelab/x
              digest: sha256:0000
            """,
        )
        == []
    )


def test_digest_with_tag_above_repository_is_flagged():
    assert _rules(
        VALUES,
        """\
        image:
          tag: "main@sha256:abc"
          # a comment
          repository: ghcr.io/jomcgi/homelab/x
        """,
    ) == ["image-digest"]


def test_digest_in_list_item_or_split_registry_is_flagged():
    assert _rules(
        VALUES,
        """\
        images:
          - repository: ghcr.io/jomcgi/homelab/x
            tag: "main@sha256:abc"
          - repository: envoyproxy/envoy
            tag: "v1@sha256:abc"
        split:
          registry: ghcr.io
          repository: jomcgi/homelab/y
          tag: "v1@sha256:def"
        """,
    ) == ["image-digest", "image-digest"]


def test_sibling_repository_at_other_indent_is_ignored():
    assert (
        _rules(
            VALUES,
            """\
            repository: ghcr.io/jomcgi/homelab/x
            sidecar:
              repository: envoyproxy/envoy
              tag: "v1@sha256:abc"
            """,
        )
        == []
    )


# --- svc-url --------------------------------------------------------------


def test_svc_url_in_source_is_flagged():
    assert _rules(
        "projects/a/main.go", 'const u = "http://x.ns.svc.cluster.local"\n'
    ) == ["svc-url"]


def test_svc_url_in_comment_test_or_values_is_fine():
    assert _rules("projects/a/main.go", "// never x.ns.svc.cluster.local\n") == []
    assert _rules("projects/a/main_test.go", 'u := "x.svc.cluster.local"\n') == []
    assert _rules("projects/a/tests/t.py", 'U = "x.svc.cluster.local"\n') == []
    assert _rules(VALUES, "url: http://x.ns.svc.cluster.local\n") == []


def test_allow_marker_opts_out_for_that_rule_only():
    line = 'U = "x.svc.cluster.local"  # ratchet-allow: svc-url (resolver fixture)\n'
    assert _rules("projects/a/a.py", line) == []
    other = 'U = "x.svc.cluster.local"  # ratchet-allow: image-digest\n'
    assert _rules("projects/a/a.py", other) == ["svc-url"]


# --- kubectl-mutate -------------------------------------------------------


def test_kubectl_write_in_script_is_flagged():
    assert _rules("scripts/x.sh", "kubectl apply -f foo.yaml\n") == ["kubectl-mutate"]
    assert _rules("scripts/x.sh", "kubectl -n a rollout restart deploy/b\n") == [
        "kubectl-mutate"
    ]


def test_kubectl_write_hidden_behind_a_quoted_mention_is_flagged():
    for line in [
        "log 'kubectl delete' ; kubectl delete pod x",
        'log "it\'s gone"; kubectl delete pod x',
        "kubectl -nargocd delete pod x",
        "helm upgrade --install x ./chart",
    ]:
        assert _rules("scripts/x.sh", line + "\n") == ["kubectl-mutate"], line


def test_kubectl_in_heredoc_and_resource_names_is_fine():
    script = """\
    cat <<EOF
    Run kubectl delete pod x yourself.
    EOF
    kubectl get deploy scale-test
    kubectl get cm patch-config -n x
    """
    assert _rules("scripts/x.sh", script) == []


def test_kubectl_reads_dry_runs_messages_and_tokens_are_fine():
    for line in [
        "kubectl get pods -n a",
        "kubectl apply --dry-run=client -f x.yaml",
        'echo "run kubectl apply -f x.yaml yourself"',
        "# kubectl delete pod x",
        "kubectl create token sa -n a",
    ]:
        assert _rules("scripts/x.sh", line + "\n") == [], line


# --- force-sync and job-deadline ------------------------------------------

JOB = "projects/svc/resources/setup.yaml"
PLAIN = "kind: Job\nmetadata:\n  name: svc-init\n  annotations:\n"
FORCE = "    argocd.argoproj.io/sync-options: Replace=true,Force=true\n"
HOOK = "    argocd.argoproj.io/hook: Sync\n"
KEPT = PLAIN + "    argocd.argoproj.io/hook-delete-policy: HookSucceeded\n" + FORCE
SPEC = "spec:\n  template:\n    spec:\n      restartPolicy: Never\n"
DEADLINE = SPEC.replace("spec:\n", "spec:\n  activeDeadlineSeconds: 900\n", 1)


def test_force_sync_outside_a_hook_is_flagged():
    for path in [JOB, "projects/svc/chart/templates/_job.tpl", "setup.yml"]:
        assert _rules(path, KEPT + DEADLINE) == ["force-sync"], path
    application = "kind: Application\nspec:\n  syncOptions:\n    - Force=true\n"
    assert _rules(JOB, application) == ["force-sync"]


def test_a_job_without_a_deadline_is_flagged():
    for text in [
        PLAIN + SPEC,
        PLAIN + HOOK + SPEC,
        PLAIN.replace("kind: Job", 'kind: "Job"') + SPEC,
        PLAIN + SPEC + "---\n" + DEADLINE,
        PLAIN + SPEC + '{{- define "other" -}}\n' + DEADLINE,
        PLAIN + SPEC + "      activeDeadlineSeconds: 900\n",
        PLAIN + 'spec:\n  template:\n    {{- include "pod" . | nindent 4 }}\n',
    ]:
        assert _rules(JOB, text) == ["job-deadline"], text
    assert _rules(JOB, KEPT + SPEC) == ["force-sync", "job-deadline"]


def test_other_kinds_and_patches_need_no_deadline():
    for kind in [
        "JobSet",
        "CronJob",
        "Kustomization\npatches: [{target: {kind: Job}}]",
    ]:
        text = PLAIN.replace("kind: Job", f"kind: {kind}") + SPEC
        assert _rules(JOB, text) == [], kind
    assert _rules(JOB, PLAIN + "spec: {}\n---\nkind: Pod\n" + SPEC) == []


def test_a_hook_with_a_deadline_is_fine():
    for hook in [HOOK, '    "helm.sh/hook": pre-install\n']:
        assert _rules(JOB, KEPT + hook + DEADLINE) == [], hook
        assert _rules(JOB, PLAIN + hook + FORCE + DEADLINE) == [], hook
    one_line = "  annotations: {argocd.argoproj.io/hook: Sync, x: Force=true}\n"
    assert _rules(JOB, "kind: Job\nmetadata:\n" + one_line + DEADLINE) == []


def test_only_an_annotation_of_the_same_object_makes_a_hook():
    pod = "spec:\n  template:\n    metadata:\n      annotations:\n    " + HOOK
    for text in [
        KEPT + DEADLINE + "---\n" + PLAIN + HOOK + DEADLINE,
        PLAIN + HOOK + DEADLINE + "---\n" + KEPT + DEADLINE,
        KEPT + DEADLINE + '{{- define "other" -}}\n' + PLAIN + HOOK + DEADLINE,
        pod + KEPT + DEADLINE,
        KEPT + pod + DEADLINE,
        KEPT + "  labels:\n" + HOOK + DEADLINE,
        KEPT + "    text: |\n  " + HOOK + DEADLINE,
        KEPT + '    text: "argocd.argoproj.io/hook: Sync"\n' + DEADLINE,
        KEPT + "    # argocd.argoproj.io/hook: Sync\n" + DEADLINE,
    ]:
        assert _rules(JOB, text) == ["force-sync"], text


def test_a_hook_must_render_with_its_options():
    def rules(*annotations):
        return _rules(JOB, PLAIN + "".join(annotations) + DEADLINE)

    other, one_line = "    a: b\n", "    {{- if .x }}c: d{{ end }}\n"
    else_, end = "    {{- else }}\n", "    {{- end }}\n"
    for word in ["if", "with", "range"]:
        if_ = f"    {{{{- {word} .x }}}}\n"
        for parts in [
            (if_, HOOK, else_, FORCE, end),
            (if_, FORCE, else_, HOOK, end),
            (if_, HOOK, end, FORCE),
            (FORCE, if_, HOOK, end),
            (if_, if_, HOOK, end, other, else_, FORCE, end),
            (if_, FORCE, else_, if_, other, else_, other, end, HOOK, end),
        ]:
            assert rules(*parts) == ["force-sync"], parts
        for parts in [
            (HOOK, if_, FORCE, end),
            (if_, FORCE, end, HOOK),
            (HOOK, if_, other, else_, FORCE, end),
            (if_, FORCE, else_, other, end, HOOK),
            (HOOK, if_, other, else_, other, end, FORCE),
            (FORCE, if_, other, else_, other, end, HOOK),
            (HOOK, one_line, FORCE),
            (FORCE, one_line, HOOK),
        ]:
            assert rules(*parts) == [], parts


def test_argo_rules_skip_comments_tests_and_other_languages():
    assert _rules(JOB, "# Never add Force=true.\nkind: Application\n") == []
    assert _rules(JOB, "kind: Application  # never add Force=true\n") == []
    assert _rules(JOB, "{{- /* Never add Force=true. */ -}}\nkind: Pod\n") == []
    assert _rules("projects/svc/chart/templates/tests/job.yaml", KEPT + SPEC) == []
    assert _rules("projects/a/main.go", 'const o = "Force=true"\n') == []


def test_argo_rules_are_keyed_by_the_object():
    kept, hook = KEPT + SPEC, PLAIN + HOOK + SPEC
    both = ["force-sync", "job-deadline"]
    assert _new(JOB, kept, kept.replace("Replace=true,", "") + "status: {}\n") == []
    assert ratchet.new_findings([(JOB, kept)], [("projects/b/job.yaml", kept)]) == []
    assert _new(JOB, kept, kept.replace("svc-init", "svc-seed")) == both
    assert _new(JOB, kept, kept + "---\n" + kept) == both
    assert _new(JOB, hook, hook.replace("hook: Sync", "hook: PostSync")) == []
    assert _new(JOB, kept, KEPT + HOOK + SPEC) == ["job-deadline"]
    assert _new(JOB, kept, KEPT + HOOK + DEADLINE) == []


# --- Python Session rules -------------------------------------------------

PY = "projects/monolith/x/jobs.py"


def test_sync_session_in_async_def_is_flagged():
    assert _rules(
        PY,
        """\
        async def handler(session):
            rows = session.exec(select(A)).all()
            session.commit()
        """,
    ) == ["sync-session", "sync-session"]


def test_scheduled_coroutines_and_http_sessions_are_fine():
    assert (
        _rules(
            PY,
            """\
            async def fetch(session, urls):
                await asyncio.gather(session.execute(a), session.execute(b))
                asyncio.create_task(session.commit())
                await asyncio.wait_for(session.execute(q), 5)
                async with session.get(url) as resp:
                    pass
                await asyncio.gather(*(session.get(u) for u in urls))
            """,
        )
        == []
    )


def test_awaited_async_session_and_nested_sync_helper_are_fine():
    assert (
        _rules(
            PY,
            """\
            async def handler(session):
                await session.execute(q)

                def _sync(engine):
                    with Session(engine) as session:
                        session.commit()

                await asyncio.to_thread(_sync, engine)
            """,
        )
        == []
    )


def test_session_into_to_thread_is_flagged():
    assert (
        _rules(
            PY,
            """\
        async def handler(session, loop):
            await asyncio.to_thread(_work, session)
            await asyncio.to_thread(_work, session=session)
            await loop.run_in_executor(None, _work, session)
        """,
        )
        == ["session-to-thread"] * 3
    )


def test_session_add_in_loop_is_flagged():
    assert _rules(
        PY,
        """\
        def save(session, rows):
            for r in rows:
                session.add(r)
            session.commit()
        """,
    ) == ["session-add-loop"]


def test_session_add_in_loop_with_per_iteration_commit_is_fine():
    assert (
        _rules(
            PY,
            """\
            def save(session, rows):
                for r in rows:
                    with session.begin_nested():
                        session.add(r)
                while more():
                    session.add(next_row())
                    session.commit()
            """,
        )
        == []
    )


def test_unparseable_python_is_skipped():
    assert _rules(PY, "def (:\n") == []


# --- ratchet semantics ----------------------------------------------------


def test_existing_findings_are_grandfathered():
    before = 'U = "a.svc.cluster.local"\n'
    after = '"""Doc."""\nU = "a.svc.cluster.local"\n'
    assert _new("projects/a/a.py", before, after) == []


def test_a_second_copy_of_a_grandfathered_line_is_new():
    before = 'U = "a.svc.cluster.local"\n'
    after = before + before
    assert _new("projects/a/a.py", before, after) == ["svc-url"]


def test_new_file_counts_every_finding():
    assert _new("scripts/x.sh", None, "kubectl delete ns a\n") == ["kubectl-mutate"]


def test_rename_keeps_grandfathered_findings():
    body = 'U = "a.svc.cluster.local"\n'
    found = ratchet.new_findings(
        [("projects/a/a.py", body)], [("projects/b/a.py", body)]
    )
    assert found == []


ASYNC_COMMIT = """\
async def handler(session):
    rows = session.execute(select(A)).scalars().all()
    session.commit()
"""


def test_moving_a_function_between_changed_files_is_not_new():
    found = ratchet.new_findings(
        [("projects/m/a.py", ASYNC_COMMIT), ("projects/m/b.py", "")],
        [("projects/m/a.py", ""), ("projects/m/b.py", ASYNC_COMMIT)],
    )
    assert found == []


def test_reformatting_a_grandfathered_call_is_not_new():
    reflowed = """\
async def handler(session):
    rows = (
        session.execute(
            select(A),
        )
        .scalars()
        .all()
    )
    session.commit()  # noqa: E501
"""
    assert _new(PY, ASYNC_COMMIT, reflowed) == []


def test_a_new_call_in_the_same_function_is_new():
    grown = ASYNC_COMMIT + "    session.flush()\n"
    assert _new(PY, ASYNC_COMMIT, grown) == ["sync-session"]


def git(*args):
    subprocess.run(
        ["git", "-c", "user.name=test", "-c", "user.email=test@example.org", *args],
        check=True,
    )


def test_main_reports_argo_objects_and_reads_helm_templates(
    tmp_path, monkeypatch, capsys
):
    monkeypatch.chdir(tmp_path)
    git("init", "-q")
    git("commit", "-qm", "base", "--allow-empty")
    (tmp_path / "_job.tpl").write_text(KEPT + SPEC)
    (tmp_path / "hook.yaml").write_text("a: b\n---\n" + PLAIN + HOOK + SPEC)
    allowed = PLAIN.replace(
        "\n", "  # ratchet-allow: job-deadline (runs for days)\n", 1
    )
    (tmp_path / "allowed.yaml").write_text(allowed + SPEC)
    git("add", ".")
    git("commit", "-qm", "jobs")
    assert ratchet.main(["HEAD~1"]) == 1
    report = capsys.readouterr().err
    assert "_job.tpl:6: [force-sync]" in report
    assert "_job.tpl:1: [job-deadline]" in report
    assert "hook.yaml:3: [job-deadline]" in report
    assert "allowed.yaml" not in report


def test_discovery_promotion_cannot_supply_replacement_key(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)

    git("init", "-q")
    files = tmp_path / "projects/factory/chart/files"
    files.mkdir(parents=True)
    key = files / "push-discovery.pem"
    key.write_text("enrolled key")
    git("add", ".")
    git("commit", "-qm", "enroll")
    (files / "push-discovery.json").write_text('{"binding":"candidate"}')
    git("add", ".")
    git("commit", "-qm", "promote")
    assert ratchet.discovery_key_problem("HEAD~1", "HEAD") is None
    key.write_text("replacement key")
    git("commit", "-qam", "replace")
    assert ratchet.discovery_key_problem("HEAD~2", "HEAD")
    (files / "push-discovery.json").write_text('{"baseline":"original"}')
    git("commit", "-qam", "restore baseline")
    assert ratchet.discovery_key_problem("HEAD~1", "HEAD")
