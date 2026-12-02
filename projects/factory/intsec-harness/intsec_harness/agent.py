# Copyright 2026 Anthropic PBC
# SPDX-License-Identifier: Apache-2.0
# Modified for the homelab repository: local CLI, injectable backend.
"""Agent backends.

A backend takes one agent turn: a role, a prompt and a working directory, and
returns the text of the agent's final tagged message. The pipeline only sees
this interface, so tests inject a deterministic fake and production uses
``ClaudeCLI``.

``ClaudeCLI`` runs ``claude -p --output-format stream-json`` in the working
directory. Upstream ran it through ``docker exec`` into a gVisor container.
Here the harness itself runs inside the sandbox pod, so the CLI runs locally.
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
from typing import Protocol

SANDBOX_ENV = "INTSEC_SANDBOX"
DEFAULT_TOOLS = ["Read", "Grep", "Glob", "Bash", "Write", "Edit"]


class Backend(Protocol):
    def __call__(self, role: str, prompt: str, workdir: str, tag: str) -> str:
        """Run one agent. Return the text of the last message holding ``<tag>``."""


def parse_xml_tag(text: str, tag: str) -> str | None:
    """Content of the first <tag>...</tag>. Tags are markers in prose, not XML."""
    m = re.search(rf"<{re.escape(tag)}>(.*?)</{re.escape(tag)}>", text, re.DOTALL)
    return m.group(1).strip() if m else None


def parse_test_file(text: str) -> tuple[str, str] | None:
    """The (path, content) of a <test_file path="...">...</test_file> block."""
    m = re.search(r'<test_file path="([^"]+)">\n?(.*?)</test_file>', text, re.DOTALL)
    return (m.group(1).strip(), m.group(2)) if m else None


def _blocks_to_text(content) -> str:
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "\n".join(
            b.get("text", "")
            for b in content
            if isinstance(b, dict) and b.get("type") == "text"
        )
    return ""


def find_tagged_message(messages: list[dict], tag: str) -> str:
    """The most recent assistant text that holds <tag>, else the last one.

    Agents often emit their tags and then a short "Done" message, so the last
    message alone is not enough.
    """
    needle = f"<{tag}>"
    last = ""
    for msg in reversed(messages):
        if msg.get("type") != "assistant":
            continue
        text = _blocks_to_text(msg.get("message", {}).get("content"))
        if not last:
            last = text
        if needle in text:
            return text
    return last


def permission_mode() -> str:
    """bypassPermissions inside the sandbox pod, else the auto classifier."""
    return "bypassPermissions" if os.environ.get(SANDBOX_ENV) else "auto"


class ClaudeCLI:
    """Run each agent as one headless Claude Code session."""

    def __init__(
        self,
        model: str,
        *,
        system_prompt: str,
        plugin_dirs: list[str] | None = None,
        max_turns: dict[str, int] | None = None,
        transcript_dir: str | None = None,
        claude_bin: str = "claude",
    ) -> None:
        self.model = model
        self.system_prompt = system_prompt
        self.plugin_dirs = plugin_dirs or []
        self.max_turns = {"find": 400, "grade": 60, **(max_turns or {})}
        self.transcript_dir = transcript_dir
        self.claude_bin = claude_bin
        self._runs = 0

    def __call__(self, role: str, prompt: str, workdir: str, tag: str) -> str:
        cmd = [
            self.claude_bin,
            "-p",
            "--verbose",
            "--output-format",
            "stream-json",
            "--permission-mode",
            permission_mode(),
            "--model",
            self.model,
            "--max-turns",
            str(self.max_turns.get(role, 60)),
            "--tools",
            ",".join(DEFAULT_TOOLS),
            "--strict-mcp-config",
            "--setting-sources",
            "",
            "--system-prompt",
            self.system_prompt,
        ]
        for d in self.plugin_dirs:
            cmd += ["--plugin-dir", d]
        cmd.append(prompt)

        self._runs += 1
        transcript = None
        if self.transcript_dir:
            os.makedirs(self.transcript_dir, exist_ok=True)
            path = os.path.join(self.transcript_dir, f"{self._runs:03d}-{role}.jsonl")
            transcript = open(path, "w")
        env = {**os.environ, "CLAUDECODE": ""}
        messages: list[dict] = []
        try:
            proc = subprocess.Popen(
                cmd,
                cwd=workdir,
                env=env,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                text=True,
            )
            assert proc.stdout
            for line in proc.stdout:
                line = line.strip()
                if not line:
                    continue
                try:
                    msg = json.loads(line)
                except json.JSONDecodeError:
                    continue
                messages.append(msg)
                if transcript:
                    transcript.write(line + "\n")
                    transcript.flush()
                if msg.get("type") == "result":
                    # Background tasks can keep the stream open after the
                    # result, so stop on the first result.
                    if msg.get("is_error"):
                        print(
                            f"[{role}] agent error: {msg.get('subtype')}",
                            file=sys.stderr,
                        )
                    proc.terminate()
                    break
            proc.wait()
        finally:
            if transcript:
                transcript.close()
        return find_tagged_message(messages, tag)
