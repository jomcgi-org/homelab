// The words of the data states: the ages, the causes and what the kit reads.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");
const { ageOf, spanOf, timeOf, CAUSES, NO_CAUSE } = new Function(
  "Kit",
  `${read("../src/script/part.js")}
  return { ageOf, spanOf, timeOf, CAUSES, NO_CAUSE };`,
)({ piece() {} });

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

test("each age has the words of its size, at both of its ends", () => {
  for (const [ms, words] of [
    [0, "<1 min old"],
    [MINUTE - 1, "<1 min old"],
    [MINUTE, "1 min old"],
    [12 * MINUTE, "12 min old"],
    [HOUR - 1, "59 min old"],
    [HOUR, "1 h old"],
    [3 * HOUR, "3 h old"],
    [48 * HOUR - 1, "47 h old"],
    [2 * DAY, "2 days old"],
    [12 * DAY, "12 days old"],
    [61 * DAY - 1, "60 days old"],
    [61 * DAY, "2 months old"],
    [160 * DAY, "5 months old"],
    [730 * DAY, "23 months old"],
    [731 * DAY, "2 years old"],
    [1100 * DAY, "3 years old"],
  ])
    assert.equal(ageOf(ms), words);
});

test("a span and a time have the forms of the README", () => {
  assert.equal(spanOf("PT15M"), 15 * MINUTE);
  assert.equal(spanOf("PT1H"), HOUR);
  assert.equal(spanOf("P7D"), 7 * DAY);
  for (const text of ["", "15", "15M", "P1H", "PT7D", "P7D "])
    assert.equal(spanOf(text), undefined, text);
  assert.equal(timeOf("2026-12-22T09:08Z"), Date.UTC(2026, 11, 22, 9, 8));
  assert.equal(timeOf("2026-12-22T10:08+01:00"), timeOf("2026-12-22T09:08Z"));
  assert.equal(timeOf("2026-12-22"), Date.UTC(2026, 11, 22));
  // A time with no zone is another moment on each device.
  for (const text of ["", "09:08", "22 Dec 2026", "2026-12-22T09:08"])
    assert.equal(timeOf(text), undefined, text);
  assert.equal(timeOf("2026-13-45"), undefined);
});

test("no sentence of a cause has a number or an error", () => {
  assert.equal(CAUSES.size, 5);
  for (const sentence of [...CAUSES.values(), NO_CAUSE])
    assert.doesNotMatch(sentence, /\d|error/i);
});
