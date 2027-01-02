import { useMemo, useState } from "react";
import type { Task } from "../api";
import {
  MarkShape,
  ScatterPlot,
  scaleFor,
  xOf,
  type XAxis,
  type YAxis,
} from "../components/ScatterPlot";
import { TaskList } from "../components/TaskRow";
import { Segmented } from "../components/ui";
import { count, duration, isOpen, money } from "../format";
import { planWork, type Plan } from "../planner";
import { useSheet } from "../router";
import { useData } from "../store";

const hourOptions = [
  { value: "60", name: "1 h" },
  { value: "180", name: "3 h" },
  { value: "360", name: "6 h" },
  { value: "720", name: "12 h" },
  { value: "any", name: "Any" },
] as const;
const budgetOptions = [
  { value: "0", name: "£0" },
  { value: "5000", name: "£50" },
  { value: "20000", name: "£200" },
  { value: "100000", name: "£1000" },
  { value: "any", name: "Any" },
] as const;
const scales = {
  cost: [
    { value: "100", name: "£100" },
    { value: "1000", name: "£1000" },
    { value: "all", name: "All" },
  ],
  time: [
    { value: "3", name: "3 h" },
    { value: "12", name: "12 h" },
    { value: "all", name: "All" },
  ],
};
const limitOf = (value: string) => (value === "any" ? null : Number(value));

export function Prioritize() {
  const { tasks } = useData();
  const sheet = useSheet("task");
  const [xAxis, setXAxis] = useState<XAxis>("cost");
  const [yAxis, setYAxis] = useState<YAxis>("score");
  const [picked, setScale] = useState<string | null>(null);
  const [hours, setHours] = useState<string>("any");
  const [budget, setBudget] = useState<string>("any");

  const open = useMemo(() => tasks.filter(isOpen), [tasks]);
  const limited = hours !== "any" || budget !== "any";
  const plan = useMemo(
    () => planWork(tasks, { minutes: limitOf(hours), pence: limitOf(budget) }),
    [tasks, hours, budget],
  );
  const fits = useMemo(
    () => (limited ? new Set(plan.picks.map((t) => t.id)) : null),
    [limited, plan],
  );

  const scale =
    picked ??
    String(
      scaleFor(
        open,
        xAxis,
        scales[xAxis].flatMap(({ value }) =>
          value === "all" ? [] : [Number(value)],
        ),
      ) ?? "all",
    );
  const xMax = scale === "all" ? null : Number(scale);
  const noEstimate = open.filter((t) => xOf(t, xAxis) === null);
  const plotted = open.length - noEstimate.length;
  const beyond = open.filter(
    (t) => xMax !== null && (xOf(t, xAxis) ?? 0) > xMax,
  );
  const claim = claimOf(open, xAxis);

  return (
    <>
      <h1>Prioritize</h1>
      <figure className="figure">
        <figcaption>
          <h2>{claim}</h2>
        </figcaption>
        <div className="plot-controls">
          <Segmented
            label="Across"
            options={[
              { value: "cost", name: "Money (£)" },
              { value: "time", name: "Time (h)" },
            ]}
            value={xAxis}
            onChange={(axis) => {
              setXAxis(axis);
              setScale(null);
            }}
          />
          <Segmented
            label="Up"
            options={[
              { value: "score", name: "Priority" },
              { value: "urgency", name: "Urgency" },
            ]}
            value={yAxis}
            onChange={setYAxis}
          />
          <Segmented
            label="Scale to"
            options={scales[xAxis]}
            value={scale}
            onChange={setScale}
          />
        </div>
        {plotted === 0 ? (
          <p className="empty">
            No open task has {xAxis === "cost" ? "a cost" : "a time"} estimate.
            Add one to a task, or ask Claude to estimate them.
          </p>
        ) : (
          <>
            <ScatterPlot
              tasks={open}
              xAxis={xAxis}
              yAxis={yAxis}
              xMax={xMax}
              fits={fits}
              title={claim}
              onOpen={sheet.open}
            />
            <ul className="key" aria-label="Marks">
              <li>
                <Swatch kind="urgent" /> Urgent or overdue
              </li>
              <li>
                <Swatch kind="quick" /> Quick win, 1 h or less
              </li>
              <li>
                <Swatch kind="other" /> Other
              </li>
            </ul>
            <p className="source">
              {count(plotted, "open task")}. Priority is 0 to 100: urgency,
              impact, due date and quick wins add, and blocked work subtracts.
              {beyond.length > 0 &&
                ` ${count(beyond.length, "task is", "tasks are")} past the end of the scale.`}
            </p>
          </>
        )}
        {noEstimate.length > 0 && (
          <details>
            <summary>
              {count(noEstimate.length, "task has", "tasks have")} no{" "}
              {xAxis === "cost" ? "cost" : "time"} estimate
            </summary>
            <ul className="plain">
              {noEstimate.map((task) => (
                <li key={task.id}>
                  <button
                    type="button"
                    className="task-title"
                    onClick={() => sheet.open(task.id)}
                  >
                    {task.title}
                  </button>
                </li>
              ))}
            </ul>
          </details>
        )}
      </figure>

      <section>
        <h2>Weekend and budget planner</h2>
        <div className="plot-controls">
          <Segmented
            label="Time"
            options={hourOptions}
            value={hours as (typeof hourOptions)[number]["value"]}
            onChange={setHours}
          />
          <Segmented
            label="Budget"
            options={budgetOptions}
            value={budget as (typeof budgetOptions)[number]["value"]}
            onChange={setBudget}
          />
        </div>
        <p role="status">
          {plan.picks.length === 0
            ? "No ready task fits."
            : `${count(plan.picks.length, "task")}${limited ? " fit" : " ready"}${limited && plan.picks.length === 1 ? "s" : ""}: ${effortOf(plan)}${
                hours === "any" ? "" : ` of ${duration(Number(hours))}`
              } and ${costOf(plan)}${
                budget === "any" ? "" : ` of ${money(Number(budget))}`
              }.`}
        </p>
        <TaskList
          tasks={plan.picks}
          label="Best fit"
          empty="Choose more time or a larger budget."
        />
        <p className="note">
          The plan takes the highest sum of priority that fits, at the highest
          cost of each estimate. It leaves out blocked, waiting and contractor
          tasks.
          {!plan.exact &&
            " The list is too long to compare every mix, so a better one may exist."}
          {plan.unknown.length > 0 &&
            limited &&
            ` ${count(plan.unknown.length, "ready task has", "ready tasks have")} no estimate to plan with.`}
        </p>
      </section>
    </>
  );
}

function Swatch({ kind }: { kind: Parameters<typeof MarkShape>[0]["kind"] }) {
  return (
    <svg viewBox="0 0 18 18" width="18" height="18" aria-hidden="true">
      <MarkShape kind={kind} x={9} y={9} />
    </svg>
  );
}

/** A sum never hides that some tasks have no estimate. */
export function effortOf(plan: Plan): string {
  const missing = plan.unestimatedEffortCount;
  if (missing === plan.picks.length) return "no time estimates";
  return `${duration(plan.minutes)}${missing ? ` (+ ${missing} unestimated)` : ""}`;
}

export function costOf(plan: Plan): string {
  const missing = plan.unestimatedCostCount;
  if (missing === plan.picks.length) return "no cost estimates";
  return `up to ${money(plan.pence)}${missing ? ` (+ ${missing} unquoted)` : ""}`;
}

/** The finding that the plot opens with. */
function claimOf(open: Task[], axis: XAxis): string {
  const limit = axis === "cost" ? 100 : 1;
  const words = axis === "cost" ? "cost £100 or less" : "take 1 h or less";
  const important = open.filter((t) => t.priorityScore >= 50);
  const easy = important.filter((t) => {
    const x = xOf(t, axis);
    return x !== null && x <= limit;
  });
  if (important.length === 0)
    return "No open task has a priority of 50 or more";
  return `${easy.length} of ${count(important.length, "high-priority task")} ${words}`;
}
