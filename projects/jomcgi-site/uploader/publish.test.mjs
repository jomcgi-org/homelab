// Exercise the publication path with a signed fixture and local API doubles.
import assert from "node:assert/strict";
import { createHash, generateKeyPairSync, sign } from "node:crypto";
import { mkdtemp, mkdir, writeFile, rm, readFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Readable } from "node:stream";
import { publish } from "./server.mjs";

const site = await mkdtemp(join(tmpdir(), "preview-test-"));
const sha = "a".repeat(40);
const repo = { full_name: "jomcgi-org/homelab" };
const { privateKey, publicKey } = generateKeyPairSync("ed25519");
Object.assign(process.env, {
  PREVIEW_BUILD_PUBLIC_KEY: publicKey.export({ format: "pem", type: "spki" }),
  WORKERS_SUBDOMAIN: "example",
  ACCESS_TEAM_HOST: "example.cloudflareaccess.com",
  COMMENT_LOGIN: "preview-bot",
});
const bytes = Buffer.from(
  JSON.stringify([
    ["index.html", "c2l0ZQ=="],
    ["data/factory/manifest.json", "e30="],
  ]),
);
const signature = sign(
  null,
  Buffer.from(
    "jomcgi-site-preview-v1 12 " +
      sha +
      " " +
      createHash("sha256").update(bytes).digest("hex"),
  ),
  privateKey,
).toString("base64");
const origin = "https://",
  suffix = "-jomcgi-site-dev.example.workers.dev/";
let current,
  comment,
  withdrawn = false,
  failProbe = false;
const aliases = [];
async function execute(bin, args, { cwd }) {
  assert.equal(args[0], "versions");
  const alias = args.at(-1);
  aliases.push(alias);
  current = await readFile(join(cwd, "web/dist/index.html"), "utf8");
  const prefix = current === "Access probe" ? "aaaaaaaa" : "bbbbbbbb";
  return {
    stdout: `Worker Version ID: ${prefix}-0000-0000-0000-000000000000\nVersion Preview URL: ${origin + prefix + suffix.slice(0, -1)}\nVersion Preview Alias URL: ${origin + alias + suffix.slice(0, -1)}`,
  };
}
globalThis.fetch = async (url, options) => {
  if (url.endsWith("/pulls/12"))
    return Response.json({
      state: "open",
      base: { repo },
      head: { repo, sha },
      user: { login: "jomcgi" },
    });
  if (url.includes("/issues/12/comments?"))
    return Response.json([
      {
        id: 91,
        user: { login: "preview-bot" },
        body: "<!-- jomcgi-site-fixture-preview -->",
      },
    ]);
  if (url.endsWith("/issues/comments/91")) {
    assert.equal(options.method, "PATCH");
    comment = JSON.parse(options.body).body;
    return Response.json({});
  }
  if (url.endsWith("/subdomain")) {
    if (options.method === "POST")
      withdrawn = JSON.parse(options.body).previews_enabled === false;
    return Response.json({ success: true, result: { enabled: false } });
  }
  assert(url.endsWith(suffix));
  if (
    Object.keys(options.headers).length ||
    (failProbe && url === origin + "bbbbbbbb" + suffix)
  )
    return new Response(current);
  return Response.redirect(
    "https://example.cloudflareaccess.com/cdn-cgi/access/login/example",
    302,
  );
};
function submit(payload = bytes) {
  const req = Readable.from([payload]);
  req.headers = { "x-preview-signature": signature };
  return publish(req, "12", sha, { site, execute });
}
try {
  await mkdir(join(site, "web/dist"), { recursive: true });
  for (const path of [
    "wrangler.jsonc",
    "web/dist/_headers",
    "web/dist/_redirects",
  ])
    await writeFile(join(site, path), "");
  await assert.rejects(submit(Buffer.from("[]")), /unverified build/);
  assert.deepEqual(aliases, []);
  await submit();
  assert.deepEqual(aliases, ["canary-pr-12", "pr-12"]);
  assert(comment.endsWith(origin + "bbbbbbbb" + suffix));
  comment = undefined;
  failProbe = true;
  await assert.rejects(submit(), /Access denial unconfirmed/);
  assert(withdrawn);
  assert.equal(comment, undefined);
} finally {
  await rm(site, { recursive: true, force: true });
}
