// A live app: one page that its users can change while it runs. The server
// needs Node 26 and git, and no packages. ARCHITECTURE.md has the design.
import { execFile } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import {
  constants as fsConstants,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  watch,
  writeFileSync,
} from "node:fs";
import {
  lstat,
  mkdir,
  open,
  readFile,
  realpath,
  rename,
  rm,
  writeFile,
} from "node:fs/promises";
import http from "node:http";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import vm from "node:vm";

const run = promisify(execFile);

export const LIBS = "https://artifact.jomcgi.dev/_lib/";
export const MESH_TOOLS = [
  "peers",
  "ask",
  "notify",
  "mesh_inbox",
  "ack",
  "attach",
];
export const DEFAULT_MODELS = [
  "anthropic/claude-sonnet-5.6",
  "anthropic/claude-haiku-4.5",
];
export const DEFAULT_ADMIN_GROUPS = ["authentik Admins", "human_operator"];

const KIB = 1024;
const STATE_BODY = 256 * KIB;
const LLM_BODY = 128 * KIB;
const MUTATE_BODY = 2048 * KIB;
const HTML_LIMIT = 512 * KIB;
const UPSTREAM_LIMIT = 4096 * KIB;
const STATE_LIMIT = 8192 * KIB;
// The proxy permits up to 9 MiB of compacted state JSON plus the rev wrapper.
const STATE_ANSWER_LIMIT = STATE_LIMIT + 1024 * KIB + 1024;
// The state proxy can read and write its bucket in one call, 10 s for each.
const STATE_TIMEOUT_MS = 25_000;
// Fit startup retries inside the 30 s actor wakeupProbe.
const STATE_STARTUP_BUDGET_MS = 20_000;
const STATE_STARTUP_ATTEMPT_MS = 5_000;
const STATE_RETRY_MS = [250, 500, 1000, 2000, 4000];
const MAX_STATE_KEYS = 2000;
const MAX_PATCH_OPS = 100;
const MAX_STREAMS = 200;
const MAX_STREAMS_PER_USER = 8;
const STREAM_BUFFER_LIMIT = 64 * KIB;
const GLOBAL_STREAM_BUFFER_LIMIT = 4096 * KIB;
const RELOAD_DEBOUNCE_MS = 60;
const HEARTBEAT_MS = 20_000;
const MAIN_PAGE = "public/index.html";
const RUNTIME_TAG = '<script defer src="/_runtime/live-app.js"></script>';

export const CSP = [
  "default-src 'none'",
  `script-src 'self' 'unsafe-inline' ${LIBS}`,
  `style-src 'self' 'unsafe-inline' ${LIBS}`,
  "img-src 'self' data: blob:",
  `font-src 'self' data: ${LIBS}`,
  "connect-src 'self'",
  "frame-ancestors 'self'",
  "base-uri 'none'",
  "form-action 'self'",
].join("; ");

const SECURITY_HEADERS = {
  "content-security-policy": CSP,
  "x-content-type-options": "nosniff",
  "referrer-policy": "no-referrer",
  "x-frame-options": "SAMEORIGIN",
};

const TEXT_TYPES = {
  ".html": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".svg": "image/svg+xml",
  ".txt": "text/plain; charset=utf-8",
};
const TYPES = {
  ...TEXT_TYPES,
  ".mjs": "text/javascript; charset=utf-8",
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".webp": "image/webp",
  ".gif": "image/gif",
  ".ico": "image/x-icon",
  ".woff2": "font/woff2",
};

class HttpError extends Error {
  constructor(status, code, extra = {}) {
    super(code);
    this.status = status;
    this.body = { ok: false, error: code, ...extra };
  }
}

// ---------- Paths ----------

const UNRESERVED = /[A-Za-z0-9._~-]/;

// The edge compares a path as sent, and this server decodes it. So only a path
// with one spelling may pass. projects/roam/proxy.mjs has the same rule.
export function isCanonicalPath(urlPath) {
  const raw = urlPath.split("?")[0];
  if (!/^\/[\x21-\x7e]*$/.test(raw) || /[\\#]/.test(raw)) return false;
  for (const [, hex] of raw.matchAll(/%(.{0,2})/g)) {
    if (!/^[0-9a-f]{2}$/i.test(hex)) return false;
    const code = Number.parseInt(hex, 16);
    const char = String.fromCharCode(code);
    if (code < 0x20 || code === 0x7f || char === "/" || char === "\\")
      return false;
    if (UNRESERVED.test(char)) return false;
  }
  let decoded;
  try {
    decoded = decodeURIComponent(raw);
  } catch {
    return false;
  }
  return path.posix.normalize(decoded) === decoded;
}

/** True for a text file in public/ that a mutation may write. */
export function isWritablePath(file) {
  const segments = file.split("/");
  return (
    file.length <= 200 &&
    segments.length >= 2 &&
    segments.shift() === "public" &&
    segments.every((part) => /^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(part)) &&
    Object.hasOwn(TEXT_TYPES, path.posix.extname(file))
  );
}

const inside = (root, file) => file.startsWith(root + path.sep);
const isTemporary = (name) => /^\.|~$|\.(?:tmp|sw[a-z])$|^4913$/.test(name);

// ---------- Pre-flight ----------

// A `<` in an attribute value is legal, so the tag pattern reads the quotes.
const TAG = "<script\\b((?:\"[^\"]*\"|'[^']*'|[^'\">])*)>";
const URL_PATTERNS = [
  /\b(?:src|href)\s*=\s*(?:"([^"]*)"|'([^']*)'|`([^`]*)`|([^\s"'`>]+))/gi,
  /\b(?:fetch|import|EventSource|WebSocket)\s*\(\s*(?:"([^"]*)"|'([^']*)'|`([^`]*)`)/g,
  /\b(?:from|import)\s*(?:"([^"]*)"|'([^']*)')/g,
  /\burl\(\s*(?:"([^"]*)"|'([^']*)'|([^\s"')]+))/gi,
];

function externalUrlErrors(text, name) {
  const found = new Set();
  for (const pattern of URL_PATTERNS) {
    for (const [, ...groups] of text.matchAll(pattern)) {
      const value = (groups.find((group) => group !== undefined) ?? "").trim();
      if (!/^(?:(?:https?|wss?):|[\\/]{2})/i.test(value)) continue;
      let href = "";
      try {
        href = new URL(value, "https://page.invalid/").href;
      } catch {
        // A URL that does not parse stays refused.
      }
      if (!href.startsWith(LIBS)) found.add(value.slice(0, 200));
    }
  }
  return [...found].map(
    (value) => `${name}: external URL ${value}; only ${LIBS} is allowed`,
  );
}

function scriptError(code, name) {
  try {
    new vm.Script(code, { filename: name });
    return null;
  } catch (error) {
    const where = String(error.stack).split("\n")[0];
    return `${where.startsWith(name) ? where : name}: ${error.message}`;
  }
}

export function preflightScript(code, name = "script.js") {
  const error = scriptError(code, name);
  const errors = [...(error ? [error] : []), ...externalUrlErrors(code, name)];
  return errors.length ? { ok: false, errors } : { ok: true };
}

/** Reads the scripts as a browser does: a script ends at the first end tag. */
function readScripts(html) {
  const token = new RegExp(
    `<!--[\\s\\S]*?(?:-->|$)|${TAG}|</script\\s*>`,
    "gi",
  );
  const scripts = [];
  for (let match = token.exec(html); match; match = token.exec(html)) {
    const [text, attributes] = match;
    if (text.startsWith("<!--")) {
      if (!text.endsWith("-->")) return { scripts, error: "open comment" };
      continue;
    }
    if (text[1] === "/") return { scripts, error: "unbalanced <script> tags" };
    const end = /<\/script\s*>/gi;
    end.lastIndex = token.lastIndex;
    const close = end.exec(html);
    if (!close) return { scripts, error: "unbalanced <script> tags" };
    scripts.push({
      attributes,
      code: html.slice(token.lastIndex, close.index),
    });
    token.lastIndex = end.lastIndex;
  }
  return { scripts, error: null };
}

function parseHtmlAttributes(raw) {
  const attrs = new Map();
  const pattern =
    /([^\s"'<>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
  for (const match of raw.matchAll(pattern)) {
    const name = match[1].toLowerCase();
    const value = match[2] ?? match[3] ?? match[4] ?? "";
    if (!attrs.has(name)) attrs.set(name, value);
  }
  return attrs;
}

export function preflightHtml(html, name = "index.html") {
  if (typeof html !== "string" || !html.trim())
    return { ok: false, errors: [`${name}: the page is empty`] };
  if (Buffer.byteLength(html) > HTML_LIMIT)
    return { ok: false, errors: [`${name}: the page is over 512 KiB`] };
  const errors = [];
  for (const tag of ["html", "body"])
    if (!new RegExp(`<${tag}[\\s>]`, "i").test(html))
      errors.push(`${name}: no <${tag}> tag`);
  const { scripts, error } = readScripts(html);
  if (error) errors.push(`${name}: ${error}`);
  scripts.forEach(({ attributes, code }, index) => {
    const attrs = parseHtmlAttributes(attributes);
    if (attrs.has("src")) return;
    if (/^application\/json(?:\s*;|$)/i.test((attrs.get("type") ?? "").trim()))
      return;
    const problem = scriptError(code, `${name} script ${index + 1}`);
    if (problem) errors.push(problem);
  });
  errors.push(...externalUrlErrors(html, name));
  return errors.length ? { ok: false, errors } : { ok: true };
}

function preflightFile(name, text) {
  switch (path.posix.extname(name)) {
    case ".html":
      return preflightHtml(text, name).errors ?? [];
    case ".js":
      return preflightScript(text, name).errors ?? [];
    case ".json":
      try {
        JSON.parse(text);
        return [];
      } catch (error) {
        return [`${name}: ${error.message}`];
      }
    default:
      return [];
  }
}

// The index of the last match of a global pattern, or -1. It reads the text as
// it is: toLowerCase() makes some characters longer, such as U+0130, and that
// moves each later index.
function lastMatchIndex(text, pattern) {
  let at = -1;
  for (const match of text.matchAll(pattern)) at = match.index;
  return at;
}

/** Puts the runtime tag before the last `</body>`, or at the end. */
export function injectRuntime(html) {
  const at = lastMatchIndex(html, /<\/body>/gi);
  return at < 0
    ? `${html}\n${RUNTIME_TAG}\n`
    : `${html.slice(0, at)}${RUNTIME_TAG}\n${html.slice(at)}`;
}

/** Takes the page out of a model answer, with or without a code fence. */
export function extractHtml(text) {
  const start = text.search(/<!doctype html|<html[\s>]/i);
  const end = lastMatchIndex(text, /<\/html>/gi);
  return start < 0 || end < start ? "" : `${text.slice(start, end + 7)}\n`;
}

// ---------- Browser runtime ----------

// The server sends the source of this function as /_runtime/live-app.js. It
// uses only browser globals. A page cannot change it.
function browserRuntime() {
  if (window.LiveApp) return;

  async function call(method, url, body) {
    const response = await fetch(url, {
      method,
      headers: body ? { "content-type": "application/json" } : {},
      body: body ? JSON.stringify(body) : undefined,
    });
    const answer = await response.json().catch(() => ({}));
    if (response.ok) return answer;
    const error = new Error(
      answer.errors?.join("\n") || answer.error || `HTTP ${response.status}`,
    );
    throw Object.assign(error, { status: response.status, body: answer });
  }

  function channel() {
    const watchers = new Set();
    let last;
    return {
      get: () => last,
      send(value) {
        last = value;
        for (const watcher of [...watchers]) watcher(value);
      },
      watch(watcher) {
        watchers.add(watcher);
        if (last !== undefined) watcher(last);
        return () => watchers.delete(watcher);
      },
    };
  }

  const state = channel();
  const presence = channel();
  const connection = channel();
  let rev = -1;
  let build;
  let me;

  async function loadState() {
    const answer = await call("GET", "/_api/state");
    if (answer.rev > rev) {
      rev = answer.rev;
      state.send(answer.state);
    }
    return state.get();
  }

  function changeState(change) {
    if (change.rev <= rev) return;
    if (change.rev !== rev + 1) {
      loadState().catch(() => {});
      return;
    }
    const removed = new Set(change.del);
    const kept = Object.entries(state.get()).filter(
      ([key]) => !removed.has(key),
    );
    rev = change.rev;
    // fromEntries makes an own property of each key, "__proto__" too.
    state.send(Object.fromEntries([...kept, ...Object.entries(change.set)]));
  }

  function connect() {
    const events = new EventSource("/_events");
    const on = (name, act) =>
      events.addEventListener(name, (event) => act(JSON.parse(event.data)));
    // The first event of each connection. After a gap, the page can be old.
    on("hello", (hello) => {
      if (build !== undefined && build !== hello.build) {
        window.location.reload();
        return;
      }
      build = hello.build;
      rev = -1;
      connection.send("live");
      loadState().catch(() => {});
    });
    on("reload", () => window.location.reload());
    on("state", changeState);
    on("presence", presence.send);
    events.addEventListener("error", () => {
      connection.send("reconnecting");
      // The browser does not try again after an answer that is no stream.
      if (events.readyState === EventSource.CLOSED) setTimeout(connect, 3000);
    });
  }

  const payload = (value) =>
    typeof value === "string" ? { prompt: value } : value;

  const api = {
    me() {
      me ??= call("GET", "/_api/me").catch((error) => {
        me = undefined;
        throw error;
      });
      return me;
    },
    state: {
      get: async () => ({ ...(state.get() ?? (await loadState())) }),
      patch: (change) => call("PATCH", "/_api/state", change),
      watch: state.watch,
    },
    presence: { watch: presence.watch },
    connection: { watch: connection.watch },
    llm: (value) => call("POST", "/_api/llm", payload(value)),
    mesh: async (tool, args = {}) =>
      (await call("POST", "/_api/mesh", { tool, args })).result,
    mutate: (value) => call("POST", "/_api/mutate", payload(value)),
    versions: async () => (await call("GET", "/_api/versions")).versions,
    rollback: (sha) => call("POST", "/_api/rollback", { sha }),
  };
  for (const part of [api, api.state, api.presence, api.connection])
    Object.freeze(part);
  Object.defineProperty(window, "LiveApp", { value: api });
  connect();
}

const RUNTIME_SOURCE = `(() => {\n"use strict";\n${browserRuntime}\nbrowserRuntime();\n})();\n`;

// ---------- Versions page ----------

const escapeHtml = (text) =>
  String(text).replace(
    /[&<>"']/g,
    (char) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        char
      ],
  );

const utc = (date) =>
  `${new Date(date).toISOString().slice(0, 16).replace("T", " ")} UTC`;

// This page reads no file of the app, so a broken app cannot break it.
function versionsPage(versions) {
  const current = versions.find((version) => version.isCurrent);
  const rows = versions.map(
    (version) => `<tr>
<th scope="row">${escapeHtml(version.message)}</th>
<td data-label="Version"><code>${version.shortSha}</code></td>
<td data-label="Time"><time datetime="${escapeHtml(version.date)}">${utc(version.date)}</time></td>
<td data-label="Action">${
      version.isCurrent
        ? "Current"
        : `<button type="button" class="btn" data-sha="${version.sha}" aria-label="Restore ${version.shortSha}">Restore</button>`
    }</td>
</tr>`,
  );
  return `<!doctype html>
<html lang="en" data-motion="quiet">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Versions</title>
<link rel="stylesheet" href="/_kit/kit.css" />
</head>
<body>
<main class="page">
<header class="hero">
<p class="kicker"><span class="kicker-name">Versions</span><span class="kicker-rev">${current?.shortSha ?? "none"}</span></p>
<h1>Restore a version of this page</h1>
<p class="lede">A restore changes the page for each reader. It adds a version, and it keeps the shared state.</p>
<dl class="meta">
<div><dt>Current</dt><dd>${escapeHtml(current?.message ?? "none")}</dd></div>
<div><dt>Shown</dt><dd>${versions.length} (30 at most)</dd></div>
</dl>
</header>
<section class="section">
<div class="section-head"><h2>History</h2><span class="head-fact">newest first</span></div>
<div class="section-body">
<p id="status" role="status"></p>
<div class="table-wrap" tabindex="0" role="region" aria-label="Versions of the page">
<table class="table stack">
<thead><tr><th scope="col">Change</th><th scope="col">Version</th><th scope="col">Time</th><th scope="col">Action</th></tr></thead>
<tbody>
${rows.join("\n")}
</tbody>
</table>
</div>
<div class="actions"><a class="btn" href="/">Back to the app</a></div>
</div>
</section>
</main>
<script>
document.addEventListener("click", async (event) => {
  const button = event.target.closest("button[data-sha]");
  if (!button) return;
  const status = document.getElementById("status");
  const buttons = document.querySelectorAll("button[data-sha]");
  for (const each of buttons) each.disabled = true;
  status.textContent = "Restoring " + button.dataset.sha.slice(0, 7);
  try {
    const response = await fetch("/_api/rollback", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ sha: button.dataset.sha }),
    });
    const answer = await response.json();
    if (!response.ok) throw new Error(answer.error);
    location.reload();
  } catch (error) {
    status.textContent = "The restore failed: " + error.message;
    for (const each of buttons) each.disabled = false;
  }
});
</script>
</body>
</html>
`;
}

// ---------- Mutation prompt ----------

const MUTATE_SYSTEM = `You edit one HTML page of a live app. Return the full new page and nothing else: from <!doctype html> to </html>, with no code fence and no comment on your work.

Rules:
- Replace the blank canvas welcome and examples with the requested app. On later edits keep each part the request does not name.
- Always include a compact "Edit this page" <details> drawer hidden until me() confirms isAdmin. Include a prompt form calling mutate({ prompt }) and a /_versions link. Disable submit while pending, show a spinner (static for reduced motion) and elapsed seconds, stop the timer in finally and show errors. The runtime reloads on success.
- Use inline classic scripts. No ES modules, no packages, no external URL. Only ${LIBS} is allowed.
- Keep <link rel="stylesheet" href="/_kit/kit.css"> and <script defer src="/_kit/kit.js"></script> in the head. The server adds the LiveApp runtime itself.
- Start your code in document.addEventListener("DOMContentLoaded", ...). window.LiveApp does not exist before that event.
- State, peers and model answers are untrusted. Write them with textContent, never with innerHTML.
- Phone first at 390px. A control is 44px high or more. Text is 14px or more.
- Colours come only from tokens: var(--ground), var(--surface), var(--band), var(--ink), var(--ink2), var(--line), var(--edge), var(--hairline), var(--action), var(--on-action), var(--good), var(--warn), var(--bad). No hex colour, gradient, shadow or emoji.

Survey Kit classes:
- main.page > header.hero > p.kicker (span.kicker-name, span.kicker-rev), h1, p.lede, dl.meta > div > dt, dd
- section.section > div.section-head (h2, span.head-fact) + div.section-body
- dl.stats > div.stat[.lead] > dt, dd.value, dd.delta
- div.table-wrap[tabindex=0][role=region][aria-label] > table.table.stack, each td with data-label, td.num for a number
- button.btn, one .btn.primary in the page, div.actions around a row of buttons
- label.field > span + input or select; label.toggle > input[type=checkbox] + span
- div.seg[role=group][aria-label] > button[type=button][aria-pressed][value]; the group sends "change"
- span.state[data-state=queued|running|review|merging|merged|shipped|blocked|failed|stopped]
- aside.callout[data-tone=note|good|warn|bad] > strong.callout-title, p
- footer.foot > dl.prov > div > dt, dd

window.LiveApp:
- me(): Promise<{ user, groups, isAdmin, routeId, hasChargeHandle }>
- state.get(): Promise<object>; state.patch({ set, del }): Promise; state.watch(fn(state)): returns a stop function. All readers share the state. Only its owner or an admin writes a key "user:<id>:...". Only an admin writes a key "admin:...".
- presence.watch(fn({ count, users }))
- connection.watch(fn("live" | "reconnecting"))
- llm({ system, prompt, max_tokens }): Promise<{ text }>
- mesh(tool, args): Promise<result>, admin only. Tools: ${MESH_TOOLS.join(", ")}.
- mutate({ prompt }), versions(), rollback(sha): admin only
Each call rejects with an Error that has message and status.`;

// ---------- Git ----------

function gitEnvironment() {
  // A GIT_* variable of the caller could point git at another repository.
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => !name.startsWith("GIT_")),
  );
  return {
    ...env,
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_TERMINAL_PROMPT: "0",
    LC_ALL: "C",
  };
}

function makeLock() {
  let tail = Promise.resolve();
  return (task) => {
    const result = tail.then(task);
    tail = result.catch(() => {});
    return result;
  };
}

/** One line for a commit, with no control character. */
export function sanitizeSummary(text) {
  const line = String(text ?? "")
    .replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]+/gu, " ")
    .replace(/\s+/g, " ")
    .trim();
  return [...line].slice(0, 120).join("") || "update the page";
}

class Versions {
  constructor(appDir) {
    this.appDir = appDir;
    this.publicDir = path.join(appDir, "public");
    this.gitDir = path.join(appDir, ".git");
    this.lock = makeLock();
  }

  // The explicit paths keep git in this folder. The app folder can stand in
  // another repository, and git would else find that one.
  async git(...args) {
    const { stdout } = await run(
      "git",
      [
        `--git-dir=${this.gitDir}`,
        `--work-tree=${this.appDir}`,
        "-c",
        "core.hooksPath=/dev/null",
        ...args,
      ],
      { cwd: this.appDir, env: gitEnvironment(), maxBuffer: 16 * 1024 * KIB },
    );
    return stdout.trim();
  }

  has(object) {
    return this.git("cat-file", "-e", object).then(
      () => true,
      () => false,
    );
  }

  async start() {
    if (!existsSync(this.gitDir))
      await run("git", ["init", "--quiet", this.appDir], {
        env: gitEnvironment(),
      });
    // This server is the only writer. A lock at the start is from a crash.
    rmSync(path.join(this.gitDir, "index.lock"), { force: true });
    await this.git("config", "user.name", "Live App");
    await this.git("config", "user.email", "live-app@localhost");
    const ignore = path.join(this.appDir, ".gitignore");
    const existing = existsSync(ignore)
      ? readFileSync(ignore, "utf8")
          .split("\n")
          .map((line) => line.trim())
          .filter(Boolean)
      : [];
    // Anchor ignore rules at appDir root so files like public/state.db.js stay tracked.
    const normalized = existing.filter(
      (line) => line !== "state.db*" && line !== "*.tmp",
    );
    for (const rule of ["/state.db*", "/*.tmp"])
      if (!normalized.includes(rule)) normalized.push(rule);
    if (normalized.join("\n") !== existing.join("\n"))
      writeFileSync(ignore, `${normalized.join("\n")}\n`);
    if (!(await this.has("HEAD"))) await this.commit("init: starter app");
  }

  async commit(message, user) {
    await this.git("add", "--all", "--", "public", ".gitignore");
    await this.git(
      "commit",
      "--quiet",
      "--allow-empty",
      "--no-gpg-sign",
      "-m",
      message,
      ...(user ? ["-m", `User: ${user}`] : []),
    );
    return this.git("rev-parse", "HEAD");
  }

  /** Saves edits that came from the disk, so the next write can be undone. */
  async checkpoint() {
    const dirty = await this.git(
      "status",
      "--porcelain",
      "--",
      "public",
      ".gitignore",
    );
    if (dirty) await this.commit("checkpoint: edits on disk");
  }

  // --no-overlay also removes the files that the version does not have.
  checkout(sha) {
    return this.git("checkout", "--quiet", "--no-overlay", sha, "--", "public");
  }

  async list() {
    const head = await this.git("rev-parse", "HEAD");
    const log = await this.git("log", "-n", "30", "--format=%H%x1f%cI%x1f%s");
    return log.split("\n").map((line) => {
      const [sha, date, message] = line.split("\x1f");
      return {
        sha,
        shortSha: sha.slice(0, 7),
        date,
        message,
        isCurrent: sha === head,
      };
    });
  }

  async assertRegularPublicDir() {
    const stat = await lstat(this.publicDir).catch(() => null);
    if (!stat || stat.isSymbolicLink() || !stat.isDirectory())
      throw new HttpError(400, "invalid_path", { file: "public" });
  }

  async assertSafeAncestorChain(name, { createDirs = false } = {}) {
    await this.assertRegularPublicDir();
    const parts = name.slice("public/".length).split("/");
    const dirs = parts.slice(0, -1);
    let current = this.publicDir;
    for (const part of dirs) {
      current = path.join(current, part);
      const stat = await lstat(current).catch(() => null);
      if (stat) {
        if (stat.isSymbolicLink() || !stat.isDirectory())
          throw new HttpError(400, "invalid_path", { file: name });
      } else if (createDirs) {
        await mkdir(current);
      } else {
        return { exists: false, target: path.join(this.appDir, name) };
      }
    }
    return { exists: true, target: path.join(this.appDir, name) };
  }

  async readRegularFile(name, maxBytes = HTML_LIMIT) {
    const { exists, target } = await this.assertSafeAncestorChain(name, {
      createDirs: false,
    });
    if (!exists) return "";
    let handle;
    try {
      handle = await open(
        target,
        fsConstants.O_RDONLY | fsConstants.O_NOFOLLOW,
      );
    } catch (error) {
      if (error.code === "ENOENT") return "";
      if (error.code === "ELOOP")
        throw new HttpError(400, "invalid_path", { file: name });
      throw error;
    }
    try {
      const stat = await handle.stat();
      if (!stat.isFile())
        throw new HttpError(400, "invalid_path", { file: name });
      if (stat.size > maxBytes) throw new HttpError(413, "file_too_large");
      return await handle.readFile({ encoding: "utf8" });
    } finally {
      await handle.close();
    }
  }

  async assertTreeRegularFiles(sha) {
    const listing = await this.git("ls-tree", "-r", sha, "--", "public");
    if (!listing) throw new HttpError(409, "version_has_no_page");
    for (const line of listing.split("\n")) {
      const mode = line.split(/\s+/, 1)[0];
      if (mode !== "100644" && mode !== "100755")
        throw new HttpError(409, "version_has_unsupported_file");
    }
  }

  write(files, message, user, expected) {
    return this.lock(async () => {
      await this.assertRegularPublicDir();
      const root = await realpath(this.publicDir);
      const plan = [];
      for (const [name, text] of Object.entries(files)) {
        const { target } = await this.assertSafeAncestorChain(name, {
          createDirs: true,
        });
        const folder = path.dirname(target);
        const real = await realpath(folder);
        if (real !== root && !inside(root, real))
          throw new HttpError(400, "invalid_path", { file: name });
        const existing = await lstat(target).catch(() => null);
        if (existing?.isSymbolicLink())
          throw new HttpError(400, "invalid_path", { file: name });
        if (existing?.isDirectory())
          throw new HttpError(409, "path_is_a_folder", { file: name });
        plan.push({ target, text, temporary: `${target}.${randomUUID()}.tmp` });
      }
      if (expected) {
        const now = await this.readRegularFile(expected.name, HTML_LIMIT);
        if (now !== expected.text)
          throw new HttpError(409, "page_changed_during_the_mutation");
      }
      await this.checkpoint();
      try {
        for (const { temporary, text } of plan)
          await writeFile(temporary, text);
        for (const { temporary, target } of plan)
          await rename(temporary, target);
        return await this.commit(message, user);
      } catch (error) {
        for (const { temporary } of plan) await rm(temporary, { force: true });
        await this.checkout("HEAD");
        throw error;
      }
    });
  }

  rollback(input, user) {
    return this.lock(async () => {
      await this.assertRegularPublicDir();
      const sha = await this.git(
        "rev-parse",
        "--verify",
        "--quiet",
        `${input}^{commit}`,
      ).catch(() => {
        throw new HttpError(404, "unknown_version");
      });
      if (!(await this.has(`${sha}:${MAIN_PAGE}`)))
        throw new HttpError(409, "version_has_no_page");
      await this.assertTreeRegularFiles(sha);
      await this.checkpoint();
      await this.checkout(sha);
      const shortSha = sha.slice(0, 7);
      const made = await this.commit(`rollback: restore ${shortSha}`, user);
      return { sha: made, restoredFrom: sha };
    });
  }
}

// ---------- State ----------

function validKey(key) {
  return (
    typeof key === "string" &&
    key.length > 0 &&
    key.length <= 200 &&
    !/\p{Cc}/u.test(key)
  );
}

function mayWrite(caller, key) {
  if (caller.isAdmin) return true;
  if (key.startsWith("admin:")) return false;
  return !key.startsWith("user:") || key.startsWith(`user:${caller.user}:`);
}

class State {
  constructor(dataDir) {
    mkdirSync(dataDir, { recursive: true, mode: 0o700 });
    this.db = new DatabaseSync(path.join(dataDir, "state.db"));
    this.db.exec(`PRAGMA journal_mode = WAL;
      PRAGMA busy_timeout = 5000;
      CREATE TABLE IF NOT EXISTS kv(
        key TEXT PRIMARY KEY,
        value TEXT NOT NULL,
        updated_at INTEGER NOT NULL,
        updated_by TEXT NOT NULL
      );`);
    this.all = this.db.prepare("SELECT key, value FROM kv ORDER BY key");
    this.set = this.db.prepare(
      `INSERT INTO kv(key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
       ON CONFLICT(key) DO UPDATE SET value = excluded.value,
         updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
    );
    this.remove = this.db.prepare("DELETE FROM kv WHERE key = ?");
    this.usage = this.db.prepare(
      "SELECT COUNT(*) AS count, COALESCE(SUM(LENGTH(CAST(key AS BLOB)) + LENGTH(CAST(value AS BLOB))), 0) AS size FROM kv",
    );
  }

  // The revision is in the database file, so it goes on after a restart.
  get rev() {
    return this.db.prepare("PRAGMA user_version").get().user_version;
  }

  read() {
    return {
      state: Object.fromEntries(
        this.all.all().map(({ key, value }) => [key, JSON.parse(value)]),
      ),
      rev: this.rev,
    };
  }

  patch({ set, del }, caller) {
    const rev = this.rev + 1;
    this.db.exec("BEGIN IMMEDIATE");
    try {
      for (const key of del) this.remove.run(key);
      for (const [key, value] of Object.entries(set))
        this.set.run(key, JSON.stringify(value), Date.now(), caller.user);
      const usage = this.usage.get();
      if (usage.count > MAX_STATE_KEYS || usage.size > STATE_LIMIT)
        throw new HttpError(413, "state_too_large");
      this.db.exec(`PRAGMA user_version = ${rev}`);
      this.db.exec("COMMIT");
    } catch (error) {
      this.db.exec("ROLLBACK");
      throw error;
    }
    return rev;
  }

  close() {
    this.db.close();
  }
}

/** Throws when the entries [key, value] are over the limits of the state. */
function checkStateSize(entries) {
  let size = 0;
  for (const [key, value] of entries)
    size += Buffer.byteLength(key) + Buffer.byteLength(JSON.stringify(value));
  if (entries.length > MAX_STATE_KEYS || size > STATE_LIMIT)
    throw new HttpError(413, "state_too_large");
}

/**
 * The state in memory, with its durable copy behind the state proxy. A change
 * is in memory only after the proxy has it.
 */
class RemoteState {
  /** `refreshed` runs when the memory took a newer state from the proxy. */
  constructor({
    url,
    token,
    timeoutMs,
    startupBudgetMs = STATE_STARTUP_BUDGET_MS,
    startupAttemptMs = STATE_STARTUP_ATTEMPT_MS,
    dataDir,
    refreshed,
  }) {
    Object.assign(this, {
      url,
      token,
      timeoutMs,
      startupBudgetMs,
      startupAttemptMs,
      dataDir,
      refreshed,
    });
    this.rev = 0;
    this.data = {};
    this.lock = makeLock();
    this.stop = new AbortController();
  }

  async send(method, body, timeoutMs = this.timeoutMs) {
    const token = this.token();
    let status;
    let answer;
    try {
      const response = await fetch(this.url, {
        method,
        headers: {
          ...(token && { authorization: `Bearer ${token}` }),
          ...(body && { "content-type": "application/json" }),
        },
        body: body && JSON.stringify(body),
        // A redirect would send the token to another host.
        redirect: "error",
        signal: AbortSignal.any([
          AbortSignal.timeout(Math.max(1, timeoutMs)),
          this.stop.signal,
        ]),
      });
      status = response.status;
      answer = JSON.parse(await boundedText(response, STATE_ANSWER_LIMIT));
    } catch (error) {
      // The message of a JSON error can quote the state.
      return this.fail(method, status ?? error.cause?.code ?? error.name);
    }
    return { status, answer };
  }

  fail(method, reason) {
    console.error(`live-app: state ${method} failed (${reason})`);
    throw new HttpError(503, "state_unavailable");
  }

  /** Reads the stored state, or null when the proxy has none. */
  async load(timeoutMs = this.timeoutMs) {
    const { status, answer } = await this.send("GET", undefined, timeoutMs);
    // Only the answer of the proxy means "no state", not each 404.
    if (status === 404 && answer?.error === "not_found") return null;
    if (
      status !== 200 ||
      !Number.isSafeInteger(answer?.rev) ||
      answer.rev < 1 ||
      !isRecord(answer.state)
    )
      return this.fail("GET", status);
    return { rev: answer.rev, data: answer.state };
  }

  /** Stores a state, and returns false when the proxy has another revision. */
  async store(expectedRev, { rev, data }, timeoutMs = this.timeoutMs) {
    const { status, answer } = await this.send(
      "PUT",
      {
        expectedRev,
        rev,
        state: data,
      },
      timeoutMs,
    );
    if (status === 409) return false;
    if (status === 413) throw new HttpError(413, "state_too_large");
    if (status !== 200 || answer?.rev !== rev) this.fail("PUT", status);
    return true;
  }

  /** Reads the state.db that an app had before it used the proxy. */
  readLocal() {
    if (!existsSync(path.join(this.dataDir, "state.db"))) return null;
    const local = new State(this.dataDir);
    try {
      const { state, rev } = local.read();
      return rev > 0 ? { rev, data: state } : null;
    } finally {
      local.close();
    }
  }

  async hydrate(deadline) {
    const budget = () =>
      Math.min(this.startupAttemptMs, Math.max(1, deadline - Date.now()));
    const stored = await this.load(budget());
    if (stored) return stored;
    const local = this.readLocal();
    if (!local) return { rev: 0, data: {} };
    if (!(await this.store(0, local, budget()))) this.fail("PUT", 409);
    return local;
  }

  /** Fills the memory. Without the stored state, the app does not start. */
  async start() {
    const deadline = Date.now() + this.startupBudgetMs;
    for (const delay of [...STATE_RETRY_MS, null]) {
      try {
        Object.assign(this, await this.hydrate(deadline));
        return;
      } catch (error) {
        const remaining = deadline - Date.now();
        if (error.status !== 503 || delay === null || remaining <= 0)
          throw error;
        await new Promise((done) =>
          setTimeout(done, Math.min(delay, remaining)),
        );
      }
    }
  }

  read() {
    return { state: this.data, rev: this.rev };
  }

  patch({ set, del }) {
    return this.lock(async () => {
      const next = new Map(Object.entries(this.data));
      for (const key of del) next.delete(key);
      for (const [key, value] of Object.entries(set)) next.set(key, value);
      const entries = [...next].sort(([a], [b]) => (a < b ? -1 : 1));
      checkStateSize(entries);
      // fromEntries makes an own property of each key, "__proto__" too.
      const changed = { rev: this.rev + 1, data: Object.fromEntries(entries) };
      if (!(await this.store(this.rev, changed))) {
        const stored = await this.load();
        // An object that went away is no newer state, so the memory stays.
        if (!stored) return this.fail("GET", "no state after a conflict");
        Object.assign(this, stored);
        this.refreshed();
        throw new HttpError(409, "state_conflict");
      }
      Object.assign(this, changed);
      return this.rev;
    });
  }

  /** Ends open calls. The proxy still completes a write that it has. */
  close() {
    this.stop.abort();
    return this.lock(() => {});
  }
}

const isRecord = (value) =>
  typeof value === "object" && value !== null && !Array.isArray(value);

function checkPatch(body, caller) {
  const { set = {}, del = [] } = body;
  if (!isRecord(set) || !Array.isArray(del))
    throw new HttpError(400, "invalid_patch");
  const keys = [...Object.keys(set), ...del];
  if (!keys.length) throw new HttpError(400, "empty_patch");
  if (keys.length > MAX_PATCH_OPS)
    throw new HttpError(400, "too_many_patch_ops");
  if (!keys.every(validKey)) throw new HttpError(400, "invalid_key");
  const refused = keys.find((key) => !mayWrite(caller, key));
  if (refused) throw new HttpError(403, "key_not_allowed", { key: refused });
  return { set, del };
}

// ---------- Requests ----------

async function readJson(req, limit) {
  const contentType = String(req.headers["content-type"] ?? "").trim();
  if (!/^application\/json(?:\s*;|$)/i.test(contentType))
    throw new HttpError(415, "unsupported_media_type");
  const chunks = [];
  let size = 0;
  for await (const chunk of req.iterator({ destroyOnReturn: false })) {
    size += chunk.length;
    if (size > limit) throw new HttpError(413, "body_too_large");
    chunks.push(chunk);
  }
  let body;
  try {
    body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
  } catch {
    throw new HttpError(400, "invalid_json");
  }
  if (!isRecord(body)) throw new HttpError(400, "invalid_json");
  return body;
}

/** Reads a token at each call, because a projected token file changes. */
function readToken(file, value, code) {
  let token = value ?? "";
  if (file) {
    try {
      token = readFileSync(file, "utf8");
    } catch {
      throw new HttpError(503, code);
    }
  }
  token = token.trim();
  if ((file && !token) || /\s/.test(token)) throw new HttpError(503, code);
  return token;
}

async function boundedText(response, limit) {
  const decoder = new TextDecoder();
  let text = "";
  let size = 0;
  for await (const chunk of response.body ?? []) {
    size += chunk.length;
    if (size > limit) throw new Error("answer too large");
    text += decoder.decode(chunk, { stream: true });
  }
  return text;
}

/** Posts JSON to a configured upstream and returns its bounded JSON answer. */
async function postJson(name, url, headers, body, timeoutMs) {
  let response;
  let text = "";
  try {
    response = await fetch(url, {
      method: "POST",
      headers: { "content-type": "application/json", ...headers },
      body: JSON.stringify(body),
      // A redirect would send the token to another host.
      redirect: "error",
      signal: AbortSignal.timeout(timeoutMs),
    });
    text = await boundedText(response, UPSTREAM_LIMIT);
  } catch (error) {
    const late = error.name === "TimeoutError";
    throw new HttpError(
      late ? 504 : 502,
      `${name}_${late ? "timeout" : "unreachable"}`,
    );
  }
  let answer = null;
  try {
    answer = JSON.parse(text);
  } catch {
    // The checks below refuse an answer that is not JSON.
  }
  if (!response.ok || !isRecord(answer) || answer.error) {
    const upstreamCode = answer?.error?.type ?? answer?.error?.code ?? "";
    console.error(
      `live-app: upstream ${name} failed (status=${response.status}${upstreamCode ? ` code=${String(upstreamCode).slice(0, 64)}` : ""})`,
    );
    throw new HttpError(response.status === 429 ? 429 : 502, `${name}_error`, {
      status: response.status,
    });
  }
  return answer;
}

function llmMessages({ prompt, messages = [] }) {
  if (
    !Array.isArray(messages) ||
    !messages.every(
      (message) =>
        isRecord(message) &&
        ["user", "assistant"].includes(message.role) &&
        (typeof message.content === "string" || Array.isArray(message.content)),
    ) ||
    (prompt !== undefined && typeof prompt !== "string")
  )
    throw new HttpError(400, "invalid_messages");
  const all = prompt?.trim()
    ? [...messages, { role: "user", content: prompt }]
    : messages;
  if (!all.length) throw new HttpError(400, "prompt_required");
  return all;
}

// ---------- Server ----------

const here = path.dirname(fileURLToPath(import.meta.url));

/** Finds a folder of this package beside the source or in the runfiles. */
function findFolder(relative, file, given) {
  const runfiles = process.env.JS_BINARY__RUNFILES || process.env.RUNFILES_DIR;
  const folders = given
    ? [given]
    : [
        path.resolve(here, relative),
        ...(runfiles
          ? [path.resolve(runfiles, "_main/projects/live-app", relative)]
          : []),
      ];
  const found = folders.find((folder) => existsSync(path.join(folder, file)));
  if (!found) throw new Error(`live-app: no ${file} in ${folders.join(", ")}`);
  return found;
}

function copyMissing(from, to) {
  mkdirSync(to, { recursive: true });
  for (const name of readdirSync(from)) {
    const source = path.join(from, name);
    const target = path.join(to, name);
    if (statSync(source).isDirectory()) copyMissing(source, target);
    else if (!existsSync(target)) writeFileSync(target, readFileSync(source));
  }
}

function foldersOf(root) {
  const rootStat = lstatSync(root, { throwIfNoEntry: false });
  if (!rootStat || rootStat.isSymbolicLink() || !rootStat.isDirectory())
    return [];
  const folders = [root];
  const stack = [root];
  while (stack.length) {
    const dir = stack.pop();
    let entries;
    try {
      entries = readdirSync(dir, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const entry of entries) {
      if (entry.isSymbolicLink() || !entry.isDirectory()) continue;
      const child = path.join(dir, entry.name);
      folders.push(child);
      stack.push(child);
    }
  }
  return folders.sort();
}

function fingerprint(root) {
  const hash = createHash("sha256");
  for (const folder of foldersOf(root)) {
    let names;
    try {
      names = readdirSync(folder).sort();
    } catch {
      continue;
    }
    for (const name of names) {
      if (isTemporary(name)) continue;
      const file = path.join(folder, name);
      const stat = lstatSync(file, { throwIfNoEntry: false });
      if (!stat || stat.isSymbolicLink() || !stat.isFile()) continue;
      try {
        hash.update(`${file}\0`).update(readFileSync(file));
      } catch {
        // File vanished or changed mid-hash; next watch event recomputes.
      }
    }
  }
  return hash.digest("hex").slice(0, 16);
}

/**
 * Watches each folder of public/. On Linux the recursive mode of fs.watch
 * follows inodes of files, and an editor replaces a file by a rename.
 */
function watchTree(appDir, publicDir, changed) {
  const watchers = new Map();
  const add = (folder, listener) => {
    try {
      const watcher = watch(folder, { persistent: false }, listener);
      watcher.on("error", () => {
        watcher.close();
        watchers.delete(folder);
      });
      watchers.set(folder, watcher);
    } catch {
      // The folder went away. An event of its parent brings the next scan.
    }
  };
  const scan = () => {
    const folders = new Set(foldersOf(publicDir));
    for (const [folder, watcher] of watchers)
      if (folder !== appDir && !folders.has(folder)) {
        watcher.close();
        watchers.delete(folder);
      }
    for (const folder of folders)
      if (!watchers.has(folder))
        add(folder, (_event, name) => {
          if (name && isTemporary(name)) return;
          scan();
          changed();
        });
  };
  add(appDir, (_event, name) => {
    if (name !== "public") return;
    // The folder can be a new one with the old name.
    for (const [folder, watcher] of watchers)
      if (folder !== appDir) {
        watcher.close();
        watchers.delete(folder);
      }
    scan();
    changed();
  });
  scan();
  return () => {
    for (const watcher of watchers.values()) watcher.close();
    watchers.clear();
  };
}

/**
 * Starts the parts of a live app and returns { server, close }. The caller
 * calls `server.listen`.
 */
export async function createLiveAppServer({
  appDir,
  dataDir = path.join(appDir, "data"),
  kitDir,
  publicHost,
  requireMeshHeaders = true,
  devUser,
  adminGroups = DEFAULT_ADMIN_GROUPS,
  allowAllAdmin = false,
  llmUrl,
  llmModels = DEFAULT_MODELS,
  llmDefaultModel = llmModels[0],
  llmTokenFile,
  llmToken,
  llmAuthHeader = "authorization",
  allowMemberLlm = false,
  meshUrl,
  meshTokenFile,
  meshToken,
  stateUrl,
  stateTokenFile,
  stateToken,
  stateTimeoutMs = STATE_TIMEOUT_MS,
  stateStartupBudgetMs = STATE_STARTUP_BUDGET_MS,
  stateStartupAttemptMs = STATE_STARTUP_ATTEMPT_MS,
  egressAuthPlaceholder = false,
}) {
  appDir = path.resolve(appDir);
  dataDir = path.resolve(dataDir);
  const publicDir = path.join(appDir, "public");
  if (dataDir === publicDir || inside(publicDir, dataDir))
    throw new Error("live-app: the data folder must stand outside public/");
  if (!["authorization", "x-api-key"].includes(llmAuthHeader))
    throw new Error(`live-app: unknown LLM auth header ${llmAuthHeader}`);
  if (!llmModels.includes(llmDefaultModel))
    throw new Error(`live-app: ${llmDefaultModel} is not an allowed model`);

  const kitFolder = findFolder(
    "../shared/design-system/kit",
    "kit.css",
    kitDir,
  );
  const assets = new Map(
    [
      ["/_kit/kit.css", ".css", readFileSync(path.join(kitFolder, "kit.css"))],
      ["/_kit/kit.js", ".js", readFileSync(path.join(kitFolder, "kit.js"))],
      ["/_runtime/live-app.js", ".js", Buffer.from(RUNTIME_SOURCE)],
    ].map(([url, extension, body]) => {
      const digest = createHash("sha256").update(body).digest("hex");
      return [url, { type: TYPES[extension], body, etag: `"${digest}"` }];
    }),
  );

  // The kit names its fonts beside kit.css, and the artifact host has the files.
  const fonts = new Set(
    [
      ...assets
        .get("/_kit/kit.css")
        .body.toString()
        .matchAll(/url\("([\w.-]+\.woff2)"\)/g),
    ].map(([, name]) => name),
  );

  if (!existsSync(path.join(appDir, MAIN_PAGE)))
    copyMissing(findFolder("starter/public", "index.html"), publicDir);
  const versions = new Versions(appDir);
  await versions.start();
  const state = stateUrl
    ? new RemoteState({
        url: stateUrl,
        token: () =>
          readToken(stateTokenFile, stateToken, "state_token_unavailable") ||
          (egressAuthPlaceholder ? "actor-jwt" : ""),
        timeoutMs: stateTimeoutMs,
        startupBudgetMs: stateStartupBudgetMs,
        startupAttemptMs: stateStartupAttemptMs,
        dataDir,
        // A page reads the full state again on "hello".
        refreshed: () => broadcast("hello", { build, rev: state.rev }),
      })
    : new State(dataDir);
  await state.start?.();
  let build = fingerprint(publicDir);

  // ---------- Events ----------

  const streams = new Map();
  const dropSlowStreams = () => {
    let total = 0;
    for (const res of [...streams.keys()]) {
      if (res.destroyed || res.writableEnded) {
        streams.delete(res);
        continue;
      }
      if (res.writableLength > STREAM_BUFFER_LIMIT) {
        streams.delete(res);
        res.destroy();
        continue;
      }
      total += res.writableLength;
    }
    if (total > GLOBAL_STREAM_BUFFER_LIMIT) {
      const ranked = [...streams.keys()].sort(
        (a, b) => b.writableLength - a.writableLength,
      );
      for (const res of ranked) {
        if (total <= GLOBAL_STREAM_BUFFER_LIMIT) break;
        total -= res.writableLength;
        streams.delete(res);
        res.destroy();
      }
    }
  };
  const send = (res, event, data) => {
    if (res.destroyed || res.writableEnded) return;
    res.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
    dropSlowStreams();
  };
  const broadcast = (event, data) => {
    for (const res of [...streams.keys()]) send(res, event, data);
  };
  const sendPresence = () => {
    const users = [...streams.values()];
    broadcast("presence", { count: users.length, users });
  };

  // A write by the server and its file events make one reload.
  let reloadTimer;
  const scheduleReload = () => {
    clearTimeout(reloadTimer);
    reloadTimer = setTimeout(() => {
      try {
        build = fingerprint(publicDir);
      } catch {
        build = randomUUID();
      }
      broadcast("reload", { build });
    }, RELOAD_DEBOUNCE_MS);
  };
  const stopWatching = watchTree(appDir, publicDir, scheduleReload);
  const heartbeat = setInterval(() => {
    for (const res of [...streams.keys()]) {
      if (res.destroyed || res.writableEnded) {
        streams.delete(res);
        continue;
      }
      res.write(": ping\n\n");
    }
    dropSlowStreams();
  }, HEARTBEAT_MS);
  heartbeat.unref();

  function openStream(res, caller) {
    if (streams.size >= MAX_STREAMS)
      throw new HttpError(503, "too_many_streams");
    let userStreams = 0;
    for (const meta of streams.values())
      if (meta.user === caller.user) userStreams += 1;
    if (userStreams >= MAX_STREAMS_PER_USER)
      throw new HttpError(429, "too_many_user_streams");
    res.writeHead(200, {
      ...SECURITY_HEADERS,
      "content-type": "text/event-stream; charset=utf-8",
      "cache-control": "no-store",
      "x-accel-buffering": "no",
    });
    res.write("retry: 1000\n\n");
    send(res, "hello", { build, rev: state.rev });
    streams.set(res, {
      user: caller.user,
      groups: caller.groups,
      since: new Date().toISOString(),
    });
    res.on("error", () => {});
    res.on("close", () => {
      if (streams.delete(res)) sendPresence();
    });
    sendPresence();
  }

  // ---------- Caller ----------

  const relaxed = !requireMeshHeaders || Boolean(devUser);

  function callerOf(req) {
    const user =
      req.headers["x-mesh-user"] ||
      (relaxed ? devUser || "anonymous" : undefined);
    // A colon would let one user name the keys of another.
    if (!user || !/^[\w.@+-]{1,200}$/.test(user))
      throw new HttpError(401, "mesh_user_required");
    const groups = (req.headers["x-mesh-groups"] ?? "")
      .split(",")
      .map((group) => group.trim())
      .filter(Boolean);
    return {
      user,
      groups,
      isAdmin:
        allowAllAdmin || groups.some((group) => adminGroups.includes(group)),
      routeId: req.headers["x-mesh-route-id"] ?? null,
      chargeHandle: req.headers["x-mesh-charge-handle"],
      traceparent: req.headers.traceparent,
    };
  }

  const requireAdmin = (caller) => {
    if (!caller.isAdmin) throw new HttpError(403, "admin_only");
  };

  const present = (headers) =>
    Object.fromEntries(Object.entries(headers).filter(([, value]) => value));

  // ---------- Upstreams ----------

  async function askModel(caller, body, timeoutMs) {
    if (!llmUrl) throw new HttpError(503, "llm_not_configured");
    const { system, model = llmDefaultModel, max_tokens = 1024 } = body;
    if (!llmModels.includes(model))
      throw new HttpError(400, "model_not_allowed", { models: llmModels });
    if (!Number.isInteger(max_tokens) || max_tokens < 1 || max_tokens > 32_000)
      throw new HttpError(400, "invalid_max_tokens");
    if (system !== undefined && typeof system !== "string")
      throw new HttpError(400, "invalid_system");
    const messages = llmMessages(body);
    const token =
      readToken(llmTokenFile, llmToken, "llm_token_unavailable") ||
      (egressAuthPlaceholder ? "actor-jwt" : "");
    const raw = await postJson(
      "llm",
      llmUrl,
      present({
        "anthropic-version": "2023-06-01",
        "x-mesh-charge-handle": caller.chargeHandle,
        "x-mesh-user": caller.user,
        "x-mesh-route-id": caller.routeId,
        traceparent: caller.traceparent,
        [llmAuthHeader]:
          token && llmAuthHeader === "authorization"
            ? `Bearer ${token}`
            : token,
      }),
      { model, max_tokens, ...(system ? { system } : {}), messages },
      timeoutMs,
    );
    const text = (Array.isArray(raw.content) ? raw.content : [])
      .filter((part) => part?.type === "text")
      .map((part) => part.text)
      .join("");
    return { ok: true, model, text, raw };
  }

  async function callMesh(caller, { tool, args = {} }) {
    if (!MESH_TOOLS.includes(tool))
      throw new HttpError(403, "tool_not_allowed", { tools: MESH_TOOLS });
    if (!meshUrl) throw new HttpError(503, "mesh_not_configured");
    if (!isRecord(args)) throw new HttpError(400, "invalid_args");
    const token =
      readToken(meshTokenFile, meshToken, "mesh_token_unavailable") ||
      (egressAuthPlaceholder ? "actor-jwt" : "");
    const wait = Number.isInteger(args.timeout_s) ? args.timeout_s : 60;
    const { result } = await postJson(
      "mesh",
      meshUrl,
      present({
        accept: "application/json",
        "x-mesh-authorization": token && `Bearer ${token}`,
        "x-mesh-user": caller.user,
        traceparent: caller.traceparent,
      }),
      {
        jsonrpc: "2.0",
        id: randomUUID(),
        method: "tools/call",
        params: { name: tool, arguments: args },
      },
      Math.min(Math.max(wait, 1) + 5, 300) * 1000,
    );
    if (!isRecord(result) || result.isError) {
      console.error(`live-app: mesh tool ${tool} returned an error`);
      throw new HttpError(502, "mesh_error");
    }
    return { ok: true, result: result.structuredContent ?? result };
  }

  // ---------- Mutations ----------

  async function applyFiles(caller, files, summary, expected) {
    const errors = Object.entries(files).flatMap(([name, text]) =>
      preflightFile(name, text),
    );
    if (errors.length) throw new HttpError(422, "preflight_failed", { errors });
    const line = sanitizeSummary(summary);
    const sha = await versions.write(
      files,
      `mutate: ${line}`,
      caller.user,
      expected,
    );
    scheduleReload();
    return { ok: true, sha, shortSha: sha.slice(0, 7), summary: line };
  }

  async function mutate(caller, body) {
    if (body.files !== undefined) {
      const { files } = body;
      const names = isRecord(files) ? Object.keys(files) : [];
      if (!names.length || names.length > 50)
        throw new HttpError(400, "invalid_files");
      const wrong = names.find(
        (name) => !isWritablePath(name) || typeof files[name] !== "string",
      );
      if (wrong !== undefined)
        throw new HttpError(400, "invalid_path", { file: wrong });
      return applyFiles(caller, files, body.summary);
    }

    const { prompt, file = MAIN_PAGE, model } = body;
    if (typeof prompt !== "string" || !prompt.trim())
      throw new HttpError(400, "prompt_required");
    if (Buffer.byteLength(prompt) > LLM_BODY)
      throw new HttpError(413, "body_too_large");
    if (
      typeof file !== "string" ||
      !isWritablePath(file) ||
      !file.endsWith(".html")
    )
      throw new HttpError(400, "invalid_path", { file });
    const current = await versions.readRegularFile(file, HTML_LIMIT);
    const answer = await askModel(
      caller,
      {
        model,
        max_tokens: 32_000,
        system: MUTATE_SYSTEM,
        prompt: `The file ${file} now:\n\n${current || "(no file yet)"}\n\nThe request:\n\n${prompt}`,
      },
      300_000,
    );
    if (answer.raw.stop_reason === "max_tokens")
      throw new HttpError(422, "preflight_failed", {
        errors: ["The model answer was cut at its token limit."],
      });
    const html = extractHtml(answer.text);
    if (!html)
      throw new HttpError(422, "preflight_failed", {
        errors: ["The model answer has no HTML page."],
      });
    return applyFiles(caller, { [file]: html }, body.summary ?? prompt, {
      name: file,
      text: current,
    });
  }

  async function rollback(caller, { sha }) {
    if (typeof sha !== "string" || !/^[0-9a-f]{7,40}$/.test(sha))
      throw new HttpError(400, "invalid_sha");
    const result = await versions.rollback(sha, caller.user);
    scheduleReload();
    return { ok: true, ...result };
  }

  // ---------- Routes ----------

  const reply = (res, status, type, body, headers = {}) => {
    res.writeHead(status, {
      ...SECURITY_HEADERS,
      "cache-control": "no-store",
      "content-type": type,
      "content-length": Buffer.byteLength(body),
      ...headers,
    });
    res.end(body);
  };
  const replyJson = (res, status, body) =>
    reply(res, status, TYPES[".json"], `${JSON.stringify(body)}\n`);

  async function serveFile(res, urlPath) {
    const decoded = decodeURIComponent(urlPath);
    const relative = decoded.endsWith("/") ? `${decoded}index.html` : decoded;
    const type = TYPES[path.posix.extname(relative).toLowerCase()];
    const hidden = relative.split("/").some((part) => isTemporary(part));
    let body;
    if (type && !hidden && !relative.startsWith("/_")) {
      try {
        const root = await realpath(publicDir);
        // The real path refuses a link that leaves public/.
        const file = await realpath(path.join(root, relative));
        if (inside(root, file)) body = await readFile(file);
      } catch {
        // No file: the answer below is 404.
      }
    }
    if (body) {
      if (type === TYPES[".html"]) body = injectRuntime(body.toString("utf8"));
      reply(res, 200, type, body);
    } else if (decoded === "/") {
      const page = `<!doctype html><html lang="en"><body><p>This app has no page. An admin can <a href="/_versions">restore a version</a>.</p></body></html>\n`;
      reply(res, 404, TYPES[".html"], injectRuntime(page));
    } else {
      throw new HttpError(404, "not_found");
    }
  }

  const api = {
    "GET /_api/me": (_req, caller) => ({
      user: caller.user,
      groups: caller.groups,
      isAdmin: caller.isAdmin,
      routeId: caller.routeId,
      hasChargeHandle: Boolean(caller.chargeHandle),
    }),
    "GET /_api/state": () => state.read(),
    "PATCH /_api/state": async (req, caller) => {
      const change = checkPatch(await readJson(req, STATE_BODY), caller);
      const rev = await state.patch(change, caller);
      broadcast("state", { rev, by: caller.user, ...change });
      return { ok: true, rev };
    },
    "POST /_api/llm": async (req, caller) => {
      if (!allowMemberLlm) requireAdmin(caller);
      return askModel(caller, await readJson(req, LLM_BODY), 120_000);
    },
    "POST /_api/mesh": async (req, caller) => {
      requireAdmin(caller);
      return callMesh(caller, await readJson(req, LLM_BODY));
    },
    "POST /_api/mutate": async (req, caller) => {
      requireAdmin(caller);
      return mutate(caller, await readJson(req, MUTATE_BODY));
    },
    "GET /_api/versions": async (_req, caller) => {
      requireAdmin(caller);
      return { versions: await versions.list() };
    },
    "POST /_api/rollback": async (req, caller) => {
      requireAdmin(caller);
      return rollback(caller, await readJson(req, LLM_BODY));
    },
  };

  function checkOrigin(req) {
    const fetchSite = String(req.headers["sec-fetch-site"] ?? "")
      .trim()
      .toLowerCase();
    if (fetchSite && fetchSite !== "same-origin" && fetchSite !== "none")
      throw new HttpError(403, "origin_not_allowed");
    const { origin, host } = req.headers;
    if (origin === undefined) {
      // Browser fetches carry Sec-Fetch-Mode; require Origin on those writes.
      if (req.headers["sec-fetch-mode"])
        throw new HttpError(403, "origin_not_allowed");
      return;
    }
    let parsed;
    try {
      parsed = new URL(origin);
    } catch {
      // "null" is the origin of a sandboxed frame.
    }
    const validScheme =
      parsed?.protocol === "https:" ||
      (parsed?.protocol === "http:" && !publicHost);
    if (!parsed || !validScheme || parsed.host !== (host ?? "").toLowerCase())
      throw new HttpError(403, "origin_not_allowed");
  }

  async function handle(req, res) {
    const url = req.url ?? "/";
    if (!isCanonicalPath(url)) throw new HttpError(400, "bad_request");
    const urlPath = url.split("?")[0];
    if (urlPath === "/healthz") return reply(res, 200, TYPES[".txt"], "ok\n");
    if (urlPath === "/readyz") return reply(res, 200, TYPES[".txt"], "ready\n");
    if (
      publicHost &&
      (req.headers.host ?? "").toLowerCase() !== publicHost.toLowerCase()
    )
      throw new HttpError(421, "misdirected_request");

    const caller = callerOf(req);
    // A service worker of a page could answer for /_versions in the browser.
    if (req.headers["service-worker"])
      throw new HttpError(403, "service_worker_not_allowed");
    const reads = req.method === "GET" || req.method === "HEAD";
    if (!reads) checkOrigin(req);

    if (urlPath.startsWith("/_api/")) {
      const method = req.method === "HEAD" ? "GET" : req.method;
      const route = api[`${method} ${urlPath}`];
      if (route) return replyJson(res, 200, await route(req, caller));
      const known = Object.keys(api).some((key) => key.endsWith(` ${urlPath}`));
      throw known
        ? new HttpError(405, "method_not_allowed")
        : new HttpError(404, "not_found");
    }
    if (!reads) throw new HttpError(405, "method_not_allowed");
    if (urlPath === "/_events") {
      if (req.method === "HEAD") throw new HttpError(405, "method_not_allowed");
      return openStream(res, caller);
    }
    if (urlPath === "/_versions") {
      requireAdmin(caller);
      const page = versionsPage(await versions.list());
      return reply(res, 200, TYPES[".html"], page);
    }
    const asset = assets.get(urlPath);
    if (asset) {
      const headers = { "cache-control": "no-cache", etag: asset.etag };
      if (req.headers["if-none-match"] === asset.etag) {
        res.writeHead(304, { ...SECURITY_HEADERS, ...headers });
        return res.end();
      }
      return reply(res, 200, asset.type, asset.body, headers);
    }
    const font = urlPath.match(/^\/_kit\/([^/]+)$/)?.[1];
    if (fonts.has(font)) {
      res.writeHead(302, { ...SECURITY_HEADERS, location: `${LIBS}${font}` });
      return res.end();
    }
    return serveFile(res, urlPath);
  }

  const server = http.createServer((req, res) => {
    handle(req, res).catch((error) => {
      const known = error instanceof HttpError;
      if (!known) console.error(`live-app: ${req.method} failed:`, error);
      if (res.headersSent) return res.destroy();
      const status = known ? error.status : 500;
      const body = known ? error.body : { ok: false, error: "internal_error" };
      // The rest of a refused body stays unread, so the connection ends.
      if (!req.complete) res.setHeader("connection", "close");
      if ((req.url ?? "").startsWith("/_api/")) replyJson(res, status, body);
      else reply(res, status, TYPES[".txt"], `${status} ${body.error}\n`);
    });
  });

  let closing;
  const close = () => {
    closing ??= (async () => {
      stopWatching();
      clearTimeout(reloadTimer);
      clearInterval(heartbeat);
      const listening = server.listening;
      const closed = new Promise((done) => server.close(done));
      for (const res of streams.keys()) res.end();
      server.closeIdleConnections();
      // A request that hangs must not hold the stop of the sandbox.
      const force = setTimeout(() => server.closeAllConnections(), 2000);
      if (listening) await closed;
      clearTimeout(force);
      await versions.lock(() => {});
      clearTimeout(reloadTimer);
      await state.close();
    })();
    return closing;
  };

  return { server, close };
}

// ---------- Command ----------

const list = (value) =>
  value
    ?.split(",")
    .map((item) => item.trim())
    .filter(Boolean);

/** Reads the LIVE_APP_* variables. README.md has the table. */
export function optionsFromEnvironment(env) {
  const options = {
    appDir: env.LIVE_APP_DIR || "live-app-data/app",
    dataDir: env.LIVE_APP_DATA_DIR || "live-app-data/state",
    kitDir: env.LIVE_APP_KIT_DIR,
    publicHost: env.LIVE_APP_PUBLIC_HOST,
    requireMeshHeaders: env.LIVE_APP_REQUIRE_MESH_HEADERS !== "false",
    devUser: env.LIVE_APP_DEV_USER,
    adminGroups: list(env.LIVE_APP_ADMIN_GROUPS),
    allowAllAdmin: env.LIVE_APP_ALLOW_ALL_ADMIN === "true",
    llmUrl: env.LIVE_APP_LLM_URL,
    llmModels: list(env.LIVE_APP_LLM_MODELS),
    llmDefaultModel: env.LIVE_APP_LLM_DEFAULT_MODEL,
    llmTokenFile: env.LIVE_APP_LLM_TOKEN_FILE,
    llmToken: env.LIVE_APP_LLM_TOKEN,
    llmAuthHeader: env.LIVE_APP_LLM_AUTH_HEADER?.toLowerCase(),
    allowMemberLlm: env.LIVE_APP_ALLOW_MEMBER_LLM === "true",
    meshUrl: env.LIVE_APP_MESH_URL,
    meshTokenFile: env.LIVE_APP_MESH_TOKEN_FILE,
    meshToken: env.LIVE_APP_MESH_TOKEN,
    stateUrl: env.LIVE_APP_STATE_URL,
    stateTokenFile: env.LIVE_APP_STATE_TOKEN_FILE,
    stateToken: env.LIVE_APP_STATE_TOKEN,
    egressAuthPlaceholder: env.LIVE_APP_EGRESS_AUTH_PLACEHOLDER === "true",
  };
  // An empty variable means the default.
  return Object.fromEntries(
    Object.entries(options).filter(
      ([, value]) => value !== undefined && value !== "" && value?.length !== 0,
    ),
  );
}

async function main() {
  const options = optionsFromEnvironment(process.env);
  const open = !options.requireMeshHeaders || Boolean(options.devUser);
  const port = Number(process.env.LIVE_APP_PORT || process.env.PORT || 8080);
  // Without the header check, only this machine may connect by default.
  const host = process.env.LIVE_APP_HOST || (open ? "127.0.0.1" : "0.0.0.0");
  const { server, close } = await createLiveAppServer(options);
  for (const signal of ["SIGTERM", "SIGINT"])
    process.once(signal, () => close().then(() => process.exit(0)));
  server.listen(port, host, () =>
    console.log(`live-app listens on ${host}:${server.address().port}`),
  );
}

if (import.meta.main) {
  main().catch((error) => {
    console.error(error);
    process.exit(1);
  });
}
