"""SYNTHETIC FIXTURE for the intsec-harness test.

This is the clean copy of the planted fixture. This is not production code.
"""

import subprocess


def greet(name: str) -> str:
    return subprocess.run(
        ["echo", "hello", name], capture_output=True, text=True, check=False
    ).stdout
