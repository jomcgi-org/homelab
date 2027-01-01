// Copies each section's source objects from R2 into the site's data
// directory before a deploy (HOME-209). For each section it writes
//   <out>/<section>/v/<name>-<sha256:12>.json   immutable, named by content
//   <out>/<section>/latest.json                 small index of those files
// The Worker serves them as static assets at /data/..., on the site's own
// origin, so pages need no CORS and requests cost nothing.
// main.mjs runs it; this module only exports, so tests import it safely.
import { createHash, createHmac } from "node:crypto";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { validate } from "../../factory-storyboard/schema/validate.ts";
import { join, posix } from "node:path";

import { brokenRule } from "./broken-rule.mjs";
import {
  dropTripPages,
  parallel,
  renderTrips,
  snapshotTrips,
} from "./trips.mjs";
import { makeSummary, stampSummary } from "./stars-summary.mjs";

const sha256 = (data) => createHash("sha256").update(data).digest("hex");
const hmac = (key, data) => createHmac("sha256", key).update(data).digest();

/** AWS SigV4 headers for an unsigned-payload-free GET on R2's S3 API. */
export function signGet(
  url,
  { accessKeyId, secretAccessKey },
  now = new Date(),
) {
  const { host, pathname } = new URL(url);
  const amzDate = now
    .toISOString()
    .replace(/[-:]/g, "")
    .replace(/\.\d{3}/, "");
  const day = amzDate.slice(0, 8);
  const payload = sha256("");
  const canonical = [
    "GET",
    pathname,
    "",
    `host:${host}`,
    `x-amz-content-sha256:${payload}`,
    `x-amz-date:${amzDate}`,
    "",
    "host;x-amz-content-sha256;x-amz-date",
    payload,
  ].join("\n");
  const scope = `${day}/auto/s3/aws4_request`;
  const toSign = ["AWS4-HMAC-SHA256", amzDate, scope, sha256(canonical)].join(
    "\n",
  );
  let key = `AWS4${secretAccessKey}`;
  for (const part of [day, "auto", "s3", "aws4_request"]) key = hmac(key, part);
  const signature = createHmac("sha256", key).update(toSign).digest("hex");
  return {
    "x-amz-date": amzDate,
    "x-amz-content-sha256": payload,
    Authorization: `AWS4-HMAC-SHA256 Credential=${accessKeyId}/${scope}, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=${signature}`,
  };
}

/** A getter for R2 objects; `fetch` is injectable for tests. */
export function r2Getter(endpoint, credentials, fetchImpl = fetch) {
  return async (bucket, key) => {
    const url = `${endpoint}/${bucket}/${key.split("/").map(encodeURIComponent).join("/")}`;
    const response = await fetchImpl(url, {
      headers: signGet(url, credentials),
    });
    if (!response.ok)
      throw new Error(`GET ${bucket}/${key}: ${response.status}`);
    return {
      body: Buffer.from(await response.arrayBuffer()),
      lastModified: response.headers.get("last-modified"),
    };
  };
}

// A run may keep a storyboard of this age. With a refresh each 30 minutes, a
// kept storyboard then leaves the site about 24 hours after its generatedAt.
// Until then, a text that changed inside an object that keeps its name can stay.
const KEEP_MS = 23 * 60 * 60 * 1000;
// The clock of the publisher may be this far ahead of the clock of the run.
const SKEW_MS = 5 * 60 * 1000;
const SITE_UNREAD = "the read of the snapshot that the site has failed";

/** The JSON value of `body`, or undefined. */
function parsed(body) {
  try {
    return JSON.parse(body);
  } catch {
    return undefined;
  }
}

/** The count of the names of the manifest `old` that `fresh` lacks. */
function namesGone(old, fresh) {
  let gone = 0;
  for (const index of ["goals", "issues", "sessions"])
    for (const name of Object.keys(old[index]))
      if (!Object.hasOwn(fresh[index], name)) gone++;
  return gone;
}

/** One line about the objects that this build cannot read. It names kinds,
 * counts and a rule of the schema, and no value of an object. */
function misfitLine(section, { size, misfits }, outcome) {
  const counts = {};
  for (const { kind } of misfits) counts[kind] = (counts[kind] ?? 0) + 1;
  const kinds = Object.entries(counts).map(([kind, n]) => `${kind} ${n}`);
  return (
    `${section}: ${misfits.length} of ${size} new objects do not fit the ` +
    `schema of this build (${kinds.join(", ")}), first rule ` +
    `${misfits[0].rule}: ${outcome}`
  );
}

/**
 * Writes every section's files and latest.json under `out`. Returns the log.
 * `site` is the origin of the live site. When a new storyboard object does not
 * fit the schema of this build, the storyboard that `site` serves goes into
 * `out` instead, unless a rule of the table in README.md "Kept Factory story"
 * forbids it. `onMisfit` gets one line for the log. A failed read of the
 * manifest of `site` copies the new storyboard. A failed read of an object of
 * `site` throws after that line, or copies the new storyboard when
 * `siteOptional` is true.
 *
 * The experiment ledger stands beside the manifest of a storyboard, and is no
 * object of it. An answer 404 means that the publisher has written none yet,
 * and the copy has none. A ledger that does not fit the schema of this build is
 * not copied either: `onMisfit` gets one more line, and the release has no
 * ledger. Any other failed read fails the snapshot.
 */
export async function snapshot(
  sources,
  get,
  out,
  now = new Date(),
  fetchImpl = fetch,
  { site, siteOptional = false, onMisfit = () => {} } = {},
) {
  const log = [];
  for (const [section, config] of Object.entries(sources.sections)) {
    // A disabled section has no source objects yet (trips, HOME-452), and
    // deploys no page.
    if (config.enabled === false) {
      log.push(`${section}: disabled, not snapshotted`);
      if (config.format === "trips") {
        await dropTripPages(join(out, ".."));
        log.push(`${section}: pages removed`);
      }
      continue;
    }
    const { bucket } = config;
    let files = config.files;
    if (section === "stars" && config.manifest) {
      const index = JSON.parse((await get(bucket, config.manifest)).body);
      files = Object.fromEntries(
        Object.keys(config.files).map((name) => {
          const key = index.files?.[name];
          const stem = name === "historyMap" ? "history-map" : name;
          if (
            typeof key !== "string" ||
            !new RegExp(`^stars/${stem}-[0-9a-f]{64}\\.json$`).test(key)
          )
            throw new Error(`Invalid Stars manifest key for ${name}`);
          return [name, posix.join(posix.dirname(config.manifest), key)];
        }),
      );
    }
    if (config.format === "trips") {
      const data = await snapshotTrips(config, get, out);
      log.push(await renderTrips(join(out, ".."), data));
      continue;
    }
    // A successful snapshot can contain unchanged source objects. Keep its
    // publication cadence separate from the age of those objects.
    const index = {
      asOf: null,
      generatedAt: now.toISOString(),
      files: {},
      sources: {},
    };
    let starsSites;
    await mkdir(join(out, section, "v"), { recursive: true });
    let resolved = files;
    if (section === "hikes" && config.manifest) {
      const { body } = await get(bucket, config.manifest);
      const { walks } = JSON.parse(body);
      if (
        typeof walks !== "string" ||
        !/^walks-[0-9a-f]{64}\.json$/.test(walks)
      )
        throw new Error("Invalid hikes manifest");
      // The manifest names its snapshot relative to itself.
      resolved = { walks: posix.join(posix.dirname(config.manifest), walks) };
    }
    for (const [name, key] of Object.entries(resolved)) {
      const { body, lastModified } = await get(bucket, key);
      if (config.manifest && !key.endsWith(`-${sha256(body)}.json`))
        throw new Error(`Digest mismatch for ${key}`);
      if (section === "stars" && name === "sites")
        starsSites = JSON.parse(body);
      const file = `${name}-${sha256(body).slice(0, 12)}.json`;
      await writeFile(join(out, section, "v", file), body);
      const modified = lastModified
        ? new Date(lastModified).toISOString()
        : null;
      index.files[name] = `/data/${section}/v/${file}`;
      index.sources[name] = { bucket, key, lastModified: modified };
      if (modified && (!index.asOf || modified > index.asOf))
        index.asOf = modified;
      log.push(
        `${section}/${name}: ${bucket}/${key} -> v/${file} (${body.length} bytes)`,
      );
    }
    // A tiny content-named summary lets an idle page refresh without reading
    // the full forecast or loading the map. Stamp this same object into HTML.
    const summary = starsSites
      ? makeSummary(starsSites, Date.now(), index.generatedAt)
      : null;
    if (summary) {
      const body = Buffer.from(JSON.stringify(summary));
      const file = `summary-${sha256(body).slice(0, 12)}.json`;
      await writeFile(join(out, section, "v", file), body);
      index.files.summary = `/data/${section}/v/${file}`;
    }
    await writeFile(
      join(out, section, "latest.json"),
      `${JSON.stringify(index, null, 2)}\n`,
    );
    if (summary) {
      // Every refresh updates the no-JS page along with its data. An isolated
      // snapshot may have no page; a deployed page must have the build markers.
      const page = join(out, "..", "stars.html");
      let html;
      try {
        html = await readFile(page, "utf8");
      } catch (error) {
        if (error.code !== "ENOENT") throw error;
      }
      // An empty page is still a page: it must have the markers too.
      if (html !== undefined)
        await writeFile(page, stampSummary(html, summary));
    }
  }
  for (const [section, source] of Object.entries(
    sources.httpsManifests ?? {},
  )) {
    if (source.enabled === false) continue;
    const url = typeof source === "string" ? source : source.url;
    if (new URL(url).protocol !== "https:") throw new Error("HTTPS required");
    // A dropped connection or a busy host can pass, so ask up to three times.
    // Any other answer, a missing object or a redirect, fails at once.
    const read = async (location) => {
      for (let attempt = 1; ; attempt++) {
        let transient = true;
        let failure;
        try {
          const response = await fetchImpl(location, {
            redirect: "manual",
            credentials: "omit",
            signal: AbortSignal.timeout(15_000),
          });
          if (response.ok) return Buffer.from(await response.arrayBuffer());
          transient = response.status === 429 || response.status >= 500;
          failure = response.status;
        } catch (error) {
          failure = error.cause ?? error;
        }
        const message = `GET ${location}, attempt ${attempt}: ${failure}`;
        if (!transient || attempt === 3)
          throw Object.assign(new Error(message), { status: failure });
        console.error(message);
        await new Promise((resolve) => setTimeout(resolve, 400 * attempt));
      }
    };
    const body = await read(url);
    const manifest = JSON.parse(body);
    if (!validate("manifest", manifest))
      throw new Error("Invalid storyboard manifest");
    const rules = new Map();
    const written = new Set();
    await mkdir(join(out, section, "objects"), { recursive: true });
    /** Copies the objects of one manifest, and checks each against the schema. */
    const copySet = async (base, { story, goals, issues, sessions }) => {
      const refs = new Map([[`story ${story}`, ["story", story]]]);
      for (const [kind, index] of Object.entries({
        goal: goals,
        issue: issues,
        session: sessions,
      })) {
        if (!index || typeof index !== "object" || Array.isArray(index))
          throw new Error("Invalid manifest index");
        for (const path of Object.values(index))
          refs.set(`${kind} ${path}`, [kind, path]);
      }
      const copy = async (ref, kind, path) => {
        if (
          typeof path !== "string" ||
          !/^objects\/[a-f0-9]{64}\.json$/.test(path)
        )
          throw new Error("Invalid object path");
        const object = await read(new URL(path, base).href);
        if (path !== `objects/${sha256(object)}.json`)
          throw new Error("Object digest mismatch");
        written.add(path);
        await writeFile(join(out, section, path), object);
        rules.set(ref, brokenRule(kind, object));
      };
      // One read at a time overran the refresh budget (run.sh REFRESH_BUDGET).
      // A run can go on after a fault, so no copy may write after this returns.
      const faults = [];
      await parallel(refs, async ([ref, [kind, path]]) => {
        // Two sets share most of their objects, so read those only once.
        if (faults.length || rules.has(ref)) return;
        await copy(ref, kind, path).catch((fault) => faults.push(fault));
      });
      if (faults.length) throw faults[0];
      const misfits = [];
      for (const [ref, [kind]] of refs)
        if (rules.get(ref)) misfits.push({ kind, rule: rules.get(ref) });
      const paths = new Set([...refs.values()].map(([, path]) => path));
      return { size: refs.size, paths, misfits };
    };
    /** The set that the site serves if the release may keep it, and what the
     * log says about it. The order is manifest, names, age, objects: an object
     * is read only when the names and the age permit the keep. */
    const siteSet = async () => {
      const unread = "the site has no snapshot that this build can read";
      if (!site) return { outcome: unread };
      const base = `${site}/data/${section}/manifest.json`;
      let live;
      try {
        live = await read(base);
      } catch (error) {
        if (error.status === 404) return { outcome: unread };
        // The address, the try, and the status or the fault of the connection.
        console.error(error.message);
        return { outcome: SITE_UNREAD };
      }
      const index = parsed(live);
      if (!validate("manifest", index)) return { outcome: unread };
      const gone = namesGone(index, manifest);
      if (gone)
        return {
          outcome: `the new manifest lacks names that the site has (${gone})`,
        };
      const age = now - Date.parse(index.generatedAt);
      if (age < -SKEW_MS)
        return { outcome: "the snapshot that the site has is dated after now" };
      if (!(age <= KEEP_MS))
        return {
          outcome: "the snapshot that the site has is over 23 hours old",
        };
      const { paths, misfits } = await copySet(base, index);
      return misfits.length
        ? { outcome: unread }
        : { kept: { body: live, paths } };
    };
    const next = await copySet(url, manifest);
    let kept;
    if (next.misfits.length) {
      const result = await siteSet().catch((error) => {
        if (siteOptional) return { outcome: SITE_UNREAD };
        onMisfit(misfitLine(section, next, `${SITE_UNREAD}, so copied none`));
        throw error;
      });
      kept = result.kept;
      const outcome = kept
        ? "kept the snapshot that the site has"
        : `${result.outcome}, so copied the new one`;
      onMisfit(misfitLine(section, next, outcome));
    } else log.push(`${section}: copied ${next.size} objects`);
    const { paths } = kept ?? next;
    for (const path of written)
      if (!paths.has(path)) await rm(join(out, section, path), { force: true });
    await writeFile(join(out, section, "manifest.json"), kept?.body ?? body);
    // The publisher writes the ledger after the snapshot, under its own name.
    // It keeps no run that the publisher has withdrawn, so this copy never
    // takes the ledger that the site has.
    const ledger = join(out, section, "experiments.json");
    const absent = { status: 404 };
    const experiments = await read(new URL("experiments.json", url).href).catch(
      (error) => {
        if (error.status !== 404) throw error;
        return absent;
      },
    );
    const rule =
      experiments === absent ? null : brokenRule("experiments", experiments);
    if (experiments === absent || rule) {
      await rm(ledger, { force: true });
      if (rule)
        onMisfit(
          `${section}: the experiment ledger does not fit the schema of ` +
            `this build, first rule ${rule}: copied none`,
        );
      else log.push(`${section}: no experiment ledger yet`);
    } else {
      await writeFile(ledger, experiments);
      log.push(`${section}: copied the experiment ledger`);
    }
  }
  return log;
}
