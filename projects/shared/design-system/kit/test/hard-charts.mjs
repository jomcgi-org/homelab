// Tables that are hard to draw: long names, long numbers, gaps and lines that
// meet. The tests of the drawing and of the touch take each one.
import { KIT_CSS } from "./rules.mjs";

export const KIT_JS = KIT_CSS.replace(/css$/, "js");

/** A page with one chart. A row is [name, date or null, ...cells]. */
export const chartPage = (attributes, heads, rows) =>
  `<!doctype html><html lang="en"><meta charset="utf-8"><title>Chart</title>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="stylesheet" href="${KIT_CSS}"><script defer src="${KIT_JS}"></script>
  <body><main class="page"><figure class="figure">
  <table class="table" ${attributes}><caption>Planted</caption>
  <thead><tr><th>Day</th>${heads.map((head) => `<th ${head}</th>`).join("")}</tr></thead>
  <tbody>${rows
    .map(
      ([name, date, ...cells]) =>
        `<tr${date ? ` data-at="${date}"` : ""}><th>${name}</th>${cells.map((cell) => `<td>${cell}</td>`).join("")}</tr>`,
    )
    .join("")}</tbody></table></figure></main>`;
export const day = (number, ...cells) => [
  `${number} Dec`,
  `2026-12-${String(number).padStart(2, "0")}`,
  ...cells,
];

// The last value stands on the first of the other line, and the note on a peak.
export const HARD = {
  "two lines that end together": chartPage(
    'data-chart="line" data-focal="Now" data-target="30" data-target-label="target 30" data-note-at="3 Dec" data-note="cache key fixed"',
    ['data-label="now">Now', 'data-label="a year ago">Then'],
    [
      day(1, 12, 40),
      day(2, 31, 14),
      day(3, 48, 33),
      day(4, 9, 12),
      day(5, 29, 30),
      day(6, 28, 29),
    ],
  ),
  "long numbers in a line": chartPage(
    'data-chart="line"',
    [">Requests"],
    Array.from({ length: 28 }, (_, i) =>
      day(i + 1, (12_000 + ((i * 7919) % 4000)).toLocaleString("en")),
    ),
  ),
  "long numbers over columns": chartPage(
    'data-chart="bars" data-focal-at="7 Dec"',
    [">Requests"],
    Array.from({ length: 14 }, (_, i) =>
      day(i + 1, (900 + ((i * 7919) % 14_000)).toLocaleString("en")),
    ),
  ),
  "long numbers in pairs": chartPage(
    'data-chart="paired" data-focal="Now" data-focal-at="8 Dec"',
    [
      'data-label="this week 148,220">Now',
      'data-label="last week 125,904">Then',
    ],
    Array.from({ length: 14 }, (_, i) =>
      day(
        i + 1,
        i === 4 ? "none" : (900 + ((i * 7919) % 14_000)).toLocaleString("en"),
        (900 + ((i * 7919 + 5200) % 14_000)).toLocaleString("en"),
      ),
    ),
  ),
  "ranked bars with long names": chartPage(
    'data-chart="hbars" data-focal="Conflicts on the one lock file that each service of the repository shares" data-unit="queue hours"',
    [">Hours"],
    [
      [
        "Conflicts on the one lock file that each service of the repository shares",
        null,
        "12,345.67",
      ],
      ["a/path/with/no/space/that/is/longer/than/a/phone.test.mjs", null, 7100],
      ["Rebases after a merge to the main branch", null, "no data"],
      ["Other", null, 0],
    ],
  ),
  "seven panels with long names": chartPage(
    'data-chart="multiples" data-focal="Review" data-unit="minutes"',
    [
      "Claim",
      "Wait for a free reviewer now",
      "Build",
      "Review",
      "Integration tests",
      "Merge queue",
      "Land and tell the owner",
    ].map((name) => `data-label="${name}">${name}`),
    [
      ["1 December", null, 31, 40, "1,210.5", 800, "no data", 0, 64],
      ["2 December", null, 42, "none", "900", 760, "no data", 0, 53],
      ["3 December", null, 42, 90, "1,100", "–", "80", 0, "no data"],
      ["4 December", null, 31, 70, "1,040", 610, "no data", 0, "no data"],
      ["5 December", null, 53, 60, "1,345.25", 540, "75", 0, "no data"],
    ],
  ),
  "numbers under zero": chartPage(
    'data-chart="line"',
    [">Change"],
    [day(1, "−4"), day(2, "2"), day(3, "−12"), day(4, "7%")],
  ),
  "a long name over columns": chartPage(
    'data-chart="bars"',
    [">Time in the merge queue"],
    ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"].map((name, i) => [
      name,
      null,
      [24, 27, 31, 18, 22, 12, 9][i],
    ]),
  ),
  "a long name of a line": chartPage(
    'data-chart="line"',
    [">Median review rounds"],
    [2.6, 2.1, 1.9, 2.4, 1.7, 1.4].map((value, i) => day(i + 1, value)),
  ),
  "long names in pairs": chartPage(
    'data-chart="paired" data-focal="Rounds in the last week"',
    [
      'data-label="last week">Rounds in the last week',
      'data-label="before">Rounds of a week before',
    ],
    ["Mon", "Tue", "Tuesday after the long night", "Thu", "Fri"].map(
      (name, i) => [name, null, 24 - 3 * i, 12 + 2 * i],
    ),
  ),
  "a long row name in panels": chartPage(
    'data-chart="multiples"',
    ["Claim", "Build", "Review"].map((name) => `data-label="${name}">${name}`),
    ["Mon", "Tue", "Tuesday after the long night", "Thu", "Fri"].map(
      (name, i) => [name, null, 4 + i, 9 - i, 12 + (i % 2)],
    ),
  ),
};
