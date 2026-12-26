from datetime import UTC, datetime, timedelta
from functools import partial
import hashlib
from io import BytesIO
import json
import os
from pathlib import Path
import random
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

import public_schema
import publisher
import withdrawal
from publisher import (
    _scan_inputs,
    encode,
    public_issue,
    public_texts,
    public_turns,
    publish,
)

SECRET = "ghp_" + "6rQ0cV2qN5mHt8ZkFx9AbR3WgY4DuL7PjE1s"
AWS_KEY = "AKIA" + "Q3EHB5XKT7NW2ZPD"
GCP_KEY = "AIza" + "SyD3x9QmK2vLr8TnWb5Yc7Hf1Gj4Zp6Ua0e"
PLAIN_KEY = "8f4Kq2ZxW9" + "pLm3Tv7Rb1"
KEY_HEADER = "-----BEGIN " + "PRIVATE KEY-----"


ROOT = Path(__file__).parent


@pytest.fixture
def real_schema():
    """The test publishes complete documents, so the schema check stays on."""


@pytest.fixture(autouse=True)
def small_documents(request, monkeypatch):
    """Most tests here publish short stand-ins for the documents.

    They test the scan and the storage, so the schema check is off for them.
    """
    if "real_schema" not in request.fixturenames:
        monkeypatch.setattr(public_schema, "refuse_misfits", lambda bodies: None)


def matching(word):
    return lambda bodies: {i for i, body in enumerate(bodies) if word in body}


@pytest.fixture
def real_gitleaks(monkeypatch):
    binary = os.environ.get("GITLEAKS_BIN")
    if binary:
        monkeypatch.setenv(
            "PATH",
            str(Path(binary).resolve(strict=True).parent)
            + os.pathsep
            + os.environ["PATH"],
        )


@pytest.mark.parametrize(
    "label",
    ["private", "Private", "security", "Security", "INTSEC", "security-finding"],
)
def test_private_and_security_labels_withhold_the_issue(label):
    assert public_issue({"project": "HOME", "labels": ["deferred"]}, {"HOME"})
    assert not public_issue({"project": "OTHER", "labels": []}, {"HOME"})
    assert not public_issue(
        {"project": "HOME", "labels": ["deferred", label]}, {"HOME"}
    )


def test_rule_cases_match_the_connector():
    """publishrule/cases.json is the connector's test too (rule_test.go), so
    its withheld flag and this publisher agree on every case."""
    cases = json.loads(
        (Path(__file__).parent / "publishrule" / "cases.json").read_text()
    )
    assert cases
    for case in cases:
        issue = {"project": case["project"], "labels": case["labels"]}
        assert public_issue(issue) is not case["withheld"], case


def test_redaction_and_whole_turn_withholding():
    turn = dict(number=2, role="assistant", at="2026-11-18T09:00:00Z")
    complete = dict(turn, text="a@test.dev user-7", toolCalls=[], diff="secret")
    (public,) = public_turns([complete], ["user-7"], lambda _: set())
    assert public["text"] == "[redacted] [redacted]"
    assert public["withheld"] is False
    clean = dict(complete, number=3, text="plain", diff="")
    assert public_turns([complete, clean], [], matching(b"secret")) == [
        dict(turn, withheld=True),
        dict(clean, withheld=False),
    ]
    assert public_texts(
        ["user-7 shipped", "a secret"], ["user-7"], matching(b"secret")
    ) == [
        "[redacted] shipped",
        None,
    ]


# invariant: STORYBOARD-1
def test_commit_and_retention():
    s3 = Mock()
    now = datetime.now(UTC)
    before_outage = now - timedelta(hours=24)
    bodies = {"manifest.json": b""}
    s3.put_object.side_effect = lambda **kw: bodies.update({kw["Key"]: kw["Body"]})
    s3.get_object.side_effect = lambda **kw: {"Body": BytesIO(bodies[kw["Key"]])}
    s3.get_paginator.return_value.paginate.return_value = []
    publish(
        s3,
        "factory-public",
        before_outage,
        {"old": True},
        {},
        {},
        {},
        matching(b"leak"),
    )
    old = json.loads(s3.put_object.call_args.kwargs["Body"])["story"]
    s3.reset_mock()
    recent = "objects/" + "b" * 64 + ".json"
    s3.get_paginator.return_value.paginate.return_value = [
        {
            "Contents": [
                {"Key": old, "LastModified": before_outage},
                {"Key": recent, "LastModified": now - timedelta(hours=23, minutes=59)},
            ]
        }
    ]
    s3.head_object.return_value = {"Metadata": {}}
    scanned = []

    def scan(bodies):
        scanned.append(bodies)
        return set()

    publish(s3, "factory-public", now, {"kind": "story"}, {}, {}, {}, scan)
    obj, manifest = [call.kwargs for call in s3.put_object.call_args_list]
    assert obj["Key"] == "objects/" + hashlib.sha256(obj["Body"]).hexdigest() + ".json"
    assert manifest["Key"] == "manifest.json"
    assert json.loads(manifest["Body"])["story"] == obj["Key"]
    # One scan covers every object and the manifest.
    assert scanned == [[obj["Body"], manifest["Body"]]]
    s3.delete_object.assert_not_called()
    mark = s3.copy_object.call_args.kwargs
    assert mark["Key"] == old
    assert mark["CopySource"] == {"Bucket": "factory-public", "Key": old}
    assert mark["MetadataDirective"] == "REPLACE"

    # The post-outage copy starts a new LastModified interval.
    s3.head_object.return_value = {"Metadata": mark["Metadata"], "LastModified": now}
    s3.get_paginator.return_value.paginate.return_value = [
        {"Contents": [{"Key": old, "LastModified": now}]}
    ]
    publish(s3, "factory-public", now + timedelta(seconds=989), {}, {}, {}, {}, scan)
    s3.delete_object.assert_not_called()
    publish(s3, "factory-public", now + timedelta(hours=24), {}, {}, {}, {}, scan)
    s3.delete_object.assert_called_once_with(Bucket="factory-public", Key=old)


# What a cycle can find in place of the last manifest. None is no object.
NO_MANIFEST = {
    "absent": None,
    "empty": b"",
    "not text": b"\xff",
    "no story": b"{}",
    "list": b"[]",
    "number": b'{"story": 1}',
    "no key": b'{"story": "x"}',
    "deep": b"[" * 100_000,
    # json.loads can read this one, and a walk of its values can still fail.
    "deep value": b'{"story": "objects/%s.json", "x": %s}'
    % (b"a" * 64, b"[" * 2000 + b"]" * 2000),
}
each_no_manifest = pytest.mark.parametrize(
    "body", NO_MANIFEST.values(), ids=NO_MANIFEST.keys()
)


class Crash(Exception):
    """The cycle ends here, as on a lost node or a store error."""


class Bucket:
    """The S3 calls of the publisher on an in-memory bucket with its own clock.

    Each write takes a `step`. `crash_after` ends a cycle after that many.
    """

    exceptions = SimpleNamespace(NoSuchKey=KeyError)
    etags = True
    step = timedelta(seconds=1)

    def __init__(self):
        self.now = datetime(2026, 11, 18, 9, tzinfo=UTC)
        self.objects = {}
        self.writes = []
        self.crash_after = None
        self.dropped = {}
        self.committed = set()
        self.started = self.now
        # The marks that a test made, with their times.
        self.aged = {}

    def _write(self, name, key, value):
        if self.crash_after is not None:
            if not self.crash_after:
                self.crash_after = None
                raise Crash
            self.crash_after -= 1
        self.now += self.step
        self.writes.append((name, key))
        if value is not None:
            value = (*value, self.now)
        if key == "manifest.json":
            # The last manifest can be lost or damaged after its commit.
            before = self.committed
            self.objects[key] = value
            self.committed = self.referenced()
            for gone in before - self.committed:
                self.dropped[gone] = self.now
                # Each payload that a manifest drops has a mark of that cycle.
                if gone in self.objects:
                    _, metadata, marked = self.objects[gone]
                    assert metadata == {"dropped": "1"} and marked >= self.started
        elif value is None:
            # A crashed cycle can leave an object that no manifest ever dropped.
            assert key not in self.referenced() | self.committed
            if key in self.dropped:
                assert self.now - self.dropped[key] >= timedelta(seconds=990)
            del self.objects[key]
        else:
            self.objects[key] = value
        # Every committed manifest is complete.
        for live in self.referenced():
            body, _, _ = self.objects[live]
            assert live == f"objects/{hashlib.sha256(body).hexdigest()}.json"

    def referenced(self):
        body, *_ = self.objects.get("manifest.json", (None,))
        if body in NO_MANIFEST.values():
            return set()
        manifest = json.loads(body)
        records = [manifest[name] for name in ("goals", "issues", "sessions")]
        return {manifest["story"], *(key for r in records for key in r.values())}

    def last_manifest(self):
        """Return the last manifest, or None without a complete one."""
        body, *_ = self.objects.get("manifest.json", (None,))
        return None if body in NO_MANIFEST.values() else json.loads(body)

    def marked(self):
        return {key for key, (_, meta, _) in self.objects.items() if meta}

    def get_object(self, Bucket, Key):
        body, _, written = self.objects[Key]
        # The header of the store has whole seconds. Its list has milliseconds.
        return {
            "Body": BytesIO(body),
            "LastModified": written.replace(microsecond=0),
        }

    def head_object(self, Bucket, Key):
        _, metadata, written = self.objects[Key]
        return {"Metadata": metadata, "LastModified": written}

    def get_paginator(self, name):
        def paginate(Bucket, Prefix):
            keys = sorted(key for key in self.objects if key.startswith(Prefix))
            for key in keys:
                body, _, written = self.objects[key]
                entry = {"Key": key, "LastModified": written}
                if self.etags:
                    entry["ETag"] = f'"{hashlib.md5(body).hexdigest()}"'
                yield {"Contents": [entry]}
            yield {}

        return SimpleNamespace(paginate=paginate)

    def put_object(self, Bucket, Key, Body, ContentType):
        assert ContentType == "application/json"
        self._write("put", Key, (Body, {}))

    def copy_object(
        self, Bucket, Key, CopySource, Metadata, MetadataDirective, ContentType
    ):
        assert (MetadataDirective, ContentType) == ("REPLACE", "application/json")
        body, _, _ = self.objects[CopySource["Key"]]
        self._write("mark", Key, (body, Metadata))

    def age_mark(self, key):
        """Put a mark on a payload, with the time of its last write."""
        body, _, written = self.objects[key]
        self.objects[key] = (body, {"dropped": "1"}, written)
        self.aged[key] = written

    def aged_marks(self):
        """Return the marks of `age_mark` that are no later than the manifest."""
        body, _, committed = self.objects.get("manifest.json", (None, {}, None))
        if body in NO_MANIFEST.values():
            return set()
        return {
            key
            for key in self.marked()
            if self.aged.get(key) == self.objects[key][2] <= committed
        }

    def damage_manifest(self, body):
        """Replace the manifest with another body, or remove it."""
        _, metadata, written = self.objects.pop("manifest.json")
        if body is not None:
            self.objects["manifest.json"] = (body, metadata, written)

    def expire(self, key, texts):
        """Run cycles until one deletes the key. Return the time since its drop."""
        while key in self.objects:
            self.now += timedelta(minutes=5)
            self.cycle(texts)
        return self.now - self.dropped[key]

    def delete_object(self, Bucket, Key):
        self._write("delete", Key, None)

    def cycle(self, texts, crash_after=None):
        """Publish a story and these texts, and return the writes of the cycle.

        The first letter of a name decides between goals, issues and sessions.
        Issue i1 names session s1, and so on.
        """
        self.writes, self.crash_after = [], crash_after
        self.started = self.now
        records = {"g": {}, "i": {}, "s": {}}
        for name, text in texts.items():
            records[name[0]][name] = {"text": text}
        for name, goal in records["g"].items():
            goal.update(
                kind="goal", id=name, chapter=[], issueKeys=sorted(records["i"])
            )
        for name, session in records["s"].items():
            session.update(kind="session", id=name, issueKey=f"i{name[1:]}")
        for name, issue in records["i"].items():
            issue.update(kind="issue", key=name)
            issue["timeline"] = [{"kind": "session", "sessionId": f"s{name[1:]}"}]
        story = {
            "kind": "story",
            "issues": [{"issueKey": key} for key in sorted(records["i"])],
            "narrative": [],
            "goals": [],
            "stats": {"records": {"value": len(texts)}},
            "charts": {"issueToMergeHours": [], "reviewRounds": []},
        }
        publish(self, "b", self.now, story, *records.values(), no_scan)
        return self.writes

    def publish(self, *documents):
        """Publish complete documents at the time of the bucket."""
        self.writes, self.started = [], self.now
        publish(self, "b", self.now, *documents, no_scan)

    def withdraw(self, allowed, crash_after=None):
        """Run the withdraw-only step, and return its two counts."""
        self.writes, self.crash_after = [], crash_after
        self.started = self.now
        commit = partial(publish, scan=no_scan)
        return withdrawal.withdraw(self, "b", self.now, allowed, lambda: [], commit)


def key_of(text):
    body = encode({"kind": "session", "text": text, "id": "s1", "issueKey": "i1"})
    return f"objects/{hashlib.sha256(body).hexdigest()}.json"


def test_a_cycle_writes_only_the_objects_that_changed():
    bucket = Bucket()
    texts = {"g1": "goal", "i1": "issue", "s1": "first", "s2": "second"}
    assert len(bucket.cycle(texts)) == 6
    bucket.now += timedelta(minutes=5)
    assert bucket.cycle(texts) == [("put", "manifest.json")]
    bucket.now += timedelta(minutes=5)
    assert bucket.cycle({**texts, "s1": "changed"}) == [
        ("put", key_of("changed")),
        ("mark", key_of("first")),
        ("put", "manifest.json"),
    ]


def test_an_object_that_the_bucket_lost_is_written_again():
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    del bucket.objects[key_of("text")]
    assert bucket.cycle({"s1": "text"}) == [
        ("put", key_of("text")),
        ("put", "manifest.json"),
    ]


def test_an_object_with_other_content_is_written_again_and_logged(caplog):
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    body, *rest = bucket.objects[key_of("text")]
    bucket.objects[key_of("text")] = (body.upper(), *rest)
    caplog.clear()
    assert bucket.cycle({"s1": "text"}) == [
        ("put", key_of("text")),
        ("put", "manifest.json"),
    ]
    assert bucket.objects[key_of("text")][0] == body
    (line,) = caplog.messages
    assert line.startswith(f"{key_of('text')} has the wrong ETag ")
    assert bucket.cycle({"s1": "text"}) == [("put", "manifest.json")]


def test_an_old_object_with_other_content_is_written_again_and_kept():
    bucket = Bucket()
    texts = {"s1": "text", "s2": "unchanged"}
    bucket.cycle(texts)
    body, *rest = bucket.objects[key_of("text")]
    bucket.objects[key_of("text")] = (body.upper(), *rest)
    bucket.now += timedelta(hours=25)
    # The unchanged object has the same age. It gets no write.
    assert bucket.cycle(texts) == [
        ("put", key_of("text")),
        ("put", "manifest.json"),
    ]
    assert not bucket.marked()
    assert bucket.objects[key_of("text")][0] == body


def test_a_bucket_without_etags_gets_every_object_again():
    bucket = Bucket()
    bucket.etags = False
    first = bucket.cycle({"s1": "text"})
    assert len(first) == 3 and bucket.cycle({"s1": "text"}) == first


def test_a_payload_that_returns_loses_its_mark():
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    bucket.cycle({"s1": "changed"})
    assert bucket.marked() == {key_of("text")}
    bucket.cycle({"s1": "text"})
    assert bucket.marked() == {key_of("changed")}


def test_a_failed_manifest_read_stops_the_cycle(monkeypatch):
    bucket = Bucket()
    bucket.cycle({"s1": "text"})

    def unavailable(**kwargs):
        raise OSError("the store is not available")

    monkeypatch.setattr(bucket, "get_object", unavailable)
    with pytest.raises(OSError):
        bucket.cycle({"s1": "changed"})
    assert bucket.writes == []


def test_a_damaged_manifest_is_replaced():
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    bucket.damage_manifest(b"\xff")
    assert len(bucket.cycle({"s1": "text"})) == 3
    assert key_of("text") in bucket.referenced()


# invariant: STORYBOARD-1
@pytest.mark.parametrize("hours", [23, 48])
def test_an_old_mark_on_a_live_payload_does_not_shorten_its_retention(hours):
    # A second publisher, or a manifest put back by hand, can leave a mark on
    # a payload that the manifest references.
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    body, _, written = bucket.objects[key_of("text")]
    bucket.objects[key_of("text")] = (body, {"dropped": "1"}, written)
    bucket.now += timedelta(hours=hours, minutes=59)
    assert ("mark", key_of("text")) in bucket.cycle({"s1": "changed"})
    bucket.now += timedelta(hours=23)
    assert bucket.cycle({"s1": "changed"}) == [("put", "manifest.json")]
    bucket.now += timedelta(hours=1)
    assert ("delete", key_of("text")) in bucket.cycle({"s1": "changed"})


# invariant: STORYBOARD-1
@pytest.mark.parametrize("hours", [23, 48])
@pytest.mark.parametrize("stop", [0, 1, 2, None])
def test_an_old_mark_on_a_live_payload_and_a_cycle_that_stops(hours, stop):
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    bucket.age_mark(key_of("text"))
    bucket.now += timedelta(hours=hours, minutes=59)
    try:
        assert len(bucket.cycle({"s1": "changed"}, crash_after=stop)) == 3
    except Crash:
        assert len(bucket.writes) == stop
    # The mark is some seconds older than the manifest.
    kept = bucket.expire(key_of("text"), {"s1": "changed"})
    assert kept >= timedelta(hours=23, minutes=59)


# invariant: STORYBOARD-1
def test_the_next_cycle_clears_the_mark_that_a_stopped_cycle_left(caplog):
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    with pytest.raises(Crash):
        bucket.cycle({"s1": "changed"}, crash_after=2)
    assert key_of("text") in bucket.marked() & bucket.referenced()
    caplog.clear()
    bucket.now += timedelta(minutes=5)
    assert bucket.cycle({"s1": "text"}) == [
        ("put", key_of("text")),
        ("put", "manifest.json"),
    ]
    assert not bucket.marked()
    assert caplog.messages == [
        f"{key_of('text')} changed after the last manifest: writing it again"
    ]
    bucket.now += timedelta(minutes=5)
    assert bucket.cycle({"s1": "text"}) == [("put", "manifest.json")]
    # A later cycle drops the payload.
    bucket.now += timedelta(hours=25)
    assert ("mark", key_of("text")) in bucket.cycle({"s1": "changed"})
    kept = bucket.expire(key_of("text"), {"s1": "changed"})
    assert kept >= timedelta(hours=23, minutes=59)


def test_an_object_of_the_same_second_as_its_manifest_gets_no_second_write():
    bucket = Bucket()
    bucket.step = timedelta(milliseconds=100)
    bucket.cycle({"s1": "text"})
    written, committed = (
        bucket.objects[key][2] for key in (key_of("text"), "manifest.json")
    )
    assert written.microsecond and written.replace(microsecond=0) == (
        committed.replace(microsecond=0)
    )
    bucket.now += timedelta(minutes=5)
    assert bucket.cycle({"s1": "text"}) == [("put", "manifest.json")]


@each_no_manifest
def test_a_cycle_logs_that_it_has_no_last_manifest(body, caplog):
    bucket = Bucket()
    bucket.objects["objects/notes.json"] = (b"{}", {}, bucket.now)
    bucket.cycle({"s1": "text"})
    bucket.damage_manifest(body)
    caplog.clear()
    bucket.cycle({"s1": "text"})
    state = "absent" if body is None else "not a manifest"
    assert caplog.messages == [
        f"the last manifest is {state}: 2 listed objects count as live"
    ]


def test_only_the_first_of_the_normal_cycles_logs(caplog):
    bucket = Bucket()
    for text in ("text", "text", "changed", "text"):
        bucket.cycle({"s1": text})
        bucket.now += timedelta(hours=25)
    assert caplog.messages == [
        "the last manifest is absent: 0 listed objects count as live"
    ]


# invariant: STORYBOARD-1
@each_no_manifest
def test_a_cycle_without_a_last_manifest_marks_the_payloads_that_it_drops(body):
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    bucket.age_mark(key_of("text"))
    bucket.now += timedelta(hours=25)
    bucket.cycle({"s1": "text"})
    assert key_of("text") in bucket.marked() & bucket.referenced()
    bucket.damage_manifest(body)
    bucket.now += timedelta(minutes=5)
    assert bucket.cycle({"s1": "changed"})[2:] == [
        ("mark", key_of("text")),
        ("put", "manifest.json"),
    ]
    kept = bucket.expire(key_of("text"), {"s1": "changed"})
    assert kept >= timedelta(hours=23, minutes=59)


# invariant: STORYBOARD-1
@each_no_manifest
def test_a_cycle_without_a_last_manifest_starts_each_expiry_again(body):
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    bucket.cycle({"s1": "changed"})
    bucket.damage_manifest(body)
    bucket.now += timedelta(hours=25)
    assert bucket.cycle({"s1": "changed"})[2:] == [
        ("mark", key_of("text")),
        ("put", "manifest.json"),
    ]
    bucket.now += timedelta(hours=23)
    assert bucket.cycle({"s1": "changed"}) == [("put", "manifest.json")]
    bucket.now += timedelta(hours=1)
    assert ("delete", key_of("text")) in bucket.cycle({"s1": "changed"})


def test_the_first_cycle_marks_nothing():
    bucket = Bucket()
    writes = bucket.cycle({"s1": "text"})
    assert [name for name, _ in writes] == ["put", "put", "put"]
    assert writes[1:] == [("put", key_of("text")), ("put", "manifest.json")]


# invariant: STORYBOARD-1
def test_a_payload_that_another_publisher_marks_meanwhile_is_kept(monkeypatch):
    # The bucket holds an old payload that no manifest references and that has
    # no mark. This cycle lists it, and then another publisher marks it.
    bucket = Bucket()
    bucket.cycle({"s1": "text"})
    old = bucket.objects[key_of("text")]
    bucket.now += timedelta(days=2)
    bucket.cycle({"s1": "changed"})
    bucket.objects[key_of("text")] = old
    assert not bucket.marked()
    head = bucket.head_object

    def head_after_the_mark(Bucket, Key):
        source = {"Bucket": Bucket, "Key": Key}
        kind = "application/json"
        bucket.copy_object(Bucket, Key, source, {"dropped": "1"}, "REPLACE", kind)
        return head(Bucket, Key)

    monkeypatch.setattr(bucket, "head_object", head_after_the_mark)
    bucket.cycle({"s1": "changed"})
    assert key_of("text") in bucket.objects


# invariant: STORYBOARD-1
@pytest.mark.parametrize("seed", range(40))
def test_random_cycles_keep_every_manifest_complete(seed):
    """The bucket checks each write of cycles that can crash at any point."""
    choice = random.Random(seed)
    bucket = Bucket()
    # The publisher expires only the objects that it can have written.
    other = {"objects/notes.json": (b"{}", {}, bucket.now)}
    bucket.objects.update(other)
    names = ("g1", "i1", "i2", "s1", "s2")

    def withdraw(crash_after):
        allowed = {name for name in ("i1", "i2") if choice.random() < 0.6}
        manifest = bucket.last_manifest()
        if manifest is None and "manifest.json" in bucket.objects:
            with pytest.raises((KeyError, TypeError, ValueError, RecursionError)):
                bucket.withdraw(allowed)
        else:
            bucket.withdraw(allowed, crash_after)
        if manifest is None or manifest["issues"].keys() <= allowed:
            assert bucket.writes == []
            return
        reduced = bucket.last_manifest()
        assert reduced["generatedAt"] == manifest["generatedAt"]
        assert reduced["issues"].keys() == manifest["issues"].keys() & allowed
        sessions = {f"s{name[1:]}" for name in reduced["issues"]}
        assert reduced["sessions"].keys() == manifest["sessions"].keys() & sessions

    def cycle(crash_after):
        texts = {
            name: f"{name} {choice.randrange(3)}"
            for name in names
            if choice.random() < 0.8
        }
        bucket.cycle(texts, crash_after)

    # Two of three runs hold a usual cycle: 90 runs hold about 60 of them.
    for _ in range(90):
        live = sorted(bucket.referenced())
        if live and choice.random() < 0.3:
            bucket.age_mark(choice.choice(live))
        if "manifest.json" in bucket.objects and choice.random() < 0.1:
            bucket.damage_manifest(choice.choice([*NO_MANIFEST.values()]))
        # Most runs start with the withdraw-only step, and a run can stop in it.
        for action in choice.choice([[cycle], [withdraw], [withdraw, cycle]]):
            aged = bucket.aged_marks()
            try:
                action(choice.choice([None, None, choice.randrange(8)]))
                # A complete commit leaves no mark on a payload that it publishes,
                # but it cannot see a mark that is no later than the last manifest.
                # A step that finds nothing to withdraw writes nothing.
                if action is cycle or bucket.writes:
                    assert bucket.marked() & bucket.referenced() <= aged
            except Crash:
                break
        bucket.now += choice.choice(
            [timedelta(minutes=5), timedelta(hours=1), timedelta(hours=13)]
        )
    # A day after its mark, everything that no manifest references is gone.
    for _ in range(3):
        bucket.now += timedelta(days=1)
        bucket.cycle({"s1": "s1 0"})
    live = bucket.referenced() | {"manifest.json"}
    assert bucket.objects == {key: bucket.objects[key] for key in live} | other


def test_secret_in_any_object_writes_nothing():
    s3 = Mock()
    sessions = {"session-1": {"kind": "session", "text": "leak"}}
    with pytest.raises(ValueError, match="secret detected"):
        publish(s3, "b", datetime.now(UTC), {}, {}, {}, sessions, matching(b"leak"))
    s3.put_object.assert_not_called()
    s3.delete_object.assert_not_called()


def test_real_gitleaks_hit_withholds_only_the_matching_turn(real_gitleaks):
    header = dict(at="2026-11-18T09:00:00Z", role="assistant")
    turns = [
        dict(header, number=n, text=f"sample output {n}", toolCalls=[], diff="")
        for n in range(1, 4)
    ]
    turns[1]["diff"] = SECRET
    assert public_turns(turns, []) == [
        dict(turns[0], withheld=False),
        dict(header, number=2, withheld=True),
        dict(turns[2], withheld=False),
    ]
    assert public_texts(["Ship it", "token " + SECRET], []) == ["Ship it", None]
    assert public_turns([], []) == []


def test_real_gitleaks_stops_a_publication(real_gitleaks):
    s3 = Mock()
    with pytest.raises(ValueError, match="secret detected"):
        publish(s3, "b", datetime.now(UTC), {"text": SECRET}, {}, {}, {})
    s3.put_object.assert_not_called()


@pytest.mark.parametrize(
    "text",
    [f"Output:\n{AWS_KEY}\nDone.", f"name\t{AWS_KEY}", f'const t = "{GCP_KEY}";'],
    ids=["line break", "tab", "quotes"],
)
def test_real_gitleaks_reads_the_decoded_text(real_gitleaks, text):
    assert public_texts([text, "Ship it"], []) == [None, "Ship it"]
    header = dict(number=1, at="2026-11-18T09:00:00Z", role="assistant")
    call = dict(name="read", input="file", output=text)
    assert public_turns([dict(header, text="", toolCalls=[call])], []) == [
        dict(header, withheld=True)
    ]
    s3 = Mock()
    with pytest.raises(ValueError, match="secret detected"):
        publish(s3, "b", datetime.now(UTC), {"notes": [text]}, {}, {}, {})
    s3.put_object.assert_not_called()


def test_real_gitleaks_reads_the_serialized_body(real_gitleaks):
    s3 = Mock()
    with pytest.raises(ValueError, match="secret detected"):
        publish(s3, "b", datetime.now(UTC), {"token": PLAIN_KEY}, {}, {}, {})
    s3.put_object.assert_not_called()


def test_real_gitleaks_joins_neither_two_strings_nor_two_forms(real_gitleaks):
    header = dict(number=1, at="2026-11-18T09:00:00Z", role="assistant", text="")
    call = dict(name="token:", input="", output=PLAIN_KEY)
    (turn,) = public_turns([dict(header, toolCalls=[call])], [])
    assert turn["withheld"] is False
    # A complete private key is a match. A text that names its header is not.
    text = f"The scan must find a line such as `{KEY_HEADER}` in the text of a file."
    assert public_texts([text], []) == [text]
    bucket = Bucket()
    publish(bucket, "b", bucket.now, {"text": text}, {}, {}, {})
    assert [name for name, _ in bucket.writes] == ["put", "put"]


def test_a_body_that_gitleaks_skips_counts_as_a_match(real_gitleaks):
    # gitleaks takes "ustar" at byte 257 for a tar archive and "DICM" at byte
    # 128 for a medical image. This text has one of them in each form.
    text = f"{'x' * 103}DICM {SECRET} ".ljust(231) + "ustar"
    serialized, decoded = _scan_inputs(encode(text))
    assert serialized[257:262] == b"ustar" and decoded[128:132] == b"DICM"
    assert public_texts([text, "Ship it"], []) == [None, "Ship it"]


def test_a_scan_that_reads_nothing_stops_the_cycle(monkeypatch, tmp_path):
    scanner = tmp_path / "gitleaks"
    scanner.write_text("#!/bin/sh\nexit 0\n")
    scanner.chmod(0o755)
    monkeypatch.setenv("PATH", str(tmp_path) + os.pathsep + os.environ["PATH"])
    with pytest.raises(ValueError, match="exited with 0"):
        public_texts(["Ship it"], [])


def test_real_gitleaks_ignores_inline_allow_comments(real_gitleaks):
    # A serialized body is one line, so a gitleaks:allow anywhere in the
    # published text would otherwise hide every finding in that line.
    allowed = f"token {SECRET} # gitleaks:allow"
    header = dict(at="2026-11-18T09:00:00Z", role="assistant")
    turns = [
        dict(header, number=1, text=allowed, toolCalls=[], diff=""),
        dict(header, number=2, text="gitleaks:allow", toolCalls=[], diff=SECRET),
        dict(header, number=3, text="clean gitleaks:allow", toolCalls=[], diff=""),
    ]
    assert public_turns(turns, []) == [
        dict(header, number=1, withheld=True),
        dict(header, number=2, withheld=True),
        dict(turns[2], withheld=False),
    ]
    assert public_texts([allowed, "Ship it"], []) == [None, "Ship it"]
    s3 = Mock()
    sessions = {"session-1": {"kind": "session", "text": allowed}}
    with pytest.raises(ValueError, match="secret detected"):
        publish(s3, "b", datetime.now(UTC), {}, {}, {}, sessions)
    s3.put_object.assert_not_called()


def test_mention_redaction_preserves_markdown():
    texts = [
        "see`@reader` replied",
        "see`@scope/core` package",
        "```text\n@reader\n```",
        "[@reader](https://example.org)",
        "**`reader@example.org`** replied",
    ]
    assert public_texts(texts, ["@reader"], lambda _: set()) == [
        "[redacted]`[redacted]` replied",
        "[redacted]`[redacted]/core` package",
        "```text\n[redacted]\n```",
        "[[redacted]](https://example.org)",
        "**`[redacted]`** replied",
    ]


def test_backtick_in_email_local_part():
    for source, expected in [
        (
            "Contact alice`ops@example.org` for access",
            "Contact [redacted]`[redacted]` for access",
        ),
        (
            "Contact alice`@mail` for access",
            "Contact [redacted]`[redacted]` for access",
        ),
        ("See `reader@example.org example`here", "See `[redacted] example`here"),
        (
            r"\` then `@scope/core`@example.org",
            r"\` then `[redacted][redacted]`[redacted]",
        ),
        ("See `example alice`ops@example.org", "See `example [redacted]`[redacted]"),
        ("See `alice`@example.org", "See `[redacted]`[redacted]"),
        ("see`reader@example.org replied`", "[redacted]`[redacted] replied`"),
        ("See `reader@example.org`@.", "See `[redacted]`@."),
        ("See `@scope/core`@.", "See `[redacted][redacted]`@."),
        ("alice`ops@example.org (see `code`)", "[redacted]`[redacted] (see `code`)"),
        ("alice`ops@example.org", "[redacted]`[redacted]"),
        (
            "alice`ops@example.org and bob`ops@example.org",
            "[redacted]`[redacted] and [redacted]`[redacted]",
        ),
        ("see``alice`ops@example.org``", "[redacted]``[redacted]`[redacted]``"),
    ]:
        assert public_texts([source], [], lambda _: set()) == [expected]
        turn = dict(number=1, at="", role="assistant", text=source, toolCalls=[])
        assert public_turns([turn], [], lambda _: set())[0]["text"] == expected


@pytest.mark.parametrize(
    ("source", "expected"),
    [
        (
            "- item\n ~~~\n body\n\nOutside `@scope/core`",
            "- item\n ~~~\n body\n\nOutside `[redacted]/core`",
        ),
        (
            "see`reader@example.org example` (`note`)",
            "[redacted]`[redacted] example` (`note`)",
        ),
        (
            "see`alice@example.org and `bob@example.org",
            "[redacted]`[redacted] and `[redacted]",
        ),
        (
            "```\n``\n````\nsee``@scope/core``@example.org",
            "```\n``\n````\n[redacted]``[redacted][redacted]``[redacted]",
        ),
    ],
)
def test_code_spans_near_other_delimiters(source, expected):
    assert public_texts([source], [], lambda _: set()) == [expected]
    turn = dict(number=1, at="", role="assistant", text=source, toolCalls=[])
    assert public_turns([turn], [], lambda _: set())[0]["text"] == expected


def test_public_turn_strips_private_fields_at_both_levels():
    call = dict(name="read", input="file", output="contents")
    header = dict(number=1, at="2026-11-02T12:00:00Z", role="assistant")
    turn = dict(
        header, text="done", userId="private", toolCalls=[dict(call, trace="private")]
    )
    assert public_turns([turn], [], matching(b"private")) == [
        dict(header, text="done", withheld=False, toolCalls=[call])
    ]


def fixture_documents():
    """Return the story, goals, issues and sessions of the fixtures."""

    def read(path):
        return json.loads((ROOT / "fixtures" / path).read_text())

    manifest = read("manifest.json")
    records = [
        {key: read(path) for key, path in manifest[name].items()}
        for name in ("goals", "issues", "sessions")
    ]
    return [read(manifest["story"]), *records]


def no_scan(bodies):
    return set()


def test_a_cycle_that_fits_the_schema_writes_each_object(real_schema):
    bucket = Bucket()
    documents = fixture_documents()
    publish(bucket, "b", bucket.now, *documents, no_scan)
    story, *records = documents
    bodies = [encode(story)]
    bodies += [encode(group[key]) for group in records for key in sorted(group)]
    keys = [f"objects/{hashlib.sha256(body).hexdigest()}.json" for body in bodies]
    assert bucket.writes == [("put", key) for key in [*keys, "manifest.json"]]
    assert [bucket.objects[key][0] for key in keys] == bodies


def test_a_withdraw_only_commit_writes_only_what_changed(real_schema):
    bucket = Bucket()
    story, goals, issues, sessions = fixture_documents()
    bucket.publish(story, goals, issues, sessions)
    first = bucket.last_manifest()
    bucket.now += timedelta(minutes=5)
    assert bucket.withdraw(issues.keys() - {"DEMO-104"}) == (1, 2)
    last = bucket.last_manifest()
    # The data is that of the last complete cycle, so its time stays.
    assert last["generatedAt"] == first["generatedAt"]
    del first["issues"]["DEMO-104"]
    assert last["issues"] == first["issues"] and last["sessions"] == {}
    puts = [key for kind, key in bucket.writes if kind == "put"]
    changed = [last["story"], *last["goals"].values(), "manifest.json"]
    assert sorted(puts) == sorted(changed)
    assert len([key for kind, key in bucket.writes if kind == "mark"]) == 6
    # The next step finds nothing that leaves.
    bucket.now += timedelta(minutes=5)
    assert bucket.withdraw(issues.keys() - {"DEMO-104"}) == (0, 0)
    assert bucket.writes == []


# invariant: HOME-2761-2
def test_withdrawal_preserves_the_manifest_fields_and_fractional_time(real_schema):
    bucket = Bucket()
    bucket.publish(*fixture_documents())
    first = bucket.last_manifest()
    first["generatedAt"] = "2030-05-21T18:00:00.123Z"
    bucket.damage_manifest(encode(first))
    bucket.withdraw(first["issues"].keys() - {"DEMO-101"})
    last = bucket.last_manifest()
    assert last.keys() == first.keys()
    assert last["version"] == first["version"]
    assert last["generatedAt"] == first["generatedAt"]
    for name in ("goals", "issues", "sessions"):
        assert last[name].keys() == first[name].keys() - {"DEMO-101"}


@pytest.mark.parametrize(
    "field", ["extra", "version", "generatedAt", "goals", "issues", "sessions"]
)
def test_the_guard_checks_the_serialized_manifest_before_any_write(
    real_schema, monkeypatch, field
):
    bucket = Bucket()
    bucket.publish(*fixture_documents())
    first = bucket.last_manifest()

    def change(value):
        if "generatedAt" in value and "story" in value:
            if field == "extra":
                value[field] = "added"
            elif field == "version":
                value[field] = 2
            elif field == "generatedAt":
                value[field] = "2030-05-21T18:00:00Z"
            else:
                key = "DEMO-999" if field == "issues" else "extra"
                value[field][key] = first["story"]
        return encode(value)

    monkeypatch.setattr(publisher, "encode", change)
    with pytest.raises(ValueError, match="adds to the last manifest"):
        bucket.withdraw(first["issues"].keys() - {"DEMO-101"})
    assert bucket.writes == [] and bucket.last_manifest() == first


def test_a_withdraw_only_commit_deletes_by_the_real_time(real_schema):
    bucket = Bucket()
    story, goals, issues, sessions = fixture_documents()
    bucket.publish(dict(story, notice="Older story."), goals, issues, sessions)
    old = bucket.last_manifest()["story"]
    bucket.now += timedelta(minutes=5)
    bucket.publish(story, goals, issues, sessions)
    complete = bucket.last_manifest()["generatedAt"]
    assert bucket.marked() == {old}
    marked = bucket.objects[old][2]
    bucket.now = marked + timedelta(hours=24)
    bucket.withdraw(issues.keys() - {"DEMO-101"})
    assert bucket.last_manifest()["generatedAt"] == complete
    assert ("delete", old) in bucket.writes and old not in bucket.objects


@pytest.mark.parametrize(
    "group, kind",
    enumerate(["story", "goal", "issue", "session"]),
    ids=["story", "goal", "issue", "session"],
)
def test_an_unknown_field_writes_nothing(real_schema, caplog, group, kind):
    bucket = Bucket()
    publish(bucket, "b", bucket.now, *fixture_documents(), no_scan)
    before, bucket.writes = dict(bucket.objects), []
    documents = fixture_documents()
    changed = documents[group]
    if group:
        changed = changed[sorted(changed)[0]]
    changed["newField"] = "words that stay private"
    caplog.clear()
    with pytest.raises(ValueError) as error:
        publish(bucket, "b", bucket.now, *documents, no_scan)
    # The manifest of the cycle before is still the newest one.
    assert (bucket.writes, bucket.objects) == ([], before)
    assert str(error.value) == (
        f"1 of 11 objects do not fit the public schema ({kind} 1), first rule "
        f"#/definitions/{kind}/additionalProperties: this cycle publishes nothing"
    )
    assert error.value.__context__ is None and not caplog.messages


def test_a_manifest_that_does_not_fit_writes_nothing(real_schema):
    bucket = Bucket()
    story, goals, issues, sessions = fixture_documents()
    issues["words that stay private"] = issues.pop(sorted(issues)[0])
    with pytest.raises(ValueError) as error:
        publish(bucket, "b", bucket.now, story, goals, issues, sessions, no_scan)
    assert bucket.writes == []
    assert "(manifest 1), first rule #/definitions/issueKey/pattern:" in str(
        error.value
    )
    assert "private" not in str(error.value)


def test_the_secret_scan_comes_before_the_schema_check(real_schema):
    s3 = Mock()
    with pytest.raises(ValueError, match="secret detected"):
        publish(
            s3, "b", datetime.now(UTC), {"text": "leak"}, {}, {}, {}, matching(b"leak")
        )
    s3.put_object.assert_not_called()
