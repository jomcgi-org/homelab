import { useState } from "react";
import { bundle } from "../bundle";
import { Contents } from "../parts/Contents";
import { Inline, Prose } from "../parts/Prose";
import { useArrival, type Route } from "../routes";
import type { ClinicalCalcEngine } from "../wasm/bridge";
import type { Calculator, RustItem } from "../wasm/types";
import { Architecture } from "./Architecture";

const PARTS = [
  ["architecture", "Architecture"],
  ["pipeline", "Verification pipeline"],
  ["wasm-abi", "WebAssembly interface"],
  ["rust", "Rust interface"],
  ["schema", "JSON Schemas"],
  ["new", "Add a calculator"],
] as const;

const reference = bundle.api_reference;
const ITEMS: RustItem[] = [
  ...reference.traits,
  ...reference.types,
  ...reference.functions,
  ...reference.constants,
];
const KINDS = [
  ["", "All"],
  ["trait", "Traits"],
  ["type", "Types"],
  ["function", "Functions"],
  ["constant", "Constants"],
] as const;

/** The architecture and the interfaces, for a developer. */
export default function ReferenceView({
  engine,
  route,
}: {
  engine: ClinicalCalcEngine;
  route: Route;
}) {
  const heading = useArrival(route);
  const abi = reference.wasm_abi;
  const steps = reference.add_calculator;
  return (
    <>
      <header className="intro">
        <h1 ref={heading} tabIndex={-1}>
          Rust API and architecture
        </h1>
        <p className="lede">
          The build reads this reference from the Rust source, so it names only
          items that exist.
        </p>
      </header>
      <Contents view="api" parts={PARTS} />

      <section id="architecture" tabIndex={-1} aria-labelledby="architecture-h">
        <h2 id="architecture-h">Architecture</h2>
        <Architecture />
      </section>

      <section id="pipeline" tabIndex={-1} aria-labelledby="pipeline-h">
        <h2 id="pipeline-h">Verification pipeline</h2>
        <table className="stack" aria-labelledby="pipeline-h">
          <thead>
            <tr>
              <th scope="col">Stage</th>
              <th scope="col">What happens</th>
              <th scope="col">Where</th>
            </tr>
          </thead>
          <tbody>
            {reference.pipeline.map((stage) => (
              <tr key={stage.name}>
                <th scope="row">{stage.name}</th>
                <td>{stage.description}</td>
                <td>
                  <code>{stage.location}</code>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>

      <section id="wasm-abi" tabIndex={-1} aria-labelledby="wasm-h">
        <h2 id="wasm-h">WebAssembly interface</h2>
        <p className="prose">
          Interface version <span className="number">{abi.api_version}</span>. A
          request has at most{" "}
          <span className="number">
            {abi.max_input_bytes.toLocaleString("en-GB")}
          </span>{" "}
          bytes.
        </p>
        <h3>Calling convention</h3>
        <ol className="prose">
          {abi.calling_convention.map((rule) => (
            <li key={rule}>
              <Inline text={rule} />
            </li>
          ))}
        </ol>
        <h3 id="exports-h">Exported functions</h3>
        <Members label="exports-h" items={abi.exports} />
      </section>

      <RustReference />

      <section id="schema" tabIndex={-1} aria-labelledby="schema-h">
        <h2 id="schema-h">JSON Schemas</h2>
        <p className="prose">
          The schemas come from the running WebAssembly file, in JSON Schema
          2020-12.
        </p>
        {engine.catalog.calculators.map((calculator) => (
          <Schemas key={calculator.id} calculator={calculator} />
        ))}
      </section>

      <section id="new" tabIndex={-1} aria-labelledby="new-h">
        <h2 id="new-h">Add a calculator</h2>
        <ol className="steps">
          {steps.steps.map(({ title, instruction }) => (
            <li key={title}>
              <h3>{title}</h3>
              <p>
                <Inline text={instruction} />
              </p>
            </li>
          ))}
        </ol>
        <h3 id="example-h">Worked example</h3>
        <p className="prose">
          <code>{steps.example_path}</code> is a complete small calculator. CI
          compiles it and runs its tests.
        </p>
        <Code label="example-h" text={steps.example_code} />
      </section>
    </>
  );
}

function RustReference() {
  const [kind, setKind] = useState("");
  const [module, setModule] = useState("");
  const [search, setSearch] = useState("");
  const words = search.toLowerCase().split(/\s+/).filter(Boolean);
  const shown = ITEMS.filter((item) => {
    const own = ["struct", "enum", "type"].includes(item.kind)
      ? "type"
      : item.kind;
    const text = [item, ...item.members]
      .map(({ signature, docs }) => `${signature} ${docs}`)
      .join(" ")
      .toLowerCase();
    return (
      (kind === "" || kind === own) &&
      (module === "" || module === item.module) &&
      words.every((word) => text.includes(word))
    );
  });
  const chosen = reference.modules.find(({ name }) => name === module);
  return (
    <section id="rust" tabIndex={-1} aria-labelledby="rust-h">
      <h2 id="rust-h">Rust interface</h2>
      <fieldset className="field">
        <legend>Kind</legend>
        <div className="segments">
          {KINDS.map(([value, name]) => (
            <label key={value}>
              <input
                type="radio"
                name="kind"
                checked={kind === value}
                onChange={() => setKind(value)}
              />
              <span>{name}</span>
            </label>
          ))}
        </div>
      </fieldset>
      <div className="search">
        <div className="field">
          <label htmlFor="module">Module</label>
          <select
            id="module"
            value={module}
            onChange={(event) => setModule(event.target.value)}
          >
            <option value="">All modules</option>
            {reference.modules.map(({ name }) => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
          </select>
        </div>
        <div className="field">
          <label htmlFor="item-search">Search the interface</label>
          <input
            id="item-search"
            type="search"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
          />
        </div>
      </div>
      {chosen && (
        <div className="prose">
          <p>
            <code>{chosen.path}</code>
          </p>
          <Prose text={chosen.docs} />
        </div>
      )}
      <p className="note" role="status">
        {shown.length === 0
          ? "No item has these words."
          : `${shown.length} of ${ITEMS.length} public items`}
      </p>
      <ul className="rows">
        {shown.map((item) => (
          <li
            key={`${item.module}::${item.name}`}
            data-item={`${item.module}::${item.name}`}
          >
            <details open={item.kind === "trait"}>
              <summary>
                <code>{item.name}</code>{" "}
                <span className="note">
                  {item.kind} in {item.module}
                </span>
              </summary>
              <p>
                <code>{item.signature}</code>
              </p>
              <div className="prose">
                <Prose text={item.docs} />
              </div>
              {item.members.length > 0 && (
                <Members
                  name={`Members of ${item.name}`}
                  items={item.members}
                />
              )}
            </details>
          </li>
        ))}
      </ul>
    </section>
  );
}

/** Signatures with their rustdoc. */
function Members({
  items,
  label,
  name,
}: {
  items: Pick<RustItem, "signature" | "docs">[];
  label?: string;
  name?: string;
}) {
  return (
    <table className="stack members" aria-labelledby={label} aria-label={name}>
      <thead>
        <tr>
          <th scope="col">Signature</th>
          <th scope="col">Meaning</th>
        </tr>
      </thead>
      <tbody>
        {items.map(({ signature, docs }) => (
          <tr key={signature}>
            <th scope="row">
              <code>{signature}</code>
            </th>
            <td>
              <Prose text={docs} />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function Schemas({ calculator }: { calculator: Calculator }) {
  const [side, setSide] = useState<"input" | "output">("input");
  const id = `schema-${calculator.id}`;
  return (
    <>
      <h3 id={id}>{calculator.short_name}</h3>
      <fieldset className="field">
        <legend>Schema of {calculator.short_name}</legend>
        <div className="segments">
          {(["input", "output"] as const).map((value) => (
            <label key={value}>
              <input
                type="radio"
                name={id}
                checked={side === value}
                onChange={() => setSide(value)}
              />
              <span>{value === "input" ? "Request" : "Result"}</span>
            </label>
          ))}
        </div>
      </fieldset>
      <Code
        label={id}
        text={JSON.stringify(calculator.schema[side], null, 2)}
      />
    </>
  );
}

function Code({ label, text }: { label: string; text: string }) {
  return (
    <pre role="region" aria-labelledby={label} tabIndex={0}>
      <code>{text}</code>
    </pre>
  );
}
