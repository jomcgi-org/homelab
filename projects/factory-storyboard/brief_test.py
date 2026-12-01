from brief import brief_text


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
