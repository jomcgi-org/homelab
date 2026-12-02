"""SYNTHETIC FIXTURE for the intsec-harness test.

The bug below is planted on purpose. This is not production code.
"""

import subprocess


def greet(name: str) -> str:
    # PLANTED BUG (command injection): name goes into a shell command line.
    cmd = f"echo hello {name}"
    return subprocess.run(  # nosemgrep: planted synthetic bug
        cmd, shell=True, capture_output=True, text=True, check=False
    ).stdout
