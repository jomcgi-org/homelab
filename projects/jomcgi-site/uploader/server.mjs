import { createServer } from "node:http";
import { mkdtemp, mkdir, writeFile, copyFile, rm } from "node:fs/promises";
import { dirname, join } from "node:path";
import { execFile } from "node:child_process";
import { promisify } from "node:util";
import {
  accessDenied,
  staticPath,
  trustedHead,
  verifiedBundle,
} from "./policy.mjs";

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
  const files = verifiedBundle(
    Buffer.concat(chunks),
    pr,
    sha,
    req.headers["x-preview-signature"],
    env.PREVIEW_BUILD_PUBLIC_KEY,
  );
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
    const suffix =
      "-jomcgi-site-dev." + env.WORKERS_SUBDOMAIN + ".workers.dev/";
    const url = "https://pr-" + pr + suffix;
    const probe = (headers, target = url) =>
      fetch(target, {
        headers,
        redirect: "manual",
        signal: AbortSignal.timeout(15000),
      });
    async function uploadAndCheck(directory, expectedIndex) {
      const { stdout } = await run(
        "/app/projects/jomcgi-site/wrangler/wrangler",
        ["versions", "upload", "--env", "dev", "--preview-alias", "pr-" + pr],
        {
          cwd: directory,
          timeout: 180000,
          env: { ...process.env, NO_COLOR: "1" },
        },
      );
      const version = stdout.match(
        /Version ID:\s*([a-f0-9]{8})-[a-f0-9-]{27}/i,
      );
      if (!version) throw Error("missing Worker version");
      const generated = "https://" + version[1] + suffix;
      const lines = stdout.split(/\r?\n/).map((line) => line.trim());
      if (
        !lines.includes("Version Preview URL: " + generated) ||
        !lines.includes("Version Preview Alias URL: " + url)
      )
        throw Error("unexpected preview URLs");
      for (const target of [url, generated]) {
        if (!accessDenied(await probe({}, target), env.ACCESS_TEAM_HOST))
          throw Error("Access denial unconfirmed");
        const authenticated = await probe(
          {
            "CF-Access-Client-Id": env.ACCESS_CLIENT_ID,
            "CF-Access-Client-Secret": env.ACCESS_CLIENT_SECRET,
          },
          target,
        );
        if (
          authenticated.status !== 200 ||
          !Buffer.from(await authenticated.arrayBuffer()).equals(expectedIndex)
        )
          throw Error("preview content unconfirmed");
      }
    }
    const canary = join(cwd, "canary");
    await mkdir(join(canary, "web/dist"), { recursive: true });
    await writeFile(join(canary, "web/dist/index.html"), "Access probe");
    await copyFile(join(cwd, "wrangler.jsonc"), join(canary, "wrangler.jsonc"));
    try {
      await uploadAndCheck(canary, Buffer.from("Access probe"));
      await verify();
      await uploadAndCheck(
        cwd,
        Buffer.from(files.find(([path]) => path === "index.html")[1], "base64"),
      );
    } catch (error) {
      // A generated version outlives its alias. Withdraw both via the dev
      // subdomain setting, preserving ordinary workers.dev service.
      const endpoint =
        "https://api.cloudflare.com/client/v4/accounts/" +
        env.CLOUDFLARE_ACCOUNT_ID +
        "/workers/scripts/jomcgi-site-dev/subdomain";
      const headers = {
        authorization: "Bearer " + env.CLOUDFLARE_API_TOKEN,
        "content-type": "application/json",
      };
      try {
        const current = await fetch(endpoint, { headers });
        const state = await current.json();
        if (!current.ok || typeof state.result?.enabled !== "boolean")
          throw Error();
        const withdrawn = await fetch(endpoint, {
          method: "POST",
          headers,
          body: JSON.stringify({
            enabled: state.result.enabled,
            previews_enabled: false,
          }),
        });
        if (!withdrawn.ok || !(await withdrawn.json()).success) throw Error();
      } catch {
        console.error(
          "Withdrawal failed; disable dev Worker preview URLs immediately",
        );
      }
      throw error;
    }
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
