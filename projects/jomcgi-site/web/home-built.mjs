// HOME-206: verify the emitted home without executing its scripts.
import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { Window } from "happy-dom";
import { hub, latestPosts, posts } from "./site-inputs.mjs";
import { atom, robots, llms, webmanifest } from "./machine-readable.mjs";
import { PUBLIC_BASE } from "./hub/src/lib/public/seo.js";

export function checkHome(dist) {
  const read = (file) => readFileSync(join(dist, file));
  const original = (file) => readFileSync(new URL(file, hub));
  const html = read("index.html").toString();
  const document = new Window().document;
  document.body.innerHTML = html;
  const source = original("src/routes/public/+page.svelte").toString();
  const find = (selector) => document.querySelector(selector);
  const all = (selector) => [...document.querySelectorAll(selector)];
  const attr = (selector, name) => find(selector)?.getAttribute(name);
  const text = (value) =>
    value
      .replace(/<[^>]+>/g, " ")
      .replace(/\s+/g, " ")
      .trim();
  const [, title, description] = source.match(
    /<Seo\s+title="([^"]+)"\s+description="([^"]+)"/,
  );
  assert.equal(document.title, title);
  const canonical = `${PUBLIC_BASE}/`;
  assert.equal(attr('[rel="canonical"]', "href"), canonical);
  for (const [key, value] of Object.entries({
    description,
    "og:description": description,
    "twitter:description": description,
    "og:title": title,
    "twitter:title": title,
    "og:url": canonical,
    "og:type": "website",
    "og:site_name": "Joe McGinley",
    "twitter:card": "summary",
  })) {
    assert.equal(
      attr(`meta[name="${key}"],meta[property="${key}"]`, "content"),
      value,
      key,
    );
  }
  assert.equal(
    text(find("h1").textContent),
    text(source.match(/<h1[^>]*>([^{]+)/)[1]),
  );
  assert.equal(
    text(find(".home-own .commentary").textContent),
    text(source.match(/<p class="small">\s*(Building[\s\S]*?)<\/p>/)[1]),
  );
  assert.deepEqual(
    [...find(".home").children].map((node) => node.className),
    ["home-margin", "home-title", "home-plate", "home-lists"],
  );
  assert.equal(find(".home-brand").textContent, "jomcgi.dev");
  assert.equal(find(".home-clock").textContent, "--:--:--");
  const order = JSON.parse(source.match(/const ORDER = (\[[^;]+\]);/)[1]);
  const legends = [...source.matchAll(/legend: "([^"]+)"/g)].map(
    (match) => match[1],
  );
  // Retired sections have no page, so they have no row (HOME-261).
  const retired = new Set(["notes", "grimoire", "ships", "trips"]);
  assert.deepEqual(
    all(".home-key .home-name").map((node) => node.textContent.toLowerCase()),
    [...legends, ...order.filter((slug) => !retired.has(slug))]
      // Homelab replaced Docs on this site; the hub page still says docs.
      .map((legend) => (legend === "docs" ? "homelab" : legend))
      // The hub had no key for Scotland.
      .concat("scotland"),
  );
  // The rows are the nav of the page, and only a post has a mark: its date.
  assert.equal(find(".site-header"), null);
  assert.equal(all("nav").length, 1);
  assert.equal(find("nav.home-key").getAttribute("aria-label"), "Site");
  assert.equal(all(".home-key .home-mark").length, 0);
  assert.deepEqual(
    all(".home-writing .home-row").map((node) => [
      node.querySelector("time").textContent,
      node.querySelector(".home-name").textContent,
      node.querySelector(".home-note").textContent,
      new URL(node.getAttribute("href"), canonical).pathname,
    ]),
    latestPosts(posts).map((post) => [
      post.date,
      post.title,
      post.summary,
      `/blog/${post.slug}`,
    ]),
  );
  const sitemap = read("sitemap.xml").toString();
  // Engineering redirects to the blog. The leaderboard remains unlisted.
  assert(!existsSync(join(dist, "engineering.html")));
  assert(!existsSync(join(dist, "engineering")));
  for (const path of ["/engineering", "/llm-leaderboard"]) {
    assert(!sitemap.includes(`<loc>${PUBLIC_BASE}${path}</loc>`), path);
  }
  const portrait = attr(".portrait-still", "src");
  assert.deepEqual(read(portrait.slice(1)), original("static/joe-grey.png"));
  assert.equal(all("canvas").length, 1);
  assert.equal(all("[style]").length, 0);
  assert.equal(find('a[href*="notes"]'), null);
  const lines = read(".well-known/security.txt").toString().split("\n");
  assert.match(lines[1], /^Expires: (\S+)$/);
  const days = (Date.parse(lines[1].slice(9)) - Date.now()) / 86_400_000;
  assert.ok(days >= 150 && days <= 200, "security.txt expiry");
  assert.deepEqual(lines, [
    "Contact: mailto:joe@jomcgi.dev",
    lines[1],
    "Preferred-Languages: en",
    "Canonical: https://jomcgi.dev/.well-known/security.txt",
    "",
  ]);
  for (const [file, expected] of Object.entries({
    "robots.txt": robots(),
    "llms.txt": llms(posts),
    "blog/atom.xml": atom(posts),
    "manifest.webmanifest": JSON.stringify(webmanifest()),
  }))
    assert.equal(read(file).toString(), expected, file);
  for (const file of ["favicon.svg", "apple-touch-icon.png"]) {
    assert.deepEqual(read(file), original(`static/${file}`), file);
  }
}
