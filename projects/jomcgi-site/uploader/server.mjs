import { createServer } from "node:http";
import { mkdtemp, mkdir, writeFile, copyFile, rm } from "node:fs/promises";
import { dirname, join } from "node:path";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { accessDenied, staticPath, trustedHead } from "./policy.mjs";

const env = process.env;
const run = promisify(execFile);
const marker = "<!-- jomcgi-site-fixture-preview -->";
const limit = 96 * 1024 * 1024;
async function github(path, method = "GET", body) {
  const res = await fetch(
    "https://api.github.com/repos/jomcgi-org/homelab/" + path,
    {
      method,
      redirect: "error",
      signal: AbortSignal.timeout(20000),
      headers: {
        authorization: "Bearer " + env.GITHUB_TOKEN,
        "content-type": "application/json",
      },
      body: body && JSON.stringify({ body }),
    },
  );
  if (!res.ok) throw Error("GitHub " + res.status);
  return res.json();
}

async function publish(req, pr, sha) {
  async function verify() {
    if (!trustedHead(await github("pulls/" + pr), sha))
      throw Error("untrusted head");
  }
  await verify();
  const chunks = [];
  let size = 0;
  for await (const chunk of req) {
    size += chunk.length;
    if (size > limit) throw Error("bundle too large");
    chunks.push(chunk);
  }
  const files = JSON.parse(Buffer.concat(chunks));
  if (!Array.isArray(files) || files.length > 12000)
    throw Error("invalid bundle");
  const cwd = await mkdtemp("/tmp/preview-");
  try {
    const dist = join(cwd, "web/dist");
    for (const [path, data] of files) {
      if (!staticPath(path) || typeof data !== "string")
        throw Error("invalid asset");
      const dest = join(dist, path);
      await mkdir(dirname(dest), { recursive: true });
      await writeFile(dest, Buffer.from(data, "base64"), { flag: "wx" });
    }
    for (const required of ["index.html", "data/factory/manifest.json"]) {
      if (!files.some(([path]) => path === required))
        throw Error("missing fixture site");
    }
    for (const name of ["_headers", "_redirects"])
      await copyFile("/app/site/web/dist/" + name, join(dist, name));
    await copyFile("/app/site/wrangler.jsonc", join(cwd, "wrangler.jsonc"));
    await verify();
    await run(
      "/app/projects/jomcgi-site/wrangler/wrangler",
      ["versions", "upload", "--env", "dev", "--preview-alias", "pr-" + pr],
      { cwd, timeout: 180000 },
    );
    const url =
      "https://pr-" +
      pr +
      "-jomcgi-site-dev." +
      env.WORKERS_SUBDOMAIN +
      ".workers.dev/";
    const probe = (headers) =>
      fetch(url, {
        headers,
        redirect: "manual",
        signal: AbortSignal.timeout(15000),
      });
    if (!accessDenied(await probe({}), env.ACCESS_TEAM_HOST))
      throw Error("Access denial unconfirmed");
    const authenticated = await probe({
      "CF-Access-Client-Id": env.ACCESS_CLIENT_ID,
      "CF-Access-Client-Secret": env.ACCESS_CLIENT_SECRET,
    });
    if (
      authenticated.status !== 200 ||
      !Buffer.from(await authenticated.arrayBuffer()).equals(
        Buffer.from(files.find(([path]) => path === "index.html")[1], "base64"),
      )
    )
      throw Error("preview content unconfirmed");
    await verify();
    const body = marker + "\nFixture preview for `" + sha + "`: " + url;
    for (let page = 1; ; page++) {
      const comments = await github(
        "issues/" + pr + "/comments?per_page=100&page=" + page,
      );
      const own = comments.find(
        (c) => c.user.login === env.COMMENT_LOGIN && c.body.startsWith(marker),
      );
      if (own) return github("issues/comments/" + own.id, "PATCH", body);
      if (comments.length < 100)
        return github("issues/" + pr + "/comments", "POST", body);
    }
  } finally {
    await rm(cwd, { recursive: true, force: true });
  }
}

let busy = false;
createServer(async (req, res) => {
  const match = /^\/([1-9][0-9]{0,9})\/([0-9a-f]{40})$/.exec(req.url);
  if (!match || req.method !== "POST") return res.writeHead(404).end();
  if (busy) return res.writeHead(409).end();
  busy = true;
  try {
    await publish(req, match[1], match[2]);
    res.writeHead(204).end();
  } catch {
    res.writeHead(422).end("Upload or verification failed");
  } finally {
    busy = false;
  }
}).listen(8787, "127.0.0.1");
