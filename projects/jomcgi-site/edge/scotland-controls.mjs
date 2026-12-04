import { isDeepStrictEqual } from "node:util";

// These zone phases execute before http_request_cache_settings.
const host = '(http.host eq "scotland-mcp.jomcgi.dev")';
const cacheGet =
  '(http.host eq "scotland-mcp.jomcgi.dev" and http.request.method eq "GET")';
const assistant = "(ip.src in {160.79.104.0/23 2607:6bc0::/48})";
const limit = (ref, expression, characteristics, requests) => ({
  ref,
  description: ref,
  expression,
  action: "block",
  enabled: true,
  ratelimit: {
    characteristics: ["cf.colo.id", ...characteristics],
    period: 60,
    requests_per_period: requests,
    mitigation_timeout: 60,
    requests_to_origin: false,
  },
});
export const phases = {
  http_request_firewall_custom: [
    {
      ref: "scotland_deny_workers",
      description: "Scotland Worker subrequests",
      expression:
        host +
        ' and (cf.worker.upstream_zone ne "" or ip.src eq 2a06:98c0:3600::103)',
      action: "block",
      enabled: true,
    },
  ],
  http_ratelimit: [
    limit("scotland_aggregate", cacheGet, [], 120),
    limit("scotland_assistant", cacheGet + " and " + assistant, [], 12000),
    limit(
      "scotland_client",
      cacheGet + " and not " + assistant,
      ["ip.src"],
      120,
    ),
  ],
};

function rulesetClient(call) {
  return async function request(method, path, body) {
    const { status, data } = await call(method, path, body);
    if (method === "GET" && status === 404) return null;
    if (status >= 300 || !data.success)
      throw new Error(
        `${method} ${path} failed: ${status} ${JSON.stringify(data.errors)}`,
      );
    return data.result;
  };
}

async function removeRateLimits(call, zone) {
  const request = rulesetClient(call);
  const base = `/zones/${zone}/rulesets`;
  const path = `${base}/phases/http_ratelimit/entrypoint`;
  const current = await request("GET", path);
  const refs = new Set(phases.http_ratelimit.map((rule) => rule.ref));
  const managed = (ruleset) =>
    (ruleset?.rules || []).filter((rule) => refs.has(rule.ref));
  const rules = managed(current);
  if (!rules.length) return;
  for (const rule of rules) {
    await request("DELETE", `${base}/${current.id}/rules/${rule.id}`);
  }
  if (managed(await request("GET", path)).length)
    throw new Error("Scotland rate limits remain after rollback");
}

export async function ensureControls(call, zone, dryRun) {
  const request = rulesetClient(call);
  for (const [phase, desired] of Object.entries(phases)) {
    const base = `/zones/${zone}/rulesets`;
    const path = `${base}/phases/${phase}/entrypoint`;
    let current = await request("GET", path);
    const correct = (actual, wanted) =>
      actual &&
      Object.entries(wanted).every(([key, value]) =>
        isDeepStrictEqual(actual[key], value),
      ) &&
      !actual.action_parameters;
    if (!current) {
      if (dryRun) throw new Error(`missing Scotland controls in ${phase}`);
      await request("POST", base, {
        name: phase,
        kind: "zone",
        phase,
        rules: desired,
      });
    } else {
      for (const [index, wanted] of desired.entries()) {
        const actual = current.rules?.find((rule) => rule.ref === wanted.ref);
        if (correct(current.rules?.[index], wanted)) continue;
        if (dryRun) throw new Error(`Scotland control differs: ${wanted.ref}`);
        const rules = `${base}/${current.id}/rules`;
        current = await request(
          actual ? "PATCH" : "POST",
          actual ? `${rules}/${actual.id}` : rules,
          { ...wanted, position: { index: index + 1 } },
        );
      }
    }
    const verified = await request("GET", path);
    if (!desired.every((rule, i) => correct(verified?.rules?.[i], rule)))
      throw new Error(`Scotland controls failed read-back in ${phase}`);
  }
}

// The release that first ships this reconciler is itself the rollback image.
// Activation records that published image's immutable digest in the next build.
export function scotlandPolicy(file) {
  if (file.scotlandRollbackDigest != null) {
    if (!/^sha256:[0-9a-f]{64}$/.test(file.scotlandRollbackDigest))
      throw new Error("invalid Scotland rollback image digest");
    return { rulesFile: file, beforeCache: ensureControls };
  }
  const stagedRules = file.rules.filter(
    (rule) => rule.ref === "scotland_api_cache",
  );
  return {
    afterCacheRemoval: removeRateLimits,
    rulesFile: {
      ...file,
      stagedRules,
      rules: file.rules.filter((rule) => !stagedRules.includes(rule)),
    },
  };
}
