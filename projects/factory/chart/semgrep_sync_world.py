"""Run files/semgrep_sync.py one step of specs/semgrep_sync.tla at a time.

Each run of the script is a thread that stops in front of its next effect on
one secret finding: the drain of its outbox entry, the save of that entry, the
POST of its issue, or a PATCH. A test names the TLA+ action, the run moves, and
the world checks the invariants of the model on what the fakes show. Only one
thread moves at a time, so a schedule always plays the same way.

SYNC_SCRIPT selects another copy of the script.
"""

import functools
import hashlib
import importlib.util
import json
import os
import shutil
import threading
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.error import HTTPError, URLError

SCRIPT = os.getenv("SYNC_SCRIPT", Path(__file__).parent / "files/semgrep_sync.py")
KEY = "secrets/s"
BACKLOG, DONE = 1, 2


@functools.cache
def load():
    spec = importlib.util.spec_from_file_location("semgrep_sync", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class Killed(BaseException):
    """The container is gone at this point."""


class Run(threading.Thread):
    """One run of the script. at is the effect that it waits in front of."""

    def __init__(self, world, view, marks):
        super().__init__(daemon=True)
        self.world, self.view, self.marks = world, view, marks
        self.at, self.error = None, None
        self.turn, self.parked = threading.Semaphore(0), threading.Semaphore(0)

    def run(self):
        self.turn.acquire()
        try:
            self.world.sync(self)
        except Killed:
            pass
        except Exception as error:
            self.error = error
        self.at = "end"
        self.parked.release()

    def stop(self, effect):
        """In the run's thread: wait in front of an effect for the answer."""
        self.at = effect
        self.parked.release()
        self.turn.acquire()
        if self.answer == "kill":
            raise Killed
        return self.answer

    def go(self, answer="ok"):
        """In the test: give the answer and wait for the next stop."""
        self.answer = answer
        self.turn.release()
        assert self.parked.acquire(timeout=60), f"NeverStuck: hangs at {self.at}"


class Disk:
    """What a power loss leaves of the state folder.

    A name survives after an fsync of its folder, and its content after an
    fsync of the file. Without the second the file comes back empty.
    """

    def __init__(self, root):
        self.root, self.synced, self.folders = root, set(), {}

    @staticmethod
    def file(path):
        with open(path, "rb") as file:
            return os.fstat(file.fileno()).st_ino, file.read()

    def fsync(self, fd):
        path = Path(os.readlink(f"/proc/self/fd/{fd}"))
        if not path.is_dir():
            self.synced.add(self.file(path))
            return
        folder = self.folders[path] = {}
        for child in path.iterdir():
            if child.is_dir():
                folder[child.name] = None
            else:
                found = self.file(child)
                folder[child.name] = found[1] if found in self.synced else b""

    def write(self, path, content):
        with open(path, "wb") as file:
            file.write(content)
        self.synced.add(self.file(path))

    def power_loss(self):
        shutil.rmtree(self.root)
        kept, self.folders = self.folders, {}
        lost = [self.root]
        while lost:
            folder = lost.pop()
            folder.mkdir()
            self.folders[folder] = kept.get(folder, {})
            for name, content in self.folders[folder].items():
                if content is None:
                    lost.append(folder / name)
                else:
                    self.write(folder / name, content)


class Reply:
    """An HTTP reply with a JSON body."""

    headers = {}

    def __init__(self, rows=()):
        self.rows = list(rows)

    def __enter__(self):
        return self

    def __exit__(self, *args):
        pass

    def read(self):
        return json.dumps(self.rows).encode()


class World:
    """The tracker, Alertmanager, the state volume and the runs of the script."""

    def __init__(self, monkeypatch, root):
        self.module = load()
        self.state = root / "state"
        self.state.mkdir()
        self.disk = Disk(self.state)
        name = hashlib.sha256(KEY.encode()).hexdigest()
        self.entry = self.state / "new-secrets" / name
        self.runs = {}
        self.issues = []
        self.late = None  # the POST that no run waits for
        self.alerts = []  # [labels, "waiting" or "held"]
        self.out = []  # the labels of each alert that reached Discord
        self.damaged = False  # the entry was damaged, not by a power loss
        self.now = 1e9
        self.missed = None  # since when each poll missed the finding
        self.record = None  # since when the script knows that
        drain, open_file = self.module.drain, Path.open

        def stop_drain(*args, **kwargs):
            self.stop("drain")
            return drain(*args, **kwargs)

        def stop_save(path, mode="r", *args, **kwargs):
            if "w" in mode and (
                self.stop("save") != "ok"
                if path.stem == name
                else "full" in threading.current_thread().marks
            ):
                raise OSError("disk full")
            return open_file(path, mode, *args, **kwargs)

        monkeypatch.setattr(self.module, "time", lambda: self.now, raising=False)
        monkeypatch.setattr(self.module, "urlopen", self.alertmanager)
        monkeypatch.setattr(self.module, "drain", stop_drain)
        monkeypatch.setattr(Path, "open", stop_save)
        monkeypatch.setattr(os, "fsync", self.disk.fsync)

    # The fakes, called by the script.

    @staticmethod
    def stop(effect):
        return threading.current_thread().stop(effect)

    def sync(self, run):
        def row(name, status):
            return {
                "id": name,
                "repository": {"name": "jomcgi-org/homelab"},
                "ref": "refs/heads/main",
                "findingPath": "src/" + name,
                "status": "FINDING_STATUS_" + status,
            }

        rows = [row("closed", "FIXED")]  # a product with no rows is skipped
        if "other" in run.marks:
            rows.append(row("other", "OPEN"))
        if run.view != "missing":
            rows.append(row("s", run.view.upper()))

        def semgrep(path):
            if path == "":
                return {"deployments": [{"slug": "org", "id": 17}]}
            return {"findings": rows if "/secrets?" in path else []}

        self.module.sync(
            semgrep, "org", self.tracker, self.module.send_alert, self.state / "auth"
        )

    def tracker(self, path, method="GET", body=None):
        if method == "POST":
            if body["finding"] != KEY:
                self.stop("other")
                raise HTTPError(path, 500, "", {}, None)
            answer = self.stop("post")
            if answer in ("ok", "lost"):
                self.create(body)
            if answer == "late":
                self.late = body
            if answer == "lost":
                raise HTTPError(path, 504, "", {}, None)
            if answer != "ok":
                raise TimeoutError
            return {}
        if method == "PATCH":
            number = int(path.split("/")[2])
            if self.stop(number) != "ok":
                raise HTTPError(path, 500, "", {}, None)
            self.issues[number - 1].update(body)
            return {}
        if path == "/me":
            user = {"username": "intsec-sync", "isAgent": True, "id": "bot"}
            return {"authenticated": True, "user": user}
        if path == "/projects/INTSEC":
            states = {BACKLOG: "backlog", DONE: "completed"}
            return {
                "labels": [{"name": "semgrep", "id": 5}],
                "columns": [{"id": i, "stateType": s} for i, s in states.items()],
            }
        if path.endswith("/archived"):
            return []
        if path.endswith("/board"):
            return {"issues": [dict(issue) for issue in self.issues]}
        return {"items": [{"action": "created", "actorUserId": "bot"}]}

    def create(self, body):
        self.issues.append(
            {
                "id": len(self.issues) + 1,
                "title": "Semgrep " + body["finding"],
                "description": body["description"],
                "columnId": BACKLOG,
                "labelIds": [5],
            }
        )

    def alertmanager(self, request, timeout):
        if threading.current_thread().answer == "down":
            raise URLError("refused")
        if isinstance(request, str):
            now = datetime.now(timezone.utc)
            age = {"waiting": timedelta(0), "held": timedelta(minutes=15)}
            return Reply(
                {"labels": labels, "updatedAt": (now - age[state]).isoformat()}
                for labels, state in self.alerts
            )
        for alert in json.loads(request.data):
            if alert["labels"] not in [labels for labels, _ in self.alerts]:
                self.alerts.append([alert["labels"], "waiting"])
        return Reply()

    # The variables and the invariants of the model, as the fakes show them.

    @property
    def open_issues(self):
        return [i["id"] for i in self.issues if i["columnId"] == BACKLOG]

    @property
    def on_disk(self):
        return self.entry.name in self.disk.folders.get(self.entry.parent, {}) and (
            self.entry.parent.name in self.disk.folders.get(self.state, {})
        )

    def check(self, step):
        found = {
            "AlertNeedsIssue": self.issues or not (self.alerts or self.out),
            "AlertStaysOwed": self.out
            or not self.issues
            or (self.entry.exists() and self.on_disk),
            "CloseNeedsTwoPolls": not any(
                run.hasty and run.at == run.mine for run in self.runs.values()
            ),
        }
        for number, run in list(self.runs.items()):
            if run.at != "end":
                continue
            del self.runs[number]
            if run.clean:
                found["CleanRunMirrors"] = len(self.open_issues) == run.expected
            if run.heard:
                owes = self.issues or (run.view != "missing" and self.entry.exists())
                found["CleanRunAlerts"] = self.out or self.alerts or not owes
        broken = [name for name, holds in found.items() if not holds]
        assert not broken, f"{broken} after {step}"

    # The actions of the model. The last word of a step is the answer that the
    # run gets from outside, "ok" without one.

    def play(self, *steps):
        for step in steps:
            action, *args = step.split()
            getattr(self, action)(*(int(a) if a.isdigit() else a for a in args))
            self.check(step)

    def settle(self):
        """Nothing goes wrong any more, and two runs repair whatever is left."""
        for number in list(self.runs):
            self.Kill(number)
        self.late = None
        for _ in range(2):
            self.Poll(1, "open")
            while 1 in self.runs:
                self.runs[1].go()
                self.check("a step of a calm run")
            self.GroupWait()
        assert self.out and not self.entry.exists()
        assert len(self.open_issues) == 1
        files = {labels["file"] for labels in self.out}
        assert self.damaged or files == {"src/s"}, "the alert has no details"

    def move(self, number, effect, answer="ok"):
        run = self.runs[number]
        assert run.at == effect, f"run {number} is at {run.at}, not {effect}"
        run.clean = run.clean and answer in ("ok", "down")
        run.heard = run.heard and answer == "ok"
        run.go(answer)

    def agreed(self, began):
        return began is not None and self.now - began >= 600

    def Poll(self, number, view, *marks):
        """The listing shows the finding open or fixed, or it is missing.

        soon: the run starts 2 s after the one before it, not 15 minutes.
        full: the disk has no room for its record. other: a write for another
        finding fails.
        """
        self.now += 2 if "soon" in marks else 900
        run = Run(self, view, marks)
        run.clean = run.heard = not self.late and not self.runs
        for other in self.runs.values():
            other.clean = other.heard = False
        opened = self.open_issues
        run.mine = min(opened or [i["id"] for i in self.issues], default=None)
        run.twins = [i for i in opened if i != run.mine]
        missing = view == "missing" and bool(opened)
        saved = "full" not in marks
        run.hasty = missing and not self.agreed(self.missed)
        closes = saved and self.agreed(self.record)
        owed = view == "fixed" and not self.issues and self.entry.exists()
        run.expected = view == "open" or owed or (missing and not closes)
        self.missed = (self.missed or self.now) if view == "missing" else None
        self.record = (self.record or self.now) if missing and saved else None
        self.runs[number] = run
        run.start()
        run.go()

    def Drain(self, number, answer="ok"):
        """The answer "down" means that Alertmanager refuses each request."""
        self.move(number, "drain", answer)

    AlertNew = Drain

    def OtherFails(self, number):
        self.move(number, "other")

    def SaveEntry(self, number, answer="ok"):
        """The answer "full" means that the disk has no room."""
        self.move(number, "save", answer)

    def Post(self, number, answer="ok"):
        """The POST of the issue commits, except for these answers.

        lost: it commits, but a gateway gives up on the reply. refused: it does
        not commit. late: it can still commit after the run gave up on it.
        """
        self.move(number, "post", answer)

    def Patch(self, number, answer="ok"):
        self.move(number, self.runs[number].mine, answer)

    def CloseTwin(self, number, answer="ok"):
        self.move(number, self.runs[number].twins.pop(0), answer)

    def Kill(self, number):
        self.runs.pop(number).go("kill")

    def LatePost(self, answer="commits"):
        body, self.late = self.late, None
        if answer == "commits":
            self.create(body)

    def PowerLoss(self):
        for number in list(self.runs):
            self.Kill(number)
        self.disk.power_loss()

    def Damage(self):
        self.damaged = True
        self.disk.write(self.entry, b"\0" * 8)
        if self.on_disk:
            self.disk.folders[self.entry.parent][self.entry.name] = b"\0" * 8

    def GroupWait(self):
        for alert in self.alerts:
            if alert[1] == "waiting":
                alert[1] = "held"
                self.out.append(alert[0])

    def AlertmanagerRestart(self):
        self.alerts.clear()
        for run in self.runs.values():
            run.heard = False
