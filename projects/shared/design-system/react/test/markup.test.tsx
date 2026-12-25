import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { Foot, State } from "../src/index.ts";
import { type StateKey, WORDS } from "../src/states.ts";
import { kitStates } from "./files.ts";
import { FACTS, FOOT_MARKUP, stateMarkup } from "./parts.tsx";

/** React writes the attribute `dateTime`. HTML reads both forms as one name. */
const render = (part: React.ReactNode) =>
  renderToStaticMarkup(part).replaceAll(" dateTime=", " datetime=");

test("the keys and the words are the table of the kit", () => {
  const table = kitStates();
  expect(table).toHaveLength(9);
  expect(Object.entries(WORDS)).toEqual(table);
});

test.each(kitStates())("State gives the markup of the kit: %s", (key, word) => {
  expect(render(<State state={key as StateKey} />)).toBe(
    stateMarkup(key, word),
  );
});

test("Foot gives the markup of the kit", () => {
  expect(render(<Foot facts={FACTS} />)).toBe(FOOT_MARKUP);
});

test("the root takes className, id and aria-*, and nothing else", () => {
  const given = {
    className: "mine",
    id: "one",
    "aria-label": "A name",
    // A caller without types can send these.
    style: { top: 0 },
    title: "No",
    "data-state": "failed",
    children: "Another word",
    onClick: () => {},
  };
  const root = 'id="one" aria-label="A name"';
  expect(render(<State {...given} state="queued" />)).toBe(
    `<span class="state mine" ${root} data-state="queued">Queued</span>`,
  );
  expect(render(<Foot {...given} facts={[]} />)).toBe(
    `<footer class="foot mine" ${root}><dl class="prov"></dl></footer>`,
  );
});

test("the types refuse a wrong key and another word", () => {
  // The type check fails when one of these lines compiles.
  // @ts-expect-error: no such state
  void (<State state="paused" />);
  // @ts-expect-error: the word comes from the kit
  void (<State state="queued">Waiting</State>);
  // @ts-expect-error: a state needs its key
  void (<State />);
});
