import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { checkPage, faultLine } from "./check.mjs";
import { artifactPolicy } from "./policy.mjs";

const USAGE = `Usage: node cli.mjs <page.html> <output folder> [options]
  --lib <folder>       files that answer https://artifact.jomcgi.dev/_lib/
  --font <family>      a font family that must load; repeat for more
  --tick <selector>    the axis tick labels (default: .tick)
  --policy <file>      a file with the policy header (default: the edge value)
Exit code 0: no fault. 1: a fault. 2: the page was not measured.
PAGE_CHECK_BROWSER is the path of a browser. Without it, the npm archive's
browser runs.`;
const EDGE_VALUES = new URL(
  "../../../home-cluster/platform/edge/chart/values.yaml",
  import.meta.url,
);

/** Runs the command and returns its exit code. */
async function run(argv) {
  let values;
  let positionals;
  try {
    ({ values, positionals } = parseArgs({
      args: argv,
      allowPositionals: true,
      options: {
        lib: { type: "string" },
        font: { type: "string", multiple: true },
        tick: { type: "string" },
        policy: { type: "string" },
      },
    }));
    if (positionals.length !== 2)
      throw new Error("name one HTML file and one output folder");
  } catch (error) {
    console.log(`${error.message}\n${USAGE}`);
    return 2;
  }
  try {
    const [page, out] = positionals;
    const policy = values.policy
      ? (await readFile(values.policy, "utf8")).trim()
      : artifactPolicy(await readFile(EDGE_VALUES, "utf8"));
    const { faults, screenshots } = await checkPage(
      await readFile(page, "utf8"),
      {
        policy,
        libDir: values.lib,
        fonts: values.font,
        tick: values.tick,
        screenshots: true,
      },
    );
    await mkdir(out, { recursive: true });
    for (const { width, theme, png } of screenshots)
      await writeFile(join(out, `${width}-${theme}.png`), png);
    await writeFile(
      join(out, "report.json"),
      `${JSON.stringify({ faults }, null, 2)}\n`,
    );
    for (const fault of faults) console.log(faultLine(fault));
    console.log(`${faults.length} faults. Report and screenshots: ${out}`);
    return faults.length ? 1 : 0;
  } catch (error) {
    console.log(`The page was not measured: ${error.message}`);
    return 2;
  }
}

process.exitCode = await run(process.argv.slice(2));
