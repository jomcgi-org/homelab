"""The answer to a value that PostgreSQL cannot store.

Most text fields and some numbers have no check of their own. PostgreSQL finds a
bad value when the route writes it or searches for it. Without these handlers the
caller gets a 500, which reads as a fault of the server and not of the value.
"""

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
from sqlalchemy.exc import DataError

_BAD_TEXT = "22P05"
_ANSWERS = {
    "22P02": (404, "not found"),  # An id that is no UUID.
    "22003": (422, "A number is out of range."),
    _BAD_TEXT: (422, "The text has a character that Grimoire cannot store."),
}
# Errors about a text that come without this code. An id can hold the same words,
# but PostgreSQL quotes it at the end of the message.
_BAD_TEXT_STARTS = (
    "PostgreSQL text fields cannot contain NUL",  # From psycopg, with no code.
    "invalid input syntax for type json",  # Half of an emoji, with the code of an id.
)


def _answer(code: str) -> JSONResponse:
    status, detail = _ANSWERS[code]
    return JSONResponse({"detail": detail}, status_code=status)


def _data_error(_request: Request, exc: DataError) -> JSONResponse:
    code = exc.orig.sqlstate
    if str(exc.orig).startswith(_BAD_TEXT_STARTS):
        code = _BAD_TEXT
    if code not in _ANSWERS:
        raise exc
    return _answer(code)


def _half_character(_request: Request, exc: UnicodeEncodeError) -> JSONResponse:
    """Half of an emoji in a text: psycopg cannot write it as UTF-8."""
    if exc.reason != "surrogates not allowed":
        raise exc
    return _answer(_BAD_TEXT)


def answer_bad_values(app: FastAPI) -> None:
    app.add_exception_handler(DataError, _data_error)
    app.add_exception_handler(UnicodeEncodeError, _half_character)
