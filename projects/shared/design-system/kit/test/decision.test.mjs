import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

const read = (path) =>
  readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const html = read("pages/decision.html");
const text = (markup) =>
  markup
    .replace(/<[^>]*>/g, " ")
    .replace(/\s+/g, " ")
    .trim();

test("the recommended option is the first one, and it has its word", () => {
  const options = html.match(/<article[\s\S]*?<\/article>/g).map((article) => ({
    letter: /data-option="(\w)"/.exec(article)[1],
    pick: /class="option pick"/.test(article),
    word: text(/<p class="pick-word">[\s\S]*?<\/p>/.exec(article)?.[0] ?? ""),
    name: text(/<h3>[\s\S]*?<\/h3>/.exec(article)[0]),
  }));
  assert.deepEqual(
    options.map(({ letter, pick, word }) => [letter, pick, word]),
    [
      ["A", true, "Recommended"],
      ["B", false, ""],
      ["C", false, ""],
    ],
  );

  // The bar has one button for each option, in the same order, and it writes
  // the name that the option shows.
  const buttons = html
    .match(/<button[^>]*data-option[^>]*>/g)
    .map((button) => ({
      name: `${/data-option="(\w)"/.exec(button)[1]} ${/value="([^"]*)"/.exec(button)[1]}`,
      primary: /class="btn primary"/.test(button),
    }));
  assert.deepEqual(
    buttons,
    options.map(({ name, pick }) => ({ name, primary: pick })),
  );
});

test("neither the page nor its script says that an answer arrived", () => {
  // The page has no way to know that.
  for (const file of ["pages/decision.html", "src/script/actionbar.js"])
    assert.doesNotMatch(read(file), /\b(?:sent|recorded|received)\b/i, file);
});
