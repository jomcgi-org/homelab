// The parts of the tests: the plain markup of the kit, and the same as React.
import { type Fact, Foot, State } from "../src/index.ts";
import type { StateKey } from "../src/states.ts";

export const stateMarkup = (key: string, word: string) =>
  `<span class="state" data-state="${key}">${word}</span>`;

export const FOOT_MARKUP =
  '<footer class="foot"><dl class="prov">' +
  '<div><dt>Source</dt><dd><a href="#runs">The list of runs</a></dd></div>' +
  "<div><dt>Metric</dt><dd>Runs that ended, of 1,204 started</dd></div>" +
  '<div><dt>As of</dt><dd><time datetime="2026-12-22">22 December 2026</time></dd></div>' +
  "<div><dt>Author</dt><dd>Night crew</dd></div>" +
  "</dl></footer>";

export const FACTS: Fact[] = [
  { name: "Source", value: <a href="#runs">The list of runs</a> },
  { name: "Metric", value: "Runs that ended, of 1,204 started" },
  {
    name: "As of",
    value: <time dateTime="2026-12-22">22 December 2026</time>,
  },
  { name: "Author", value: "Night crew" },
];

/** A page has each state in a line of its own, then the Foot. */
export const plainParts = (states: [string, string][]) =>
  states.map((state) => `<div>${stateMarkup(...state)}</div>`).join("") +
  FOOT_MARKUP;

export const ReactParts = ({ states }: { states: StateKey[] }) => (
  <>
    {states.map((state) => (
      <div key={state}>
        <State state={state} />
      </div>
    ))}
    <Foot facts={FACTS} />
  </>
);
