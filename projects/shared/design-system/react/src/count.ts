// The roll of a number at the Plotted level: Count in kit/src/script/plotted.js.
// Change a time or a rule there first.
import type { RefCallback } from "react";
import { draw, useOnce, wasSeen } from "./draw.ts";
import type { Pace, Stroke } from "./strokes.ts";

/** A number rolls in this time, and the next one starts a little later, in ms. */
const TIME = 700;
const STEP = 60;
/** The last number that starts later than the one before. */
const LAST = 5;

/** The numbers that roll: one of `Stats`, and one in text. */
const NUMBER = ".stat .value, [data-roll] > span";
/** The words that a number stands in. Its numbers start one after the other. */
const WORDS = ".stats, h1, .claim, p";

/** When a number starts after the first one of its words, in ms. */
function startOf(value: HTMLElement) {
  const all = [...(value.closest(WORDS)?.querySelectorAll(NUMBER) ?? [value])];
  const own = all.filter(
    (each) => !each.matches(".roll") && !each.childElementCount,
  );
  return Math.min(own.indexOf(value), LAST) * STEP;
}

/** The helper that shows the roll in the place of a number, and its strokes. It
 * has no text: the CSS of the kit writes its digits. */
function rollOf(value: HTMLElement, start: number, { fast, out }: Pace) {
  const roll = document.createElement(value.localName);
  // The class of the number gives the helper its place and its type.
  roll.className = `${value.className} roll`.trim();
  roll.setAttribute("aria-hidden", "true");
  let turns = 0;
  const digits: Stroke[] = [];
  for (const part of value.textContent.trim().match(/\d|\D+/g) ?? []) {
    const strip = document.createElement("span");
    strip.dataset.text = part;
    roll.append(strip);
    if (!/\d/.test(part)) continue;
    // A later digit turns more often, as on a counter.
    const steps = Number(part) + 10 * Math.min(2, turns);
    turns += 1;
    if (!steps) continue;
    strip.dataset.way = Array.from({ length: steps }, (_, i) => i % 10).join(
      "\n",
    );
    digits.push({
      mark: strip,
      frames: { transform: [`translateY(${steps * 100}%)`, "none"] },
      time: TIME,
      delay: start,
      easing: out,
    });
  }
  const strokes: Stroke[] = [
    // The number stays in the page, and does not show for this time.
    { mark: value, frames: { opacity: [0, 0] }, time: start + TIME },
    { mark: roll, frames: { opacity: [0, 1] }, time: fast, delay: start },
    ...digits,
  ];
  return { roll, strokes };
}

/** Rolls the digits of a number once. */
export function useCount<E extends HTMLElement>(): RefCallback<E> {
  return useOnce((value, pace, built, finish) => {
    // A `Count` in a number of `Stats` rolls alone.
    const isNumber = !value.childElementCount && /\d/.test(value.textContent);
    // The number is in the markup, so the reader can have seen it.
    if (!isNumber || (built && wasSeen(value))) {
      finish();
      return undefined;
    }
    const { roll, strokes } = rollOf(value, startOf(value), pace);
    value.after(roll);
    const stop = draw(
      value,
      () => strokes,
      pace,
      () => {
        roll.remove();
        finish();
      },
      true,
    );
    return () => {
      stop();
      roll.remove();
    };
  });
}
