"""Validate model prose before it enters the public snapshot."""

import hashlib
from http.client import HTTPException
import json
import logging
import re
import uuid
from pathlib import Path
from urllib.request import Request, urlopen

TOKEN = re.compile(r"\{\{stat:([a-z][a-zA-Z0-9_]*)\}\}")
UNSAFE = re.compile(r"[\d{}<>\[\]/\\@\x00-\x1f]|\w\.\w|\w+:", re.UNICODE)


def validate(answer, stats, goals):
    if not isinstance(answer, dict) or set(answer) != {
        "headline",
        "narrative",
        "chapters",
    }:
        raise ValueError("invalid story fields")

    def line(value, limit):
        if not isinstance(value, str) or not value.strip() or len(value) > limit:
            raise ValueError("invalid text length")
        value.encode("utf-8")
        if any(key not in stats for key in TOKEN.findall(value)) or UNSAFE.search(
            TOKEN.sub("", value)
        ):
            raise ValueError("invalid public prose")

    def paragraphs(values):
        if not isinstance(values, list) or not 1 <= len(values) <= 4:
            raise ValueError("invalid paragraph count")
        for value in values:
            line(value, 400)

    line(answer["headline"], 120)
    paragraphs(answer["narrative"])
    chapters = answer["chapters"]
    if not isinstance(chapters, dict) or set(chapters) != set(goals):
        raise ValueError("invalid chapter keys")
    for chapter in chapters.values():
        paragraphs(chapter)


def invoke(url, facts):
    ident = str(uuid.uuid4())
    message = dict(
        messageId=ident,
        role="ROLE_USER",
        parts=[dict(text=json.dumps(facts, sort_keys=True))],
    )
    body = dict(
        jsonrpc="2.0",
        id=ident,
        method="SendMessage",
        params=dict(message=message, configuration=dict(returnImmediately=False)),
    )
    token = Path("/var/run/storyboard/token").read_text().strip()
    req = Request(
        url,
        data=json.dumps(body).encode(),
        headers={
            "Content-Type": "application/json",
            "A2A-Version": "1.0",
            "Authorization": "Bearer " + token,
        },
    )
    with urlopen(req, timeout=100) as response:
        raw = response.read(131073)
    if len(raw) > 131072:
        raise ValueError("oversized response")
    result = json.loads(raw)["result"]
    if "message" in result:
        parts = result["message"]["parts"]
    else:
        task = result["task"]
        if task["status"]["state"] != "TASK_STATE_COMPLETED":
            raise ValueError("incomplete task")
        parts = [part for artifact in task["artifacts"] for part in artifact["parts"]]
    (part,) = parts
    return json.loads(part["text"])


def refresh(s3, bucket, now, story, goals, call):
    def read(key):
        try:
            return json.loads(s3.get_object(Bucket=bucket, Key=key)["Body"].read())
        except s3.exceptions.NoSuchKey:
            return None

    manifest = read("manifest.json")
    previous = read(manifest["story"]) if manifest else None
    facts = dict(
        stats=story["stats"],
        projects=[
            {k: v for k, v in goal.items() if k != "chapter"} for goal in story["goals"]
        ],
        recent=story["recentlyShipped"][:20],
        working=story["workInProgress"][:20],
    )
    digest = hashlib.sha256(json.dumps(facts, sort_keys=True).encode()).hexdigest()
    key = "narrative-attempt.json"
    state = read(key)
    answer = None
    if not state or (
        now.timestamp() - state["at"] >= 3600 and digest != state["digest"]
    ):
        s3.put_object(
            Bucket=bucket,
            Key=key,
            Body=json.dumps(dict(at=now.timestamp(), digest=digest)).encode(),
        )
        try:
            candidate = call(facts)
            validate(candidate, story["stats"], goals)
            answer = candidate
        except (
            ValueError,
            TypeError,
            KeyError,
            OSError,
            HTTPException,
            RecursionError,
        ):
            logging.warning("Storyboard agent returned no usable narrative")
    if answer is None and previous:
        candidate = dict(
            headline=previous["headline"],
            narrative=previous["narrative"],
            chapters={g["goalId"]: g["chapter"] for g in previous["goals"]},
        )
        try:
            validate(candidate, story["stats"], goals)
            answer = candidate
        except ValueError:
            pass
    if answer:
        story.update(headline=answer["headline"], narrative=answer["narrative"])
        for goal in story["goals"]:
            chapter = answer["chapters"][goal["goalId"]]
            goal["chapter"] = goals[goal["goalId"]]["chapter"] = chapter
