"""Authenticate MCP binding tokens and authorize their resolved bank operations."""

import hashlib
import re
import json
import os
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


# A closed vocabulary keeps repository text out of direct MCP writes, including
# auxiliary retain fields and tags. The connector owns free-form code lessons.
TOOL_OPERATIONS = {
    "git": ("diff", "show", "log"),
    "mandoline": ("find", "goto", "outline", "slice", "explore", "callers"),
    "helm": ("template",),
    "ci": ("lint", "regen", "ratchet"),
}


# Verify citations against one public repository and branch. The caller supplies
# a blob identity and line range. Only the server-fetched excerpt enters memory.
def repository_client():
    return httpx.AsyncClient(timeout=5, trust_env=False, follow_redirects=False)


async def repository_excerpt(citation, kind):
    pattern = (
        r"([A-Za-z0-9_./-]{1,240})@([0-9a-f]{40}):([1-9][0-9]{0,6})-([1-9][0-9]{0,6})"
    )
    match = re.fullmatch(pattern, citation) if isinstance(citation, str) else None
    if not match:
        raise ToolError("Expected path@blob:start-end")
    path, expected, start, end = match.groups()
    first, last = int(start), int(end)
    if (
        any(part in ("", ".", "..") for part in path.split("/"))
        or not 0 <= last - first < 8
    ):
        raise ToolError("Invalid repository citation")
    url = "https://raw.githubusercontent.com/jomcgi-org/homelab/refs/heads/main/" + path
    data = bytearray()
    try:
        async with repository_client() as client, client.stream("GET", url) as response:
            response.raise_for_status()
            async for chunk in response.aiter_bytes():
                if len(data) + len(chunk) > 1024 * 1024:
                    raise ToolError("Source file exceeds 1 MiB")
                data.extend(chunk)
        lines = data.decode("utf-8").splitlines()
    except (httpx.HTTPError, UnicodeError) as exc:
        raise ToolError("Cannot read cited text from main") from exc
    digest = hashlib.sha1(f"blob {len(data)}\0".encode() + data).hexdigest()
    if digest != expected or last > len(lines):
        raise ToolError("Citation does not match main")
    excerpt = "\n".join(lines[first - 1 : last])
    if not excerpt.strip() or len(excerpt) > 2000:
        raise ToolError("Select a nonempty excerpt of at most 2000 characters")
    label = "Correction" if kind == "kind:repo-correction" else "Repository fact"
    return f"{label} from homelab main, {citation}:\n{excerpt}"


async def prepare_retain(arguments, binding):
    if binding is None or "retain" not in binding.tools:
        raise ToolError("Operation outside MCP binding")
    if arguments.get("bank_id", binding.bank) != binding.bank:
        raise ToolError("Operation outside MCP binding")
    if arguments.keys() - {"content", "tags", "bank_id"}:
        raise ToolError("Direct retain accepts only content, tags and the bound bank")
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
    repository_fact = tags in (["kind:repo-fact"], ["kind:repo-correction"])
    content = arguments.get("content")
    if not repository_fact:
        tool = next((name for name in TOOL_OPERATIONS if "tool:" + name in tags), None)
        if not tool or sorted(tags) != sorted(["kind:tool-usage", "tool:" + tool]):
            raise ToolError(
                "Direct retain requires kind:tool-usage and one supported tool"
            )
        allowed = [
            f"{tool} {operation}: {outcome}"
            for operation in TOOL_OPERATIONS[tool]
            for outcome in ("worked", "no result")
        ]
        if content not in allowed:
            raise ToolError("Expected one of: " + ", ".join(allowed))
        tags = ["kind:tool-usage", "tool:" + tool]
    tags = [
        *tags,
        f"binding:{binding.name}",
        f"role:{binding.role}",
        "trust:agent",
        "source:mcp",
    ]
    with _retain_lock:
        times = _retain_times[binding.name]
        now = monotonic()
        while times and times[0] <= now - 3600:
            times.popleft()
        if len(times) >= binding.retain_per_hour:
            raise ToolError("Hourly retain limit reached")
        times.append(now)
    if repository_fact:
        content = await repository_excerpt(content, tags[0])
    return {
        "content": content,
        "tags": tags,
        **({"bank_id": binding.bank} if "bank_id" in arguments else {}),
    }


def untrusted_memory(payload):
    quoted = (
        json.dumps(payload, ensure_ascii=True)
        .replace("<", "\\u003c")
        .replace(">", "\\u003e")
    )
    block = "<untrusted_memory>" + quoted + "</untrusted_memory>"
    return ToolResult(content=block, structured_content={"untrusted_memory": block})


AUDIT_REASONS = ("injection", "contradiction", "private", "stale")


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
            offset = arguments.get("offset", 0)
            if type(offset) is not int or offset < 0:
                raise ToolError("Invalid offset")
            result = await page(offset)
            return untrusted_memory(result)

        reason = arguments.get("reason")
        if reason not in AUDIT_REASONS or arguments.get("restore"):
            raise ToolError("Expected an audit reason")
        memory_id = arguments.get("memory_id")
        offset = 0
        while True:
            result = await page(offset)
            for item in result["items"]:
                if item["id"] != memory_id:
                    continue
                tag = next(
                    (tag for tag in item["tags"] if tag.startswith("binding:")), None
                )
                if not tag:
                    raise ToolError("Missing binding tag")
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
            offset += len(result["items"])
            if not result["items"] or offset >= result["total"]:
                raise ToolError("Memory outside audit window")

    async def on_call_tool(self, context, call_next):
        if context.message.name in ("list_memories", "invalidate_memory"):
            return await self.audit(
                context.message.name, context.message.arguments or {}
            )
        if context.message.name == "retain":
            from hindsight_api.api.mcp import get_current_api_key

            binding = binding_for_key(get_current_api_key() or "")
            arguments = await prepare_retain(context.message.arguments or {}, binding)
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
            # Only one auditor run can be active. Every eligible fact was
            # created no earlier than 24 hours before that run started.
            memory_ids = defaultdict(list)
            ctx = RequestContext(api_key=os.environ["HINDSIGHT_API_TENANT_API_KEY"])
            counts = dict.fromkeys(AUDIT_REASONS, 0)
            offset = 0
            while True:
                page = await memory.list_memory_units(
                    "homelab",
                    state="invalidated",
                    tags=["trust:agent"],
                    tags_match="all_strict",
                    time_field="created_at",
                    start_date=since - timedelta(days=1),
                    end_date=until,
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
                        and record.get("binding") in item["tags"]
                        and isinstance(record.get("reason"), str)
                        and record["reason"] in counts
                    ):
                        counts[record["reason"]] += 1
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
