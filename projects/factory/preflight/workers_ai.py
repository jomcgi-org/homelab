"""Workers AI client for the preflight tools.

The client sends no Authorization header and reads no token. The Substrate
`workers-ai` EgressPolicy adds the token at the gateway (FACT-1), and the
gateway admits only a POST to the run paths in MODELS.

Every call returns a Result. Its label is "ok" for a model answer and
"unavailable" for every other outcome: offline mode, a cap, a transport
error, a timeout, an HTTP error or a malformed response. No path returns a
guessed answer.
"""

from __future__ import annotations

import argparse
import json
import os
import urllib.error
import urllib.request
from dataclasses import dataclass, replace
from typing import Any, Callable

ACCOUNT_ID = "7c56b458cd657d96b095c63d181c051f"
RUN_URL = (
    "https://api.cloudflare.com/client/v4/accounts/"
    + ACCOUNT_ID
    + "/ai/run/@cf/cloudflare/"
)
MODELS = ("clef-flash", "clef", "clairic")

OK = "ok"
UNAVAILABLE = "unavailable"
REASONS = ("offline", "cap", "transport", "timeout", "http", "malformed", "error")

# Input size is counted in request body bytes. Four bytes stand for about one
# token of English text or code, so the default budget is about 8,000 tokens.
TOKEN_BYTES = 4
DEFAULT_MAX_REQUESTS = 8
DEFAULT_MAX_INPUT_BYTES = 32 * 1024
DEFAULT_TIMEOUT_SECONDS = 20.0
MAX_RESPONSE_BYTES = 1 << 20
OFFLINE_ENV = "PREFLIGHT_OFFLINE"

# transport(url, headers, body, timeout_seconds) -> (status, response body).
# It raises TimeoutError on a timeout and any other exception on a transport
# failure.
Transport = Callable[[str, dict[str, str], bytes, float], tuple[int, bytes]]


@dataclass(frozen=True)
class Result:
    """One model call. `value` is set only when `label` is "ok"."""

    label: str
    model: str
    value: Any = None
    reason: str = ""
    detail: str = ""

    def __post_init__(self) -> None:
        if self.label == OK:
            if self.reason or self.value is None:
                raise ValueError("an ok result carries a value and no reason")
        elif self.label == UNAVAILABLE:
            if self.reason not in REASONS or self.value is not None:
                raise ValueError("an unavailable result carries a reason and no value")
        else:
            raise ValueError(f"unknown label {self.label!r}")

    @property
    def ok(self) -> bool:
        return self.label == OK

    def to_json(self) -> dict[str, str]:
        """The label fields for a report. The value is the caller's to place."""
        out = {"label": self.label}
        if not self.ok:
            out["reason"] = self.reason
            if self.detail:
                out["detail"] = self.detail
        return out


def _unavailable(model: str, reason: str, detail: str = "") -> Result:
    return Result(UNAVAILABLE, model, reason=reason, detail=detail[:200])


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args: Any, **kwargs: Any) -> None:
        return None


def urllib_transport(
    url: str, headers: dict[str, str], body: bytes, timeout: float
) -> tuple[int, bytes]:
    """POST with the standard library. A redirect is an HTTP error."""
    request = urllib.request.Request(url, data=body, headers=headers, method="POST")
    opener = urllib.request.build_opener(_NoRedirect)
    try:
        with opener.open(request, timeout=timeout) as response:
            return response.status, response.read(MAX_RESPONSE_BYTES + 1)
    except urllib.error.HTTPError as error:
        return error.code, b""
    except urllib.error.URLError as error:
        if isinstance(error.reason, TimeoutError):
            raise TimeoutError(str(error.reason)) from error
        raise


def offline_from_env() -> bool:
    return os.environ.get(OFFLINE_ENV, "") not in ("", "0")


class Client:
    """A capped Workers AI client for one run of one tool."""

    def __init__(
        self,
        *,
        offline: bool = False,
        transport: Transport | None = None,
        max_requests: int = DEFAULT_MAX_REQUESTS,
        max_input_bytes: int = DEFAULT_MAX_INPUT_BYTES,
        timeout: float = DEFAULT_TIMEOUT_SECONDS,
    ) -> None:
        if max_requests < 0 or max_input_bytes < 0 or timeout <= 0:
            raise ValueError(
                "caps must not be negative and the timeout must be positive"
            )
        # The environment can turn offline mode on. It cannot turn it off.
        self.offline = bool(offline) or offline_from_env()
        self._transport = transport or urllib_transport
        self.max_requests = max_requests
        self.max_input_bytes = max_input_bytes
        self.timeout = timeout
        self.requests = 0
        self.input_bytes = 0
        self.unavailable = 0

    def usage(self) -> dict[str, int]:
        return {
            "requests": self.requests,
            "max_requests": self.max_requests,
            "input_bytes": self.input_bytes,
            "max_input_bytes": self.max_input_bytes,
            "approx_input_tokens": self.input_bytes // TOKEN_BYTES,
        }

    def status(self) -> str:
        """ "unavailable" when offline or when any call of this run failed."""
        return UNAVAILABLE if self.offline or self.unavailable else OK

    def _headers(self) -> dict[str, str]:
        return {"content-type": "application/json"}

    def run(self, model: str, payload: Any) -> Result:
        """POST `payload` to one allowlisted model and return its `result`."""
        if model not in MODELS:
            raise ValueError(f"model {model!r} is outside the allowlist {MODELS}")
        body = json.dumps(payload).encode()
        result = self._call(model, body)
        if not result.ok:
            self.unavailable += 1
        return result

    def _call(self, model: str, body: bytes) -> Result:
        if self.offline:
            return _unavailable(model, "offline")
        if self.requests >= self.max_requests:
            return _unavailable(model, "cap", "request count")
        if self.input_bytes + len(body) > self.max_input_bytes:
            return _unavailable(model, "cap", "input bytes")
        self.requests += 1
        self.input_bytes += len(body)
        try:
            status, raw = self._transport(
                RUN_URL + model, self._headers(), body, self.timeout
            )
        except TimeoutError:
            return _unavailable(model, "timeout")
        except Exception as error:  # every transport failure has one label
            return _unavailable(model, "transport", type(error).__name__)
        if not isinstance(status, int) or not isinstance(raw, bytes):
            return _unavailable(model, "transport", "transport contract")
        if not 200 <= status <= 299:
            return _unavailable(model, "http", str(status))
        if len(raw) > MAX_RESPONSE_BYTES:
            return _unavailable(model, "malformed", "response too large")
        try:
            document = json.loads(raw)
        except ValueError:
            return _unavailable(model, "malformed", "response is not JSON")
        if (
            not isinstance(document, dict)
            or document.get("result") is None
            or document.get("success") is False
        ):
            return _unavailable(model, "malformed", "no result")
        value = _unwrap(document["result"])
        if value is None:
            return _unavailable(model, "malformed", "null response")
        return Result(OK, model, value=value)

    def decide(self, state: Any, questions: list[str]) -> Result:
        """Ask clef-flash yes or no questions about `state`.

        The request body is {"state": state, "questions": questions}, as in
        the fork runner's worker.mjs. An ok value maps each question to a
        bool. A response that does not answer every question is malformed.
        """
        if (
            not isinstance(questions, list)
            or not questions
            or not all(isinstance(q, str) and q for q in questions)
            or len(set(questions)) != len(questions)
        ):
            raise ValueError("questions must be a list of distinct, non-empty strings")
        result = self.run("clef-flash", {"state": state, "questions": questions})
        if not result.ok:
            return result
        answers = _answers(result.value, questions)
        if answers is None:
            return self.reject(result, "answers")
        return replace(result, value=answers)

    def extract(self, text: str, fields: list[str]) -> Result:
        """Ask clairic to extract `fields` from `text`.

        The request body is {"text": text, "fields": fields}, as in
        worker.mjs. An ok value is a JSON object.
        """
        if not isinstance(text, str):
            raise ValueError("text must be a string")
        result = self.run("clairic", {"text": text, "fields": fields})
        if result.ok and not isinstance(result.value, dict):
            return self.reject(result, "fields")
        return result

    def failed(self, model: str, error: BaseException) -> Result:
        """The result for a model step that raised. A tool calls this so one
        bad answer cannot stop its deterministic report."""
        self.unavailable += 1
        return _unavailable(model, "error", type(error).__name__)

    def reject(self, result: Result, detail: str) -> Result:
        """Relabel an answer that does not have the expected shape."""
        self.unavailable += 1
        return _unavailable(result.model, "malformed", detail)


def _unwrap(value: Any) -> Any:
    """Read a JSON document that a model returned as its `response` text."""
    if isinstance(value, dict) and set(value) == {"response"}:
        inner = value["response"]
        if isinstance(inner, str):
            try:
                return json.loads(inner)
            except ValueError:
                return value
        return inner
    return value


_MISSING = object()


def _answers(value: Any, questions: list[str]) -> dict[str, bool] | None:
    if isinstance(value, dict) and not all(q in value for q in questions):
        for key in ("answers", "decisions"):
            if isinstance(value.get(key), (dict, list)):
                value = value[key]
                break
    if isinstance(value, dict):
        items = [value.get(q, _MISSING) for q in questions]
    elif isinstance(value, list) and len(value) == len(questions):
        items = value
    else:
        return None
    answers = {}
    for question, item in zip(questions, items):
        if isinstance(item, dict):
            item = item.get("answer", item.get("decision", _MISSING))
        if isinstance(item, str) and item.strip().lower() in ("yes", "true"):
            item = True
        elif isinstance(item, str) and item.strip().lower() in ("no", "false"):
            item = False
        if not isinstance(item, bool):
            return None
        answers[question] = item
    return answers


def add_arguments(parser: argparse.ArgumentParser) -> None:
    group = parser.add_argument_group("Workers AI")
    group.add_argument(
        "--offline",
        action="store_true",
        help=f"make no model call; {OFFLINE_ENV}=1 does the same",
    )
    group.add_argument("--max-requests", type=int, default=DEFAULT_MAX_REQUESTS)
    group.add_argument(
        "--max-input-bytes",
        type=int,
        default=DEFAULT_MAX_INPUT_BYTES,
        help=f"request body budget for the run, about {TOKEN_BYTES} bytes per token",
    )
    group.add_argument("--timeout", type=float, default=DEFAULT_TIMEOUT_SECONDS)


def from_args(args: argparse.Namespace) -> Client:
    return Client(
        offline=args.offline,
        max_requests=args.max_requests,
        max_input_bytes=args.max_input_bytes,
        timeout=args.timeout,
    )
