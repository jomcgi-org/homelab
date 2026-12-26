import { useCallback, useEffect, useRef, useState } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Heading } from "@astryxdesign/core/Heading";
import { List, ListItem } from "@astryxdesign/core/List";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@astryxdesign/core/SegmentedControl";
import { Step, Stepper } from "@astryxdesign/core/Stepper";
import { Switch } from "@astryxdesign/core/Switch";
import { ToggleButton } from "@astryxdesign/core/ToggleButton";
import { Token } from "@astryxdesign/core/Token";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import { Shell } from "./Shell";
import {
  LifecycleDial,
  type DialControls,
  type DialState,
} from "./components/LifecycleDial";
import { LAYOUT, QUESTIONS } from "./factory-models/mock";
import specs from "./factory-models/specs.json";
import type {
  Counterexample,
  Model,
  Step as RunStep,
  Witness,
} from "./factory-models/types";
import "./factory-models/page.css";

const MODELS = specs as unknown as Model[];
const BY_ID = new Map(MODELS.map((model) => [model.id, model]));

/** A station, an infra spec or a hazard pack. A station whose layout name
 * ends in `?` has no model. */
interface Node {
  id: string;
  group: string;
  model?: Model;
}
const node = (name: string): Node => {
  if (name.endsWith("?")) return { id: name.slice(0, -1), group: "un" };
  const model = BY_ID.get(name);
  if (!model) throw new Error(`no model named ${name}`);
  return { id: name, group: model.g, model };
};
const STATIONS = LAYOUT.stations.map(node);
const INFRA = LAYOUT.infra.map(node);
const PACKS = LAYOUT.packs.map(node);
const NODES = new Map(
  [...STATIONS, ...INFRA, ...PACKS].map((item) => [item.id, item]),
);
const STANDS_ON: Readonly<Record<string, readonly string[]>> = LAYOUT.standsOn;

const KIND: Record<string, string> = {
  con: "connector spec",
  rev: "reviewer spec",
  sub: "substrate spec",
  pack: "hazard pack",
  un: "not modelled",
};
const count = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;
const modelled = STATIONS.filter((station) => station.model).length;
const TOTAL = {
  witnesses: MODELS.reduce((sum, model) => sum + model.W.length, 0),
  bugs: MODELS.reduce((sum, model) => sum + model.nb, 0),
  traces: MODELS.reduce((sum, model) => sum + model.T.length, 0),
};

/** A node's address: its name, with a hyphen for a space. */
const slug = (id: string) => id.replace(/ /g, "-");
const SLUGS = new Map([...NODES.keys()].map((id) => [slug(id), id]));

const EMPTY: DialState = {
  selected: null,
  mode: "happy",
  compare: false,
  witness: 0,
  bug: 0,
  step: 0,
  steps: 0,
  hasRun: false,
  playing: false,
  atEnd: false,
  station: null,
  modelled: false,
};

/** The steps two runs share after Init, matched by action name. */
function shared(witness: Witness, bug: Counterexample) {
  let n = 0;
  while (
    n + 1 < witness.steps.length &&
    n + 1 < bug.steps.length &&
    witness.steps[n + 1]!.a === bug.steps[n + 1]!.a
  )
    n++;
  return n;
}

/** What a step changed, one variable to a line. */
function Changes({ step }: { step: RunStep }) {
  if (!step.d) return <>sets {step.n} variables</>;
  return (
    <>
      {step.d.map(([name, before, after]) => (
        <span className="models-change" key={name}>
          {name}: {before} → {after}
        </span>
      ))}
      {step.m ? <span className="models-change">+{step.m} more</span> : null}
    </>
  );
}

function Mark({ group }: { group: string }) {
  return <i className="models-mark" data-group={group} aria-hidden="true" />;
}

/** A run as a list of steps. A press on a step moves the dial there. */
function Steps({
  label,
  steps,
  active,
  leaves,
  known,
  onStep,
}: {
  label: string;
  steps: readonly RunStep[];
  active: number;
  leaves?: number;
  known?: boolean;
  onStep: (index: number) => void;
}) {
  return (
    <Stepper
      activeStep={active}
      orientation="vertical"
      density="compact"
      label={label}
      onStepClick={onStep}
    >
      {steps.map((step, index) => (
        <Step
          key={index}
          step={index}
          label={step.a}
          status={leaves !== undefined && index >= leaves ? "error" : undefined}
          description={
            index === leaves
              ? known
                ? "Leaves the correct protocol here."
                : "The invariant fails here."
              : undefined
          }
        >
          <p className="models-changes">
            <Changes step={step} />
          </p>
        </Step>
      ))}
    </Stepper>
  );
}

/** The rows of one kind of node. A press opens the node's wheel. */
function Rows({
  title,
  nodes,
  onPick,
}: {
  title: string;
  nodes: readonly Node[];
  onPick: (id: string) => void;
}) {
  return (
    <section>
      <Heading level={3}>{title}</Heading>
      <List hasDividers>
        {nodes.map((item) => (
          <ListItem
            key={item.id}
            label={<span className="models-id">{item.id}</span>}
            startContent={<Mark group={item.group} />}
            description={
              item.model
                ? `${KIND[item.group]}: ${count(item.model.W.length, "witness run")}, ${count(item.model.T.length, "counterexample")}`
                : "Not modelled yet"
            }
            onClick={() => onPick(item.id)}
          />
        ))}
      </List>
    </section>
  );
}

/** Links to other nodes, by name. */
function Links({
  title,
  ids,
  onPick,
}: {
  title: string;
  ids: readonly string[];
  onPick: (id: string) => void;
}) {
  if (!ids.length) return null;
  return (
    <section>
      <Heading level={3}>{title}</Heading>
      <div className="models-tokens">
        {ids.map((id) => (
          <Token key={id} label={id} onClick={() => onPick(id)} />
        ))}
      </div>
    </section>
  );
}

/** The work-item lifecycle as a ring, and each model's own wheel. Unlisted:
 * the station order and the links are a mock (HOME-1811). */
export function FactoryModelsPage() {
  const dial = useRef<DialControls | null>(null);
  const stage = useRef<HTMLElement>(null);
  const [state, setState] = useState<DialState>(EMPTY);
  const [ticks, setTicks] = useState(true);
  // The Astryx Switch positions its thumb with a style attribute, which the
  // site CSP (style-src 'self') blocks in server HTML. Mount it after
  // hydration, where React applies the style through the CSSOM.
  const [hydrated, setHydrated] = useState(false);
  useEffect(() => setHydrated(true), []);
  const booted = useRef(false);

  const selected = state.selected ? NODES.get(state.selected) : undefined;
  const model = selected?.model;
  const witness = model?.W[state.witness];
  const bug = state.mode === "bug" ? model?.T[state.bug] : undefined;
  const run = state.compare ? undefined : (bug ?? witness);

  const address = selected
    ? slug(selected.id) + (bug ? `--${bug.bug}` : "")
    : "";
  // The address follows the selection. The first render leaves it alone, so
  // a deep link is still there to read.
  useEffect(() => {
    if (!booted.current) return;
    const here = window.location.hash.replace(/^#/, "");
    if (here !== address)
      window.history.replaceState(
        window.history.state,
        "",
        address
          ? `#${address}`
          : window.location.pathname + window.location.search,
      );
  }, [address]);
  useEffect(() => {
    const read = () => {
      const hash = window.location.hash.replace(/^#/, "");
      if (!/^[A-Za-z0-9_-]*$/.test(hash)) return;
      const [name = "", bugName] = hash.split("--");
      const id = SLUGS.get(name);
      const now = dial.current?.state();
      if (!id) {
        if (now?.selected) dial.current?.select(null);
        return;
      }
      const index = bugName
        ? (NODES.get(id)?.model?.T.findIndex((t) => t.bug === bugName) ?? -1)
        : -1;
      const sameBug =
        index >= 0 ? now?.mode === "bug" && now.bug === index : !bugName;
      if (now?.selected === id && sameBug) return;
      dial.current?.select(
        id,
        index >= 0 ? "bug" : "happy",
        Math.max(0, index),
      );
    };
    read();
    // A still frame for a picture: ?step=3.5, ?compare=1 or ?at=5.4 for the
    // work item's place in the overview. Read once, on arrival.
    const query = new URLSearchParams(window.location.search);
    const compare = query.get("compare") === "1";
    if (compare) dial.current?.setCompare(true);
    const still = query.get("step") ?? query.get("at");
    if (compare || (still !== null && Number.isFinite(Number(still))))
      dial.current?.still(Number(still ?? 0));
    booted.current = true;
    window.addEventListener("hashchange", read);
    return () => window.removeEventListener("hashchange", read);
  }, []);

  const pick = useCallback((id: string | null) => {
    dial.current?.select(id, "happy");
    // A pick from the list below brings the dial back into view.
    const top = stage.current?.getBoundingClientRect().top ?? 0;
    if (top < -40 || top > window.innerHeight * 0.5)
      stage.current?.scrollIntoView?.({
        block: "start",
        behavior: window.matchMedia("(prefers-reduced-motion: reduce)").matches
          ? "auto"
          : "smooth",
      });
  }, []);

  const neighbours = (() => {
    const index = selected ? STATIONS.indexOf(selected) : -1;
    if (index < 0) return null;
    const n = STATIONS.length;
    return {
      before: STATIONS[(index + n - 1) % n]!,
      after: STATIONS[(index + 1) % n]!,
    };
  })();
  const standsOn = selected ? (STANDS_ON[selected.id] ?? []) : [];
  const carries = selected
    ? Object.keys(STANDS_ON).filter((id) =>
        STANDS_ON[id]!.includes(selected.id),
      )
    : [];
  const station = state.station ? NODES.get(state.station) : undefined;
  const play = selected
    ? state.playing
      ? "Pause"
      : state.atEnd
        ? "Replay"
        : "Play"
    : state.playing
      ? "Pause"
      : state.atEnd
        ? "Replay the lifecycle"
        : state.station
          ? "Resume"
          : "Play the lifecycle";

  return (
    <Shell current="/factory">
      <div className="models">
        <header className="models-lead">
          <Heading level={1}>Models</Heading>
          <p className="commentary">
            One work item, from triage round to the next triage. {modelled} of{" "}
            {STATIONS.length} stations have a TLA+ model: a solid arc in the
            colour of its owner. A dashed arc has none. TLC checked{" "}
            {MODELS.length} models with {TOTAL.witnesses} witness runs and{" "}
            {TOTAL.bugs} bug configs, and found {TOTAL.traces} counterexamples.
          </p>
        </header>
        <div className="models-grid">
          <section className="models-stage" ref={stage} aria-label="Dial">
            <div className="models-bar">
              <div>
                <Heading level={2}>
                  {selected ? (
                    <span className="models-id">{selected.id}</span>
                  ) : (
                    "Whole lifecycle"
                  )}
                </Heading>
                <p className="models-kind">
                  {selected ? (
                    <>
                      <Mark group={selected.group} />
                      {KIND[selected.group]}
                    </>
                  ) : (
                    `${count(STATIONS.length, "station")}, ${count(INFRA.length, "infra spec")}, ${count(PACKS.length, "hazard pack")}`
                  )}
                </p>
              </div>
              {selected && (
                <Button
                  label="Overview"
                  variant="secondary"
                  onClick={() => pick(null)}
                />
              )}
            </div>
            <LifecycleDial
              models={MODELS}
              layout={LAYOUT}
              label="Lifecycle dial"
              controls={dial}
              onChange={setState}
              foot={
                neighbours ? (
                  <>
                    <Button
                      label={`‹ ${neighbours.before.id}`}
                      variant="ghost"
                      onClick={() => pick(neighbours.before.id)}
                    />
                    <Button
                      label={`${neighbours.after.id} ›`}
                      variant="ghost"
                      onClick={() => pick(neighbours.after.id)}
                    />
                  </>
                ) : selected ? (
                  <p className="models-kind">
                    {selected.model?.k ? "A hazard pack" : "An infra spec"},
                    inside the ring.
                  </p>
                ) : undefined
              }
            />
            <div className="models-transport">
              {(!selected || state.hasRun) && (
                <Button
                  label={play}
                  variant="primary"
                  onClick={() => dial.current?.togglePlay()}
                />
              )}
              {model && (
                <SegmentedControl
                  label="Run"
                  value={state.mode}
                  onChange={(mode) =>
                    dial.current?.setMode(mode === "bug" ? "bug" : "happy")
                  }
                >
                  <SegmentedControlItem value="happy" label="Happy path" />
                  <SegmentedControlItem
                    value="bug"
                    label={`Bugs · ${model.T.length}`}
                    isDisabled={!model.T.length}
                  />
                </SegmentedControl>
              )}
            </div>
            <div className="models-run">
              {!selected &&
                (station ? (
                  <p>
                    <span className="models-id">{station.id}</span>
                    {station.model
                      ? ` reaches ${station.model.W[0]!.goal}.`
                      : " is not modelled yet. Nothing checks this stretch."}
                  </p>
                ) : state.atEnd ? (
                  <p>
                    Loop closed. {modelled} of {STATIONS.length} stations
                    reached their goal; {STATIONS.length - modelled} stretches
                    have no model yet.
                  </p>
                ) : (
                  <p>
                    Press a station to open its model. Each tick outside the
                    ring is a bug config: a known way off the track.
                  </p>
                ))}
              {selected && !model && (
                <p>No model covers this stretch, so nothing here is checked.</p>
              )}
              {model && bug && (
                <>
                  <p>
                    <span className="models-id">{bug.bug}</span>
                    {bug.desc ? `: ${bug.desc}` : "."} It breaks{" "}
                    <span className="models-id">{bug.inv}</span> in{" "}
                    {count(bug.steps.length - 1, "step")}
                    {bug.dr ? `, off the protocol at step ${bug.div}` : ""}.
                  </p>
                  <div className="models-actions">
                    {state.bug + 1 < model.T.length && (
                      <Button
                        label="Next bug →"
                        variant="secondary"
                        onClick={() => dial.current?.setBug(state.bug + 1)}
                      />
                    )}
                    <Button
                      label="Back to happy path"
                      variant="secondary"
                      onClick={() => dial.current?.setMode("happy")}
                    />
                  </div>
                </>
              )}
              {model && !bug && witness && (
                <>
                  <p>
                    Goal: TLC must reach {witness.goal}. Config{" "}
                    <span className="models-id">{witness.w}</span> states it as
                    the negated property{" "}
                    <span className="models-id">{witness.inv}</span>, so the
                    stop TLC reports is the success signal.
                  </p>
                  {model.T.length > 0 && (
                    <div className="models-actions">
                      <Button
                        label="See how it breaks →"
                        variant="secondary"
                        onClick={() => dial.current?.setBug(0)}
                      />
                    </div>
                  )}
                </>
              )}
            </div>
            <ul className="models-key">
              <li>
                <Mark group="con" />
                connector
              </li>
              <li>
                <Mark group="rev" />
                reviewer
              </li>
              <li>
                <Mark group="sub" />
                substrate
              </li>
              <li>
                <Mark group="pack" />
                hazard pack
              </li>
              <li>
                <Mark group="un" />
                not modelled
              </li>
              <li>
                <Mark group="bug" />
                counterexample
              </li>
            </ul>
            <div className="models-ticks">
              {hydrated ? (
                <Switch
                  label="Show a tick for each bug config"
                  value={ticks}
                  onChange={(on) => {
                    setTicks(on);
                    dial.current?.setTicks(on);
                  }}
                />
              ) : null}
            </div>
            <VisuallyHidden>
              <span aria-live="polite">
                {selected
                  ? `${selected.id}, ${KIND[selected.group]}${
                      model
                        ? bug
                          ? `, counterexample ${bug.bug}${state.compare ? ", compared with the happy path" : ""}`
                          : `, happy path, goal: ${witness?.goal}`
                        : ""
                    }`
                  : "Whole lifecycle overview"}
              </span>
            </VisuallyHidden>
          </section>
          <div className="models-detail">
            {!selected && (
              <>
                <Rows
                  title={`Stations: ${modelled} of ${STATIONS.length} modelled`}
                  nodes={STATIONS}
                  onPick={pick}
                />
                <Rows title="Infra specs" nodes={INFRA} onPick={pick} />
                <Rows title="Hazard packs" nodes={PACKS} onPick={pick} />
              </>
            )}
            {selected && !model && (
              <section>
                <Heading level={3}>
                  What would a spec for {selected.id} check?
                </Heading>
                <List>
                  {(QUESTIONS[selected.id] ?? []).map((question) => (
                    <ListItem key={question} label={question} />
                  ))}
                </List>
                <p className="models-note commentary">
                  These questions are placeholders. A spec here adds an arc, a
                  witness and its first bug configs to the ring.
                </p>
              </section>
            )}
            {model && state.mode === "bug" && (
              <section>
                <Heading level={3}>
                  {count(model.T.length, "bug config")}
                </Heading>
                <div className="models-actions">
                  <ToggleButton
                    label="Compare with happy path"
                    isPressed={state.compare}
                    onPressedChange={(on) => dial.current?.setCompare(on)}
                  />
                </div>
                <List hasDividers>
                  {model.T.map((trace, index) => (
                    <ListItem
                      key={trace.bug}
                      label={<span className="models-id">{trace.bug}</span>}
                      description={
                        <span className="models-wrap">
                          {trace.desc ? `${trace.desc} ` : ""}Breaks {trace.inv}{" "}
                          in {count(trace.steps.length - 1, "step")}.
                        </span>
                      }
                      isSelected={index === state.bug}
                      onClick={() => dial.current?.setBug(index)}
                    />
                  ))}
                </List>
                {model.nb > model.T.length && (
                  <p className="models-note commentary">
                    {count(model.nb - model.T.length, "more bug config")} with
                    no exported trace.
                  </p>
                )}
              </section>
            )}
            {model && state.mode === "happy" && model.W.length > 1 && (
              <SegmentedControl
                label="Witness"
                value={String(state.witness)}
                onChange={(index) => dial.current?.setWitness(Number(index))}
              >
                {model.W.map((item, index) => (
                  <SegmentedControlItem
                    key={item.w}
                    value={String(index)}
                    label={item.w.replace(`${model.id}_`, "")}
                  />
                ))}
              </SegmentedControl>
            )}
            {model && run && (
              <section>
                <Heading level={3}>
                  {bug ? "Counterexample" : "Happy path"}:{" "}
                  {count(run.steps.length - 1, "step")}
                </Heading>
                <Steps
                  label={
                    bug ? `Steps of ${bug.bug}` : "Steps of the happy path"
                  }
                  steps={run.steps}
                  active={state.step}
                  leaves={bug?.div}
                  known={!!bug?.dr}
                  onStep={(index) => dial.current?.scrubTo(index)}
                />
              </section>
            )}
            {model && state.compare && witness && bug && (
              <section>
                <Heading level={3}>
                  The runs share {count(shared(witness, bug), "step")} after
                  Init
                </Heading>
                <div className="models-fork">
                  <List header="Happy path" listStyle="decimal" start={0}>
                    {witness.steps.map((step, index) => (
                      <ListItem key={index} label={step.a} />
                    ))}
                  </List>
                  <List header={bug.bug} listStyle="decimal" start={0}>
                    {bug.steps.map((step, index) => (
                      <ListItem
                        key={index}
                        label={step.a}
                        description={
                          index === bug.div
                            ? bug.dr
                              ? "Leaves the protocol"
                              : "The invariant fails"
                            : undefined
                        }
                      />
                    ))}
                  </List>
                </div>
              </section>
            )}
            {model && (
              <>
                <section>
                  <Heading level={3}>
                    {count(model.invs.length, "invariant")}
                  </Heading>
                  <div className="models-tokens">
                    {model.invs.map((invariant) => (
                      <Token
                        key={invariant}
                        label={invariant}
                        description={
                          model.T.some((trace) => trace.inv === invariant)
                            ? "A bug config breaks it"
                            : undefined
                        }
                      />
                    ))}
                  </div>
                </section>
                <Links title="Stands on" ids={standsOn} onPick={pick} />
                <Links title="Carries" ids={carries} onPick={pick} />
                <section>
                  <Heading level={3}>Source</Heading>
                  <p className="models-note">
                    <span className="models-id">{model.path}</span>:{" "}
                    {model.lines} lines, {count(model.vars, "variable")}.
                  </p>
                </section>
              </>
            )}
            {selected && !model && (
              <>
                <Links title="Stands on" ids={standsOn} onPick={pick} />
              </>
            )}
          </div>
        </div>
        <p className="models-source">
          Source: TLC 2.19 runs of the repo's specs, snapshot 2026-12-05;
          station order and chords are a mock.
        </p>
      </div>
    </Shell>
  );
}
