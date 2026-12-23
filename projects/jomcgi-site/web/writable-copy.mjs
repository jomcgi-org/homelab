// Copies the built site so that a test can change it. cp keeps the mode, and
// Bazel outputs and remote inputs can be read-only.
import { chmod, cp, readdir, stat } from "node:fs/promises";
import { join } from "node:path";

export async function writableCopy(source, target) {
  await cp(source, target, { recursive: true, dereference: true });
  for (const entry of ["", ...(await readdir(target, { recursive: true }))]) {
    const path = join(target, entry);
    await chmod(path, (await stat(path)).isDirectory() ? 0o755 : 0o644);
  }
}
