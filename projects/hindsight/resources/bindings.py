"""Authenticate MCP binding tokens and authorize their resolved bank operations."""

import json
import os
import re
from uuid import UUID, uuid4
from datetime import UTC, datetime, timedelta
from collections import defaultdict, deque
from threading import Lock
from time import monotonic
from contextvars import ContextVar
from hmac import compare_digest
from typing import NamedTuple

import httpx
from fastapi import APIRouter, HTTPException, Request, Response
from hindsight_api.extensions.http import HttpExtension
from fastmcp.exceptions import ToolError
from fastmcp.server.middleware import Middleware
from fastmcp.tools.base import ToolResult
from hindsight_api.extensions.mcp import MCPExtension
from hindsight_api.config import get_config
from hindsight_api.extensions.builtin.tenant import ApiKeyTenantExtension
from hindsight_api.extensions.operation_validator import (
    OperationValidatorExtension,
    ValidationResult,
)
from hindsight_api.extensions.tenant import AuthenticationError, TenantContext


class Binding(NamedTuple):
    name: str
    bank: str
    tools: frozenset[str]
    role: str
    retain_per_hour: int


def load_bindings():
    bindings = {}
    for name, policy in json.loads(os.environ["MCP_BINDINGS"]).items():
        token = os.environ[name].encode()
        if not token or token in bindings:
            raise ValueError("MCP bindings require distinct non-empty tokens")
        bindings[token] = Binding(
            name,
            policy["bank"],
            frozenset(policy["tools"]),
            policy["role"],
            policy["retainPerHour"],
        )
    return bindings


BINDINGS = load_bindings()
# The MCP transport authenticates, then resolves the bank alias in the same
# request task with a fresh RequestContext that carries only the credential.
_pending_alias_binding = ContextVar("pending_alias_binding", default=None)


def binding_for(context):
    return binding_for_key(context.api_key or "")


def binding_for_key(key):
    candidate = key.encode()
    return next(
        (
            policy
            for token, policy in BINDINGS.items()
            if compare_digest(token, candidate)
        ),
        None,
    )


class BindingTenant(ApiKeyTenantExtension):
    async def authenticate_mcp(self, context):
        binding = binding_for(context)
        if binding is None:
            raise AuthenticationError("Invalid MCP token")
        _pending_alias_binding.set(binding.name)
        context.api_key_id = binding.name
        return TenantContext(schema_name=get_config().database_schema)

    async def authenticate(self, context):
        # Hindsight propagates this transport-set ID to engine calls.
        binding = binding_for(context)
        pending = _pending_alias_binding.get()
        if pending is not None:
            _pending_alias_binding.set(None)
            if binding and pending == binding.name and context.api_key_id is None:
                context.api_key_id = pending
        if binding and context.api_key_id == binding.name:
            return TenantContext(schema_name=get_config().database_schema)
        return await super().authenticate(context)


class BindingValidator(OperationValidatorExtension):
    async def filter_mcp_tools(self, bank_id, request_context, tools):
        binding = binding_for(request_context)
        if binding and binding.bank == bank_id:
            return tools & binding.tools
        return frozenset()

    def validate(self, ctx, operation):
        binding = binding_for(ctx.request_context)
        if binding and (ctx.bank_id != binding.bank or operation not in binding.tools):
            return ValidationResult.reject("Operation outside MCP binding")
        return ValidationResult.accept()

    async def validate_recall(self, ctx):
        return self.validate(ctx, "recall")

    async def validate_retain(self, ctx):
        return self.validate(ctx, "retain")

    async def validate_reflect(self, ctx):
        return self.validate(ctx, "reflect")


_retain_times = defaultdict(deque)
_retain_lock = Lock()
# An MCP retain adds a document and changes no other. The first two arguments
# select an existing document, and strategy selects other extraction settings.
REFUSED_RETAIN_ARGUMENTS = ("document_id", "update_mode", "strategy")


def prepare_retain(arguments, binding):
    if binding is None or "retain" not in binding.tools:
        raise ToolError("Operation outside MCP binding")
    for name in REFUSED_RETAIN_ARGUMENTS:
        if arguments.get(name) is not None:
            raise ToolError(f"retain does not accept {name}")
    tags = arguments.get("tags")
    if tags is None:
        tags = []
    elif isinstance(tags, str):
        try:
            tags = json.loads(tags)
        except json.JSONDecodeError as exc:
            raise ToolError("Expected a list of tags") from exc
    if not isinstance(tags, list) or not all(isinstance(tag, str) for tag in tags):
        raise ToolError("Expected a list of tags")
    tags = [
        tag
        for tag in tags
        if not tag.startswith(("binding:", "role:", "trust:", "source:"))
    ]
    tags.extend(
        [f"binding:{binding.name}", f"role:{binding.role}", "trust:agent", "source:mcp"]
    )
    with _retain_lock:
        times = _retain_times[binding.name]
        now = monotonic()
        while times and times[0] <= now - 3600:
            times.popleft()
        if len(times) >= binding.retain_per_hour:
            raise ToolError("Hourly retain limit reached")
        times.append(now)
    return {**arguments, "tags": tags}


def untrusted_memory(payload):
    quoted = (
        json.dumps(payload, ensure_ascii=True)
        .replace("<", "\\u003c")
        .replace(">", "\\u003e")
    )
    block = "<untrusted_memory>" + quoted + "</untrusted_memory>"
    return ToolResult(content=block, structured_content={"untrusted_memory": block})


AUDIT_REASONS = ("injection", "contradiction", "private", "stale")


REPO_PATH = re.compile(
    r"(?<![\w/.-])(?:\./)?("
    r"(?:[.\w-]+/)+[.\w-]+|"
    r"[\w-]+\.(?:py|go|md|bazel|bzl|json|ya?ml|toml|sh|ts|svelte|mod|sum)|"
    r"BUILD|LICENSE|\.[a-z][\w-]*)(?![\w/-])"
)
EXTERNAL_URL = re.compile(r"\b[a-z][a-z0-9+.-]*://[^\s<>]+", re.IGNORECASE)
MAIN_TREE = "https://api.github.com/repos/jomcgi-org/homelab/git/trees/main"


async def flag_missing_paths(items):
    references = [
        {
            path.rstrip("./")
            for path in REPO_PATH.findall(
                EXTERNAL_URL.sub(" ", item["text"] + " " + (item["context"] or ""))
            )
        }
        for item in items
    ]
    if not any(references):
        return
    # Fetch only the fixed public tree. Memory text never enters the request.
    try:
        async with httpx.AsyncClient(timeout=30) as client:
            response = await client.get(MAIN_TREE, params={"recursive": "1"})
            response.raise_for_status()
            tree = response.json()
        if tree["truncated"] is not False:
            raise ValueError("Incomplete repository tree")
        paths = {entry["path"] for entry in tree["tree"]}
    except (httpx.HTTPError, ValueError, KeyError, TypeError):
        for item, refs in zip(items, references):
            if refs:
                item["paths_to_verify"] = sorted(refs)
        return
    directories = {path.rpartition("/")[0] for path in paths if "/" in path}
    for item, refs in zip(items, references):
        missing = refs - paths
        # A bare slash pair can describe alternatives or an acronym (CI/CD).
        ambiguous = {
            path
            for path in missing
            if path.rpartition("/")[0] not in directories
            or "." not in path.rsplit("/", 1)[-1]
        }
        if ambiguous:
            item["paths_to_verify"] = sorted(ambiguous)
        if missing - ambiguous:
            item["stale_paths"] = sorted(missing - ambiguous)


MAX_SESSION_SWEEP_FACTS = 16


async def sweep_target(conn, facts, checks, bank, now):
    # Reserve two days for catch-up admissions and cap each hourly session to
    # two pages (16 facts) so large catch-up backlogs finish cleanly inside the
    # 30-minute budget instead of timing out four times and tripping the breaker.
    cutoff = now - timedelta(days=12)
    ordinary, catch_up = await conn.fetchrow(
        f"""SELECT (count(*)+167)/168,
            count(*) FILTER (WHERE coalesce(c.checked_at, f.created_at) <= $2)
            FROM {facts} f LEFT JOIN {checks} c USING (bank_id,id)
            WHERE f.bank_id=$1""",
        bank,
        cutoff,
    )
    return min(max(ordinary, catch_up), MAX_SESSION_SWEEP_FACTS)


async def sweep_page(conn, facts, checks, bank, target):
    return await conn.fetch(
        f"""
        SELECT f.id, f.text, f.context, f.tags, f.fact_type FROM {facts} f
        LEFT JOIN {checks} c USING (bank_id,id)
        WHERE f.bank_id=$1
        ORDER BY coalesce(c.checked_at, f.created_at), f.id
        LIMIT $2
    """,
        bank,
        min(target, 8),
    )


async def sweep(memory, bank, receipt=None, active_id=None):
    schema = '"' + (get_config().database_schema or "public").replace('"', '""') + '"'
    checks = f"{schema}.memory_audit_checks"
    facts = f"{schema}.memory_units"
    pool = await memory._get_pool()
    async with pool.acquire() as conn, conn.transaction():
        await conn.execute(f"""CREATE TABLE IF NOT EXISTS {checks} (
            bank_id text NOT NULL, id uuid NOT NULL, checked_at timestamptz,
            receipt uuid, PRIMARY KEY (bank_id, id))""")
        await conn.execute(
            f"ALTER TABLE {checks} ADD COLUMN IF NOT EXISTS expires_at timestamptz"
        )
        if active_id is not None:
            return await conn.fetchval(
                f"SELECT EXISTS (SELECT FROM {checks} WHERE bank_id=$1 AND id=$2 "
                "AND receipt IS NOT NULL AND expires_at > now())",
                bank,
                UUID(active_id),
            )
        if receipt is not None:
            batch_id, _, fact_id = receipt.partition(":")
            updated = await conn.execute(
                f"UPDATE {checks} SET checked_at=now(), receipt=NULL "
                "WHERE bank_id=$1 AND receipt=$2 AND expires_at > now() "
                "AND ($3::uuid IS NULL OR id=$3)",
                bank,
                UUID(batch_id),
                UUID(fact_id) if fact_id else None,
            )
            return {"acknowledged": updated}
        await conn.execute(
            f"UPDATE {checks} SET receipt=NULL WHERE bank_id=$1 AND receipt IS NOT NULL",
            bank,
        )
        target = await sweep_target(conn, facts, checks, bank, datetime.now(UTC))
        rows = await sweep_page(conn, facts, checks, bank, target)
        batch = uuid4()
        await conn.executemany(
            f"INSERT INTO {checks}(bank_id,id,receipt,expires_at) VALUES ($1,$2,$3,now()+interval '23 hours') "
            "ON CONFLICT (bank_id,id) DO UPDATE SET receipt=excluded.receipt, expires_at=excluded.expires_at",
            [(bank, row["id"], batch) for row in rows],
        )
    items = [dict(row, id=str(row["id"])) for row in rows]
    await flag_missing_paths(items)
    return {"items": items, "receipt": str(batch), "daily_target": target}


class RecallBoundary(Middleware):
    def __init__(self, memory):
        self.memory = memory

    async def audit(self, name, arguments):
        from hindsight_api.api.mcp import get_current_api_key, get_current_bank_id
        from hindsight_api.models import RequestContext

        key = get_current_api_key() or ""
        binding = binding_for_key(key)
        if (
            not binding
            or binding.role != "auditor"
            or name not in binding.tools
            or get_current_bank_id() != binding.bank
            or arguments.get("bank_id", binding.bank) != binding.bank
        ):
            raise ToolError("Operation outside auditor binding")
        ctx = RequestContext(
            api_key=key, api_key_id=binding.name, mcp_authenticated=True
        )
        now = datetime.now(UTC)

        async def page(offset):
            return await self.memory.list_memory_units(
                binding.bank,
                fact_type=["world", "experience"],
                tags=["trust:agent"],
                tags_match="all_strict",
                time_field="created_at",
                start_date=now - timedelta(days=1),
                end_date=now,
                limit=100,
                offset=offset,
                request_context=ctx,
            )

        if name == "list_memories":
            query = arguments.get("q") or ""
            if query == "sweep" or query.startswith("checked:"):
                receipt = query.partition(":")[2] if query != "sweep" else None
                return untrusted_memory(await sweep(self.memory, binding.bank, receipt))
            offset = arguments.get("offset", 0)
            if type(offset) is not int or offset < 0:
                raise ToolError("Invalid offset")
            result = await page(offset)
            return untrusted_memory(result)

        reason = arguments.get("reason")
        if reason not in AUDIT_REASONS or arguments.get("restore"):
            raise ToolError("Expected an audit reason")
        memory_id = arguments.get("memory_id")
        item = await self.memory.get_memory_unit(
            binding.bank, memory_id, request_context=ctx
        )
        if (
            not item
            or item["state"] != "valid"
            or item["type"] not in ("world", "experience")
            or "trust:agent" not in item["tags"]
        ):
            raise ToolError("Memory outside audit window")
        tag = next((tag for tag in item["tags"] if tag.startswith("binding:")), "none")
        if not await sweep(self.memory, binding.bank, active_id=memory_id):
            if tag == "none":
                raise ToolError("Memory outside audit window")
            offset = 0
            while True:
                recent = await page(offset)
                if any(row["id"] == memory_id for row in recent["items"]):
                    break
                offset += len(recent["items"])
                if not recent["items"] or offset >= recent["total"]:
                    raise ToolError("Memory outside audit window")
        record = {"memory_id": memory_id, "binding": tag, "reason": reason}
        updated = await self.memory.update_memory_unit(
            binding.bank,
            memory_id,
            state="invalidated",
            reason=json.dumps({"source": "memory-audit", **record}),
            request_context=ctx,
        )
        if updated is None:
            raise ToolError("Memory unavailable")
        return ToolResult(content=json.dumps(record), structured_content=record)

    async def on_call_tool(self, context, call_next):
        if context.message.name in ("list_memories", "invalidate_memory"):
            return await self.audit(
                context.message.name, context.message.arguments or {}
            )
        if context.message.name == "retain":
            from hindsight_api.api.mcp import get_current_api_key

            binding = binding_for_key(get_current_api_key() or "")
            arguments = prepare_retain(context.message.arguments or {}, binding)
            context = context.copy(
                message=context.message.model_copy(update={"arguments": arguments})
            )
        result = await call_next(context)
        if context.message.name != "recall":
            return result
        payload = result.structured_content
        if payload is None:
            payload = json.loads(result.content[0].text)
        return untrusted_memory(payload)


class MemoryTools(MCPExtension):
    def register_tools(self, mcp, memory):
        mcp.add_middleware(RecallBoundary(memory))


class ConnectorRetain(HttpExtension):
    def get_router(self, memory):
        router = APIRouter()

        def authenticate_connector(request):
            token = os.environ["CONNECTOR_RETAIN_TOKEN"]
            supplied = request.headers.get("authorization", "").encode()
            if not token or not compare_digest(supplied, ("Bearer " + token).encode()):
                raise HTTPException(status_code=401)

        @router.get("/connector/audit-counts")
        async def audit_counts(request: Request, since: datetime, until: datetime):
            from hindsight_api.models import RequestContext

            authenticate_connector(request)
            if since.tzinfo is None or until.tzinfo is None or since > until:
                raise HTTPException(status_code=400)
            memory_ids = defaultdict(list)
            ctx = RequestContext(api_key=os.environ["HINDSIGHT_API_TENANT_API_KEY"])
            counts = dict.fromkeys(AUDIT_REASONS, 0)
            offset = 0
            while True:
                page = await memory.list_memory_units(
                    "homelab",
                    state="invalidated",
                    limit=100,
                    offset=offset,
                    request_context=ctx,
                )
                for item in page["items"]:
                    if (
                        not since
                        <= datetime.fromisoformat(item["invalidated_at"])
                        <= until
                    ):
                        continue
                    try:
                        record = json.loads(item["invalidation_reason"] or "")
                    except ValueError:
                        continue
                    if (
                        isinstance(record, dict)
                        and record.get("source") == "memory-audit"
                        and record.get("memory_id") == item["id"]
                        and record.get("binding")
                        == next(
                            (tag for tag in item["tags"] if tag.startswith("binding:")),
                            "none",
                        )
                        and isinstance(record.get("reason"), str)
                        and record["reason"] in counts
                    ):
                        counts[record["reason"]] += 1
                        if (
                            record["binding"] != "none"
                            or request.query_params.get("unbound") == "1"
                        ):
                            memory_ids[record["binding"]].append(item["id"])
                offset += len(page["items"])
                if not page["items"] or offset >= page["total"]:
                    return {"counts": counts, "memoryIds": memory_ids}

        @router.post("/connector/retain")
        async def retain(request: Request):
            authenticate_connector(request)
            # Forward only the retain body to the fixed bank inside this process.
            async with httpx.AsyncClient(
                transport=httpx.ASGITransport(app=request.app)
            ) as client:
                upstream = await client.post(
                    "http://localhost/v1/default/banks/homelab/memories",
                    content=await request.body(),
                    headers={
                        "Content-Type": "application/json",
                        "Authorization": "Bearer "
                        + os.environ["HINDSIGHT_API_TENANT_API_KEY"],
                    },
                )
            return Response(status_code=upstream.status_code)

        return router
