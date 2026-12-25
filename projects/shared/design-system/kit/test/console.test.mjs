import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

const html = readFileSync(
  new URL("../pages/console.html", import.meta.url),
  "utf8",
);
const rows = html
  .split('<li class="row"')
  .slice(1)
  .map((row) => ({
    id: /class="row-id">([^<]*)/.exec(row)[1].trim(),
    project: /^\s+data-project="(\w+)"/.exec(row)[1],
    asks: /^[^>]*data-needs="you"/.test(row),
    facts: /class="row-facts"\s*>([^<]*)/.exec(row)[1],
  }));

test("what a filter asks for is what the row shows", () => {
  assert.equal(rows.length, 22);
  assert.equal(new Set(rows.map(({ id }) => id)).size, rows.length);
  for (const { id, project, asks, facts } of rows) {
    assert.equal(project, id.split("-")[0], id);
    assert.equal(asks, /\bneeds you\b/.test(facts), id);
  }
  const projects = [...html.matchAll(/aria-pressed="\w+" value="(\w+)"/g)];
  assert.deepEqual(
    projects.map((match) => match[1]).sort(),
    [...new Set(rows.map(({ project }) => project))].sort(),
  );
});

test("the lede counts the rows that wait for the reader", () => {
  const waiting = rows.filter(({ asks }) => asks).length;
  assert.match(html, new RegExp(`<em>${waiting} items</em>\\s+wait for you`));
});

test("the rows of a stage and the rest in its last line add up", () => {
  const stages = html.split("<h3>").slice(1);
  const count = Object.fromEntries(
    stages.map((stage) => [
      stage.slice(0, stage.indexOf("</h3>")),
      stage.split('<li class="row"').length -
        1 +
        Number(/class="more">(\d+) more /.exec(stage)[1]),
    ]),
  );
  assert.deepEqual(Object.keys(count), [
    "Queue",
    "Running",
    "Review",
    "Merged today",
  ]);
  // The lede has the slots in use, and the stats have the merged PRs.
  assert.match(html, new RegExp(`<em>${count.Running} of 30</em>`));
  assert.match(
    html,
    new RegExp(
      `<dt>Merged today</dt>\\s*<dd class="value">${count["Merged today"]}</dd>`,
    ),
  );
});
