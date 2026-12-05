"""Record Claude session exit and invalidate it on start or resume."""

import fcntl
import json
import os
import sys
from pathlib import Path
from uuid import UUID


def record(event, state):
    session = event["session_id"]
    if str(UUID(session)) != session:
        raise ValueError("invalid session UUID")
    marker = state / session
    with (state / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if event["hook_event_name"] == "SessionEnd":
            marker.touch()
            (state / (session + ".active")).unlink(missing_ok=True)
        else:
            (state / (session + ".active")).touch()
            marker.unlink(missing_ok=True)


def cutover(state):
    with (state / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        cutoff = state.parent / "legacy-cutoff"
        if cutoff.exists():
            raise FileExistsError(cutoff)
        for marker in state.glob("*.active"):
            marker.unlink()
        cutoff.touch(exist_ok=False)


if __name__ == "__main__" and os.getuid() == 1000:
    state = Path("/var/lib/claude-scratch-gc/completed")
    if sys.argv[1:] == ["--cutover"]:
        cutover(state)
    else:
        record(json.load(sys.stdin), state)
