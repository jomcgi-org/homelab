"""Remove the factory's own instructions from an issue brief before it is published.

A brief carries lines for the coding agent: the commit trailer to use, the
GitHub issue it came from, and an activation record. A reader of the public
page learns nothing from them, and the page shows the same facts in the
issue's timeline.
"""

import re

# Each pattern matches one whole line of agent instructions.
_INSTRUCTION_LINES = [
    # Put `Refs HOME-1` in the commit message.  (and the "this issue's key" forms)
    re.compile(
        r"Put `Refs [^`\n]{1,40}`(?: \(this issue's key\))? in the commit message"
        r"(?: \(this issue's key\))?\.?"
    ),
    # Activation records: the PR and the commit are in the timeline.
    re.compile(r"(?:Merged PR|Delivered head):\s*\S{1,300}"),
]
# A sentence of agent instructions inside a longer line.
_INSTRUCTION_SENTENCES = [
    re.compile(r"\s*Put `Refs [^`\n]{1,40}` in the commit message\."),
    re.compile(
        r"\s*The issue text follows; read the files and docs it names in the "
        r"repository before changing anything\."
    ),
]
_COMMENT = re.compile(r"<!--.*?-->", re.DOTALL)
# A link to the private tracker keeps only its text, an issue key.
_TRACKER_LINK = re.compile(
    r"\[([A-Z][A-Z0-9]{1,9}-\d{1,6})\]\(https://factory-plan\.jomcgi\.dev/[^)\s]{0,300}\)"
)


def brief_text(description: str) -> str:
    """The brief as a reader sees it: the issue text without agent instructions."""
    text = _COMMENT.sub("", description.replace("\r\n", "\n"))
    text = _TRACKER_LINK.sub(r"\1", text)
    lines = []
    for line in text.split("\n"):
        stripped = line.strip()
        if any(pattern.fullmatch(stripped) for pattern in _INSTRUCTION_LINES):
            continue
        for pattern in _INSTRUCTION_SENTENCES:
            line = pattern.sub("", line)
        if stripped and not line.strip():
            continue
        lines.append(line.rstrip())
    # Removed lines leave no run of blank lines at the start, end or middle.
    return re.sub(r"\n{3,}", "\n\n", "\n".join(lines)).strip("\n")


# The reviewer check's provenance footer: one line. A finding can follow it,
# for example on a check that ended without a report.
_REVIEW_FOOTER = re.compile(
    r"^Reviewed [0-9a-f]{7,40} by the kagent agent [^\n]*$", re.MULTILINE
)
# The reviewer's merge queue history: its marker and the rest of that line.
_ENQUEUED = re.compile(r"<!-- factory-review:enqueued -->[^\n]*")
# Help text for the coder: what each kind of blocking finding asks for.
_KIND_HELP = re.compile(r"^What each kind asks for:\n\n(?:- .*\n?)*", re.MULTILINE)
# The footer line of the reviewer's PR comment.
_SUB_LINE = re.compile(r"^<sub>.*</sub>[ \t]*$", re.MULTILINE)


def review_findings(title: str, summary: str) -> str:
    """A reviewer verdict as a reader sees it: the check title and the findings.

    The check summary carries hidden state markers, a footer that names the
    agent and its task, merge queue history and help text for the coder.
    None of them is a finding.
    """
    text = _ENQUEUED.sub("", summary.replace("\r\n", "\n"))
    text = _COMMENT.sub("", text)
    text = _REVIEW_FOOTER.sub("", text)
    text = _KIND_HELP.sub("", text)
    text = _SUB_LINE.sub("", text)
    text = "\n".join(line.rstrip() for line in text.split("\n"))
    text = re.sub(r"\n{3,}", "\n\n", text).strip("\n")
    return "\n\n".join(part for part in (title.strip(), text) if part)
