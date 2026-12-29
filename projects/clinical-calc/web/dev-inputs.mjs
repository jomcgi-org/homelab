// Copies the files that Bazel makes into this folder, for a local Vite server.
// First build them: bazel build //projects/clinical-calc/web:inputs
// Usage: node dev-inputs.mjs [folder with the outputs of this package]
import { cpSync, existsSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const built = resolve(
  process.argv[2] ??
    join(here, "../../../bazel-bin/projects/clinical-calc/web"),
);
for (const path of ["public/licences", "src/generated"]) {
  if (!existsSync(join(built, path)))
    throw new Error(
      `${join(built, path)} is missing. Run: bazel build //projects/clinical-calc/web:inputs`,
    );
  cpSync(join(built, path), join(here, path), {
    recursive: true,
    dereference: true,
    force: true,
  });
}
console.log(`Copied the inputs from ${built}`);
