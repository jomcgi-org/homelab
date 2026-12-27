import { readFileSync } from "node:fs";
import { join } from "node:path";

// The Worker's asset server applies dist/_redirects before it serves a file:
// a 200 rule rewrites to its target, any other status redirects. It reads the
// path as the request has it, with its escapes. In a rule, `*` matches any
// text and a named part such as `:id` matches one part of the path that is not
// empty. The first matching rule wins, once.
export function redirectRules(dist) {
  let text;
  try {
    text = readFileSync(join(dist, "_redirects"), "utf8");
  } catch {
    return [];
  }
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line && !line.startsWith("#"))
    .map((line) => {
      const [from, to, status = "302"] = line.split(/\s+/);
      return { from, to, status: Number(status) };
    });
}

const pattern = (from) =>
  new RegExp(
    `^${from
      .replace(/[.+?^${}()|[\]\\]/g, "\\$&")
      .replaceAll("*", ".*")
      .replace(/:[A-Za-z]\w*/g, "[^/]+")}$`,
  );

export function matchRedirect(rules, path) {
  // Cloudflare keeps only the initial exact rules in staticRules. The edge
  // can sort every remaining key in rules, including later exact paths.
  const first = rules.findIndex(({ from }) => /\*|:[A-Za-z]/.test(from));
  const exact = first < 0 ? rules : rules.slice(0, first);
  const match = exact.find(({ from }) => from === path);
  if (match || first < 0) return match;
  return rules
    .slice(first)
    .sort((a, b) => (a.from < b.from ? -1 : a.from > b.from ? 1 : 0))
    .find(({ from }) => pattern(from).test(path));
}
