"""Turnstile admission for the corpus service."""

import hmac
import os
import time

import httpx
from fastapi import APIRouter, HTTPException, Request, Response
from pydantic import BaseModel

router = APIRouter()
COOKIE = "__Host-grimoire-admission"
SITEVERIFY = "https://challenges.cloudflare.com/turnstile/v0/siteverify"


class Challenge(BaseModel):
    token: str


def signed_expiry(expiry: int, key: str) -> str:
    signature = hmac.digest(key.encode(), str(expiry).encode(), "sha256").hex()
    return f"{expiry}.{signature}"


def require_admission(request: Request) -> None:
    key = os.environ.get("GRIMOIRE_ADMISSION_KEY")
    cookie = request.cookies.get(COOKIE, "")
    expiry = cookie.partition(".")[0]
    if (
        key
        and cookie.isascii()
        and len(expiry) <= 12
        and expiry.isdecimal()
        and int(expiry) > time.time()
        and hmac.compare_digest(cookie, signed_expiry(int(expiry), key))
    ):
        return
    raise HTTPException(
        401, "Admission required", headers={"Cache-Control": "private, no-store"}
    )


@router.post("/api/grimoire/admission", status_code=204)
async def admit(challenge: Challenge) -> Response:
    secret = os.environ.get("TURNSTILE_SECRET_KEY")
    key = os.environ.get("GRIMOIRE_ADMISSION_KEY")
    if not secret or not key:
        raise HTTPException(503, "Admission unavailable")
    if not challenge.token:
        raise HTTPException(401, "Challenge failed")
    try:
        async with httpx.AsyncClient(timeout=6) as client:
            result = await client.post(
                SITEVERIFY, data={"secret": secret, "response": challenge.token}
            )
            result.raise_for_status()
            body = result.json()
    except (httpx.HTTPError, ValueError):
        raise HTTPException(503, "Verification unavailable") from None
    if not isinstance(body, dict) or body.get("success") is not True:
        raise HTTPException(401, "Challenge failed")
    ttl = int(os.environ.get("GRIMOIRE_ADMISSION_TTL_SECONDS", "43200"))
    response = Response(status_code=204)
    response.set_cookie(
        COOKIE,
        signed_expiry(int(time.time()) + ttl, key),
        max_age=ttl,
        httponly=True,
        secure=True,
        samesite="lax",
    )
    return response
