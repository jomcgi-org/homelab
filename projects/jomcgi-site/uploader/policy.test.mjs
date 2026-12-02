import assert from "node:assert/strict";
import { accessDenied, staticPath, trustedHead } from "./policy.mjs";
const sha = "a".repeat(40);
const repo = { full_name: "jomcgi-org/homelab" };
const pr = {
  state: "open",
  head: { repo, sha },
  base: { repo },
  user: { login: "jomcgi" },
};
assert(trustedHead(pr, sha));
for (const changes of [
  { state: "closed" },
  { user: { login: "other" } },
  { head: { sha, repo: { full_name: "other/homelab" } } },
  { head: { repo, sha: "b".repeat(40) } },
])
  assert(!trustedHead({ ...pr, ...changes }, sha));
assert(staticPath("assets/app-a.js"));
for (const path of [
  "../outside.html",
  "/index.html",
  "_worker.js",
  "x/package.json",
  "_headers",
  "a/.env",
  "server.mjs",
])
  assert(!staticPath(path));
const team = "demo.cloudflareaccess.com";
for (const [status, host, expected] of [
  [302, team, true],
  [200, team, false],
  [302, "example.org", false],
  [403, team, false],
])
  assert.equal(
    accessDenied(
      new Response(null, {
        status,
        headers: { location: "https://" + host + "/cdn-cgi/access/login/site" },
      }),
      team,
    ),
    expected,
  );

import { createHash, generateKeyPairSync, sign } from "node:crypto";
import { verifiedBundle } from "./policy.mjs";
const { publicKey, privateKey } = generateKeyPairSync("ed25519");
const bytes = Buffer.from('[["index.html","YQ=="]]');
const digest = createHash("sha256").update(bytes).digest("hex");
const signature = sign(
  null,
  Buffer.from(`jomcgi-site-preview-v1 1 ${sha} ${digest}`),
  privateKey,
).toString("base64");
assert.deepEqual(
  verifiedBundle(bytes, "1", sha, signature, publicKey),
  JSON.parse(bytes),
);
for (const [body, pr, head] of [
  [Buffer.from("[]"), "1", sha],
  [bytes, "2", sha],
  [bytes, "1", "b".repeat(40)],
])
  assert.throws(
    () => verifiedBundle(body, pr, head, signature, publicKey),
    /unverified build/,
  );
