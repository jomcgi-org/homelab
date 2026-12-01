from brief import brief_text, review_findings


def test_drops_the_commit_trailer_instruction():
    for line in [
        "Put `Refs HOME-648` in the commit message.",
        "Put `Refs #8010` in the commit message.",
        "Put `Refs HOME-9` in the commit message (this issue's key).",
        "Put `Refs HOME-9` (this issue's key) in the commit message.",
    ]:
        assert (
            brief_text(f"{line}\n\n**Problem.** It breaks.")
            == "**Problem.** It breaks."
        )


def test_keeps_where_the_issue_came_from():
    text = (
        "Tracked in https://github.com/jomcgi-org/homelab/issues/8010. "
        "Put `Refs #8010` in the commit message. The issue text follows; read "
        "the files and docs it names in the repository before changing anything.\n\n"
        "Body."
    )
    assert brief_text(text) == (
        "Tracked in https://github.com/jomcgi-org/homelab/issues/8010.\n\nBody."
    )


def test_drops_activation_records_and_keeps_the_original_issue():
    text = "\n".join(
        [
            "Put `Refs HOME-648` in the commit message.",
            "Original issue: [HOME-331](https://factory-plan.jomcgi.dev/issue/509)",
            "Merged PR: https://github.com/jomcgi-org/homelab/pull/8314",
            "",
            "Delivered head: https://github.com/jomcgi-org/homelab/commit/a41b58f798",
            "<!-- factory-activation work-item=136 -->",
            "",
            "Poll every 15 minutes.",
        ]
    )
    assert brief_text(text) == "Original issue: HOME-331\n\nPoll every 15 minutes."


def test_keeps_text_that_only_mentions_the_words():
    text = "Merged PR numbers come from the connector.\nPut the key in `Refs`."
    assert brief_text(text) == text


def test_removes_a_comment_across_lines():
    assert brief_text("a\n<!-- one\ntwo -->\nb") == "a\n\nb"


# The shape of a factory review check summary (PR #8824, head 942a5759).
REVIEW_SUMMARY = """Reviewed all seven changed files at 942a5759.

### Blocking

- **high** HOME-924: stated problem not addressed (`HOME-924:goal`): The goal check found a gap.
  Raised in the previous review and still present.

What each kind asks for:

- **Defect**: change the code so that the failure no longer occurs.

### Optional

- **low** HOME-924 criterion 2: to check after rollout (`HOME-924:goal:criterion-2`).

<!-- factory-review:ticket-reply-reviewed 2060 -->

Reviewed 942a5759c007 by the kagent agent `factory-r-homelab-review/homelab-reviewer` \
as task `01a222b7-4e6a-72da-b662-eb47760e8e71`. The reviewer service decides the \
conclusion from the findings' severities.

<!-- factory-review:enqueued -->Enqueued at 2026-11-28T15:00:00Z."""


def test_review_findings_keep_only_the_findings():
    assert review_findings("2 blocking findings", REVIEW_SUMMARY) == (
        "2 blocking findings\n\n"
        "Reviewed all seven changed files at 942a5759.\n\n"
        "### Blocking\n\n"
        "- **high** HOME-924: stated problem not addressed (`HOME-924:goal`): "
        "The goal check found a gap.\n"
        "  Raised in the previous review and still present.\n\n"
        "### Optional\n\n"
        "- **low** HOME-924 criterion 2: to check after rollout "
        "(`HOME-924:goal:criterion-2`)."
    )


def test_review_findings_keep_a_finding_after_the_footer():
    # A check that ended without a report appends a finding after the footer.
    summary = (
        "Attempt 3 of 3 ended without a report: timeout\n\n"
        "The reviewer gave up after 3 attempts; push a new commit to review again.\n\n"
        "Reviewed 942a5759c007 by the kagent agent `ns/reviewer` as task `t`. "
        "The reviewer service decides the conclusion from the findings' severities.\n\n"
        "**medium** `semgrep:unverified`: Semgrep was unavailable."
    )
    assert review_findings("No review report", summary) == (
        "No review report\n\n"
        "Attempt 3 of 3 ended without a report: timeout\n\n"
        "The reviewer gave up after 3 attempts; push a new commit to review again.\n\n"
        "**medium** `semgrep:unverified`: Semgrep was unavailable."
    )


def test_review_findings_drop_a_comment_footer_and_markers():
    summary = "<!-- factory-review:comment v1 -->\n### ✅ Approved\n\n<sub><code>8754baa</code></sub>\n"
    assert review_findings("No blocking findings", summary) == (
        "No blocking findings\n\n### ✅ Approved"
    )
    assert review_findings("", "") == ""
