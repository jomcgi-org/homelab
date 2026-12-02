import { createHash, verify } from "node:crypto";
const repo = "jomcgi-org/homelab";

export function trustedHead(pr, sha) {
  return (
    /^[0-9a-f]{40}$/.test(sha) &&
    pr.state === "open" &&
    pr.head?.repo?.full_name === repo &&
    pr.base?.repo?.full_name === repo &&
    ["jomcgi", "jomcgi-factory[bot]"].includes(pr.user?.login) &&
    pr.head.sha === sha
  );
}

export function staticPath(path) {
  return (
    typeof path === "string" &&
    path.length <= 512 &&
    path.split("/").every((part) => /^[a-z0-9][a-z0-9_.@+-]*$/i.test(part)) &&
    /\.(?:html|css|js|json|svg|png|jpg|jpeg|webp|avif|ico|woff2?|txt|xml|webmanifest|gif|wasm)$/i.test(
      path,
    ) &&
    !path
      .split("/")
      .some((part) =>
        [
          "node_modules",
          "package.json",
          "wrangler.json",
          "wrangler.jsonc",
        ].includes(part.toLowerCase()),
      )
  );
}

export function accessDenied(response, team) {
  if (response.status !== 302) return false;
  try {
    const location = new URL(response.headers.get("location"));
    return (
      location.origin === "https://" + team &&
      location.pathname.startsWith("/cdn-cgi/access/login/")
    );
  } catch {
    return false;
  }
}

export function verifiedBundle(bytes, pr, sha, signature, key) {
  const digest = createHash("sha256").update(bytes).digest("hex");
  const statement = Buffer.from(
    `jomcgi-site-preview-v1 ${pr} ${sha} ${digest}`,
  );
  if (!verify(null, statement, key, Buffer.from(signature ?? "", "base64")))
    throw Error("unverified build");
  return JSON.parse(bytes);
}
