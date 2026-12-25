// Steps and Timeline.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { pageOf } from "./fixture.mjs";

const EVENTS = [
  [
    "2026-12-15",
    "Mon 15 Dec",
    "Review blocks only on harm",
    "The severity rule now blocks a pull request only if someone would be harmed.",
  ],
  [
    "2026-12-17",
    "Wed 17 Dec",
    "Lock file renders in the queue",
    "Conflicts stop at the source.",
  ],
  ["2026-12-19", "Fri 19 Dec", "Cache key fixed", "Hit rate 46% to 92%."],
];
const TIMELINE = pageOf(
  `<ol class="timeline">${EVENTS.map(
    ([day, date, title, text]) =>
      `<li><time datetime="${day}">${date}</time><h3>${title}</h3><p>${text}</p></li>`,
  ).join("")}</ol>`,
);

test("each state of a step has its own mark and its word", async () => {
  for (const width of [390, 1360]) {
    const tab = await openPage("explainer.html", { width });
    const steps = await tab.evaluate(() =>
      [...document.querySelectorAll(".steps > li")].map((e) => {
        const mark = getComputedStyle(e, "::before");
        const word = e.querySelector(".step-state");
        const { width, height } = word.getBoundingClientRect();
        return {
          state: e.dataset.state,
          word: width > 9 && height > 9 && word.innerText,
          // The form of the mark, with no colour of it.
          mark: [
            mark.backgroundColor === "rgba(0, 0, 0, 0)" ? "open" : "full",
            mark.borderTopStyle,
            mark.outlineStyle === "none" ? "one ring" : "two rings",
          ].join(),
          heavy: [e.querySelector("h3"), word].map(
            (part) => getComputedStyle(part).fontWeight,
          ),
        };
      }),
    );
    await tab.context().close();
    const light = ["400", "400"];
    const done = {
      state: "done",
      word: "Done",
      mark: "full,solid,one ring",
      heavy: light,
    };
    assert.deepEqual(steps, [
      done,
      done,
      done,
      {
        state: "now",
        word: "Now",
        mark: "open,solid,two rings",
        heavy: ["600", "600"],
      },
      {
        state: "next",
        word: "Next",
        mark: "open,dashed,one ring",
        heavy: light,
      },
    ]);
  }
});

test("a timeline shows a date, a title and a sentence on one spine", async () => {
  assert.deepEqual(await faultsOf(TIMELINE), []);
  const tab = await openPage(TIMELINE);
  const events = await tab.evaluate(() =>
    [...document.querySelectorAll(".timeline > li")].map((e) => {
      const { top, height } = e.getBoundingClientRect();
      const spine = getComputedStyle(e, "::after");
      const date = e.querySelector("time").getBoundingClientRect();
      return {
        text: [...e.children].map((part) => part.innerText),
        dot: date.top + date.height / 2,
        spine:
          spine.content === "none"
            ? null
            : [
                top + parseFloat(spine.top),
                top + height - parseFloat(spine.bottom),
              ],
      };
    }),
  );
  await tab.context().close();
  assert.deepEqual(
    events.map((event) => event.text),
    EVENTS.map(([, ...text]) => text),
  );
  // Each piece of the spine runs from its dot to the next one.
  events.forEach(({ dot, spine }, i) => {
    const next = events[i + 1]?.dot;
    if (!next) return assert.equal(spine, null);
    assert.ok(Math.abs(spine[0] - dot) < 1, `${spine} from ${dot}`);
    assert.ok(Math.abs(spine[1] - next) < 1, `${spine} to ${next}`);
  });
});
