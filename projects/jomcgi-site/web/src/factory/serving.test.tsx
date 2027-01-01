import { readFileSync } from "node:fs";
import { get } from "node:http";
import { afterAll, beforeAll, expect, it } from "vitest";
import { createServer, type ViteDevServer } from "vite";
import { matchRedirect, redirectRules } from "../../../check/redirects.mjs";
import { factoryFixtures } from "../../factory-fixtures";
import { factoryRoute } from "./data";
import { fixtureFiles, fixtureManifest } from "./test-fixtures";

let server: ViteDevServer;
let port: number;
beforeAll(async () => {
  server = await createServer({
    configFile: false,
    plugins: [factoryFixtures()],
    oxc: { jsx: { runtime: "automatic" } },
    optimizeDeps: { noDiscovery: true, include: [] },
    server: { host: "127.0.0.1", port: 0, hmr: false, watch: null },
  });
  await server.listen();
  const address = server.httpServer!.address();
  if (!address || typeof address === "string")
    throw new Error("Missing Vite port");
  port = address.port;
});
afterAll(async () => {
  await server?.close();
});

function request(
  path: string,
): Promise<{ status: number; type: string | undefined; body: string }> {
  return new Promise((resolve, reject) => {
    get({ host: "127.0.0.1", port, path }, (response) => {
      let body = "";
      response.setEncoding("utf8");
      response.on("data", (chunk) => {
        body += chunk;
      });
      response.on("end", () =>
        resolve({
          status: response.statusCode!,
          type: response.headers["content-type"],
          body,
        }),
      );
      response.on("error", reject);
    }).on("error", reject);
  });
}

it.each([
  "/factory",
  "/factory/",
  "/factory/index.html",
  "/factory/goals/x",
  "/factory/issues/DEMO-104",
  "/factory/sessions/demo-build",
])("Vite serves the page shell at %s", async (path) => {
  const response = await request(path);
  expect(response.status).toBe(200);
  expect(response.body).toContain("/src/factory.tsx");
  expect(response.body).toContain('href="https://jomcgi.dev/factory"');
});

/** The HTML entry of each address, and the kind that its root element names. */
const shells: [address: string, entry: string, kind?: string][] = [
  ["/factory", "index.html"],
  ["/factory/", "index.html"],
  ["/factory/work", "work.html", "work"],
  ["/factory/work/", "work.html", "work"],
  ["/factory/metrics", "metrics.html", "metrics"],
  ["/factory/metrics/", "metrics.html", "metrics"],
  ["/factory/experiments", "experiments.html", "experiments"],
  ["/factory/experiments/", "experiments.html", "experiments"],
  ["/factory/experiments/HOME-900001-abc1", "experiments/run.html", "runs"],
  ["/factory/experiments/HOME-900001-abc1/", "experiments/run.html", "runs"],
  ["/factory/experiments/DEMO%2F104", "experiments/run.html", "runs"],
  ["/factory/experiments/%ZZ", "experiments/run.html", "runs"],
  // The address of the entry itself has the shell of a run too.
  ["/factory/experiments/run", "experiments/run.html", "runs"],
  ...(
    [
      ["goals", "goals/project.html"],
      ["issues", "issues/issue.html"],
      ["sessions", "sessions/session.html"],
    ] as const
  ).flatMap(([kind, entry]): [string, string, string?][] => [
    [`/factory/${kind}/DEMO-104`, entry, kind],
    [`/factory/${kind}/DEMO-104/`, entry, kind],
    [`/factory/${kind}/DEMO%2F104`, entry, kind],
    [`/factory/${kind}/DEMO 104`, entry, kind],
    [`/factory/${kind}/%ZZ`, entry, kind],
    // The address of the entry itself has the shell of its kind too.
    [`/factory/${entry.replace(".html", "")}`, entry, kind],
    [`/factory/${kind}`, "index.html"],
    [`/factory/${kind}/`, "index.html"],
  ]),
  ["/factory/models", "models/index.html"],
  ["/factory/models/", "models/index.html"],
];
const rules = redirectRules("public");
const kindOf = (html: string) =>
  /<html [^>]*data-factory="(\w+)"/.exec(html)?.[1];

it.each(shells)("gives %s the shell %s", async (address, entry, kind) => {
  const path = new URL(address, "https://jomcgi.dev").pathname;
  expect(factoryRoute(path).kind).toBe(kind);
  // /factory/ serves its directory index without a rewrite.
  const rule = matchRedirect(rules, path);
  const inFileOrder = rules.find((candidate) =>
    matchRedirect([candidate], path),
  );
  expect(rule).toEqual(inFileOrder);
  if (path === "/factory/") expect(rule).toBeUndefined();
  else expect(rule?.status).toBe(200);
  const target = rule?.to ?? path;
  const file = target.endsWith("/") ? `${target}index.html` : `${target}.html`;
  expect(file).toBe(`/factory/${entry}`);
  const source = readFileSync(`.${file}`, "utf8");
  expect(kindOf(source)).toBe(kind);
  // The development server gives the same file.
  const { status, body } = await request(path);
  expect(status).toBe(200);
  expect(kindOf(body)).toBe(kind);
  const title = /<title>.*<\/title>/.exec(source)![0];
  expect(body).toContain(title);
});

it.each([
  "/factory/work/more",
  "/factory/metrics/more",
  "/factory/other",
  "/factory/other/DEMO-104",
  "/factory/goals/DEMO-104/more",
  "/factory/issues/DEMO-104/more",
  "/factory/sessions/DEMO-104/more",
  "/factory/experiments/HOME-900001-abc1/more",
])("leaves %s unmatched and returns 404 in Vite", async (path) => {
  expect(matchRedirect(rules, path)).toBeUndefined();
  expect((await request(path)).status).toBe(404);
});

it("Vite serves exact fixture bytes on the site's data path", async () => {
  const files = fixtureFiles();
  // The ledger of the experiments stands beside the manifest.
  for (const path of [
    "manifest.json",
    fixtureManifest().story,
    "experiments.json",
  ]) {
    const url = `/data/factory/${path}`;
    const response = await request(url);
    expect(response.status).toBe(200);
    expect(response.type).toContain("application/json");
    expect(response.body).toBe(files.get(url));
  }
});

it.each([
  "missing.json",
  "../schema/types.ts",
  "objects/../../package.json",
  `objects/${"0".repeat(64)}.json`,
])("missing or invalid data %s stays a JSON 404", async (path) => {
  const response = await request(`/data/factory/${path}`);
  expect(response.status).toBe(404);
  expect(response.type).toContain("application/json");
  expect(JSON.parse(response.body)).toEqual({ error: "Not available" });
});
