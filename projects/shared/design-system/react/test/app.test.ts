import { fileURLToPath } from "node:url";
import { build, type Rollup } from "vite";
import { expect, test } from "vitest";
import { read } from "./files.ts";

test("a Vite app takes the parts and their look with one import", async () => {
  const { output } = (await build({
    root: fileURLToPath(new URL("app", import.meta.url)),
    configFile: false,
    logLevel: "error",
    build: { write: false, minify: false, cssMinify: false },
  })) as Rollup.RollupOutput;
  const text = (type: string) =>
    output
      .filter(({ fileName }) => fileName.endsWith(type))
      .map((file) => String(file.type === "chunk" ? file.code : file.source))
      .join("");
  expect(text(".js")).toContain("In review");
  expect(text(".css")).toContain('.state[data-state="review"]');
  expect(text(".css")).toContain(".prov dd > a");
  expect(text(".css")).toContain(".sheet[open]");
  expect(read("react/test/app/main.tsx")).not.toContain(".css");
});
