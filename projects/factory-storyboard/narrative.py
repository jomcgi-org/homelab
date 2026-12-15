"""Validate model prose before it enters the public snapshot."""

import hashlib
from http.client import HTTPException
import json
import logging
import re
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


def invoke(url, facts, attempt):
    token = Path("/var/run/storyboard/token").read_text().strip()
    req = Request(
        url,
        data=json.dumps(facts, sort_keys=True).encode(),
        headers={
            "Content-Type": "application/json",
            "X-Storyboard-Attempt": attempt,
            "Authorization": "Bearer " + token,
        },
    )
    with urlopen(req, timeout=100) as response:
        raw = response.read(131073)
    if len(raw) > 131072:
        raise ValueError("oversized response")
    payload = json.loads(raw)
    if isinstance(payload, dict) and {"headline", "narrative", "chapters"} <= set(
        payload
    ):
        return payload
    result = payload["result"]
    if isinstance(result, dict) and {"headline", "narrative", "chapters"} <= set(
        result
    ):
        return result
    return json.loads(answer_text(result))


def answer_text(result):
    def text(message):
        return "".join(part.get("text", "") for part in message.get("parts", []))

    if isinstance(result, str):
        return result
    if isinstance(result.get("text"), str):
        return result["text"]
    if "message" in result:
        return text(result["message"])
    task = result["task"]
    status = task["status"]
    if status["state"] != "TASK_STATE_COMPLETED":
        raise ValueError("incomplete task")
    if final := text(status.get("message") or {}):
        return final
    for message in reversed(task.get("history") or []):
        if message and message.get("role") == "ROLE_AGENT" and (final := text(message)):
            return final
    return "".join(
        text(artifact) for artifact in task.get("artifacts") or [] if artifact
    )


def refresh(s3, bucket, state_store, state_bucket, now, story, goals, call, scan):
    def read(store, source, key):
        try:
            return json.loads(store.get_object(Bucket=source, Key=key)["Body"].read())
        except store.exceptions.NoSuchKey:
            return None

    manifest = read(s3, bucket, "manifest.json")
    previous = read(s3, bucket, manifest["story"]) if manifest else None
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
    try:
        state = read(state_store, state_bucket, key)
        dispatch = not state or (
            digest != state["digest"] and now.timestamp() - state["at"] >= 3600
        )
        if dispatch:
            state_store.put_object(
                Bucket=state_bucket,
                Key=key,
                Body=json.dumps(dict(at=now.timestamp(), digest=digest)).encode(),
            )
    except Exception:
        logging.warning("Narrative attempt marker unavailable, skipping dispatch")
        dispatch = False

    answer = None
    if dispatch:
        try:
            candidate = call(facts)
            validate(candidate, story["stats"], goals)
            if scan([json.dumps(candidate, ensure_ascii=False).encode()]):
                raise ValueError("secret detected in generated prose")
            answer = candidate
        except (
            ValueError,
            TypeError,
            KeyError,
            OSError,
            AttributeError,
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
        # Committed prose passed validation at publication. Optional stats may
        # expire and projects may change before the next accepted answer.
        answer = candidate
    if answer:
        story.update(headline=answer["headline"], narrative=answer["narrative"])
        for goal in story["goals"]:
            chapter = answer["chapters"].get(goal["goalId"], [])
            goal["chapter"] = goals[goal["goalId"]]["chapter"] = chapter
