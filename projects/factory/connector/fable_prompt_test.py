from pathlib import Path


def test_informal_proof_contract():
    prompt = Path(__file__).with_name("fable.md").read_text()
    heading = "## Informal proof"
    assert heading in prompt.splitlines()
    section = prompt.split(heading, 1)[1].split("\n## ", 1)[0]
    assert len((heading + section).strip().splitlines()) <= 10
    prose = " ".join(section.split())
    for requirement in (
        "catalogue rows",
        "spec invariants as hypotheses",
        "plain-language proof for each invariant",
        "guard, effect and failure modes",
        "every unsupported step into a test",
        "existing evidence rules",
        "proof in the proposal `body`",
        "only supporting repository URLs in `evidence`",
        "entire `body` within 2,000 UTF-8 bytes",
        "required reproduction steps and observed failure fit in the same budget",
    ):
        assert requirement in prose
