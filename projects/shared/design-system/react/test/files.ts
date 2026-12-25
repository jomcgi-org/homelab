import { readdirSync, readFileSync } from "node:fs";

/** The folder of the design system. */
export const HOME = new URL("../../", import.meta.url);

export const read = (path: string) => readFileSync(new URL(path, HOME), "utf8");

/** The text files of a folder of the design system, with their paths. An
 * absent folder has none. */
export function filesOf(folder: string): string[] {
  let entries;
  try {
    entries = readdirSync(new URL(`${folder}/`, HOME), { withFileTypes: true });
  } catch (error) {
    // A name with no dot can be a file, such as a launcher of Bazel.
    if (/^ENO(ENT|TDIR)$/.test((error as NodeJS.ErrnoException).code ?? ""))
      return [];
    throw error;
  }
  return entries.flatMap(({ name }) => {
    if (name === "node_modules") return [];
    const path = `${folder}/${name}`;
    if (/\.(m?js|tsx?|css|html|json|bzl)$/.test(name)) return [path];
    // In the sandbox of a test a file is a link, so its name decides.
    return name.includes(".") ? [] : filesOf(path);
  });
}

/** The rows of the table "States" in the README of the kit: key and word. */
export function kitStates(): [string, string][] {
  const [, section = ""] = read("kit/README.md").split("\n## States\n");
  const [table = ""] = section.split("\n## ");
  return [...table.matchAll(/^\| `(\w+)` \| ([^|]+?) \|/gm)].map(
    ([, key = "", word = ""]) => [key, word],
  );
}
