import { useMemo, useState } from "react";
import type { Mode, Owner, Task } from "../api";
import { TaskList } from "../components/TaskRow";
import { Segmented } from "../components/ui";
import { costRange, count, isOpen, modeNames } from "../format";
import { useSheet } from "../router";
import { useData } from "../store";

export const quickFilters = {
  quick: {
    name: "Quick wins ≤ 1 h",
    test: (t: Task) => t.effortMinutes !== null && t.effortMinutes <= 60,
  },
  cheap: {
    name: "Under £100",
    test: (t: Task) => {
      const cost = costRange(t);
      return cost !== null && cost[1] < 100_00;
    },
  },
  urgent: { name: "Urgent", test: (t: Task) => t.urgency === 4 },
  overdue: { name: "Overdue", test: (t: Task) => t.overdue },
  inbox: { name: "Inbox", test: (t: Task) => t.status === "inbox" },
} satisfies Record<string, { name: string; test: (t: Task) => boolean }>;
type QuickFilter = keyof typeof quickFilters;

/** A task without the value goes last in each order. */
export const sorts = {
  priority: {
    name: "Smart priority",
    key: (t: Task) => -t.priorityScore,
  },
  urgency: { name: "Urgency", key: (t: Task) => -t.urgency },
  due: {
    name: "Due date",
    key: (t: Task) =>
      t.dueDate || t.targetDate
        ? Date.parse((t.dueDate ?? t.targetDate)!)
        : Infinity,
  },
  cost: { name: "Cost", key: (t: Task) => costRange(t)?.[1] ?? Infinity },
  effort: { name: "Time", key: (t: Task) => t.effortMinutes ?? Infinity },
} satisfies Record<string, { name: string; key: (t: Task) => number }>;
type Sort = keyof typeof sorts;

const compare = (a: number, b: number) => (a === b ? 0 : a < b ? -1 : 1);

export function Tasks() {
  const { tasks, areas } = useData();
  const sheet = useSheet("task");
  const [query, setQuery] = useState("");
  const [area, setArea] = useState("all");
  const [owner, setOwner] = useState<Owner | "all">("all");
  const [mode, setMode] = useState<Mode | "all">("all");
  const [quick, setQuick] = useState<ReadonlySet<QuickFilter>>(new Set());
  const [showDone, setShowDone] = useState(false);
  const [showArchived, setShowArchived] = useState(false);
  const [sort, setSort] = useState<Sort>("priority");

  const shown = useMemo(() => {
    const words = query.toLowerCase().split(/\s+/).filter(Boolean);
    return tasks
      .filter(
        (t) =>
          (isOpen(t) ||
            (showDone && t.status === "done") ||
            (showArchived && t.status === "archived")) &&
          (area === "all" || (t.areaId ?? "none") === area) &&
          // A task for both, or for either, is also Joe's and Anna's.
          (owner === "all" ||
            t.owner === owner ||
            (owner !== "both" &&
              (t.owner === "both" || t.owner === "either"))) &&
          (mode === "all" || t.executionMode === mode) &&
          [...quick].every((key) => quickFilters[key].test(t)) &&
          words.every((word) =>
            `${t.title} ${t.description} ${t.areaName}`
              .toLowerCase()
              .includes(word),
          ),
      )
      .sort(
        (a, b) =>
          compare(Number(!isOpen(a)), Number(!isOpen(b))) ||
          compare(sorts[sort].key(a), sorts[sort].key(b)) ||
          compare(-a.priorityScore, -b.priorityScore),
      );
  }, [tasks, query, area, owner, mode, quick, showDone, showArchived, sort]);

  const toggle = (key: QuickFilter) =>
    setQuick((old) => {
      const next = new Set(old);
      if (!next.delete(key)) next.add(key);
      return next;
    });

  return (
    <>
      <div className="lead">
        <h1>Tasks</h1>
        <button
          type="button"
          className="primary"
          onClick={() => sheet.open("new")}
        >
          New task
        </button>
      </div>
      <div className="filters" role="search">
        <label>
          <span>Search</span>
          <input
            type="search"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
          />
        </label>
        <label>
          <span>Area</span>
          <select
            value={area}
            onChange={(event) => setArea(event.target.value)}
          >
            <option value="all">All areas</option>
            {areas.map((a) => (
              <option key={a.id} value={a.id}>
                {a.name}
              </option>
            ))}
            <option value="none">No area</option>
          </select>
        </label>
        <label>
          <span>Mode</span>
          <select
            value={mode}
            onChange={(event) => setMode(event.target.value as Mode | "all")}
          >
            <option value="all">All modes</option>
            {Object.entries(modeNames).map(([value, name]) => (
              <option key={value} value={value}>
                {name}
              </option>
            ))}
          </select>
        </label>
        <label>
          <span>Sort by</span>
          <select
            value={sort}
            onChange={(event) => setSort(event.target.value as Sort)}
          >
            {Object.entries(sorts).map(([value, { name }]) => (
              <option key={value} value={value}>
                {name}
              </option>
            ))}
          </select>
        </label>
        <Segmented
          label="Owner"
          options={[
            { value: "all", name: "All" },
            { value: "joe", name: "Joe" },
            { value: "anna", name: "Anna" },
            { value: "both", name: "Both" },
          ]}
          value={owner}
          onChange={setOwner}
        />
      </div>
      <div className="chips" role="group" aria-label="Quick filters">
        {(Object.keys(quickFilters) as QuickFilter[]).map((key) => (
          <button
            key={key}
            type="button"
            aria-pressed={quick.has(key)}
            onClick={() => toggle(key)}
          >
            {quickFilters[key].name}
          </button>
        ))}
        <button
          type="button"
          aria-pressed={showDone}
          onClick={() => setShowDone(!showDone)}
        >
          Show done
        </button>
        <button
          type="button"
          aria-pressed={showArchived}
          onClick={() => setShowArchived(!showArchived)}
        >
          Show archived
        </button>
      </div>
      <p className="note" role="status">
        {count(shown.length, "task")}
      </p>
      <TaskList
        tasks={shown}
        label="Tasks"
        controls
        empty={
          tasks.length === 0
            ? "There are no tasks yet."
            : "No task matches these filters."
        }
      />
    </>
  );
}
