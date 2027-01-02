import { useState } from "react";
import { api, type Area, type Group } from "../api";
import { BarChart } from "../components/BarChart";
import { Segmented } from "../components/ui";
import { count, duration, roughMoney } from "../format";
import { useData, useStore } from "../store";

export function Budget() {
  const { summary, areas, loadedAt } = useData();
  const [by, setBy] = useState<"area" | "mode">("area");
  const groups = by === "area" ? summary.byArea : summary.byMode;
  const charted = groups
    .filter((g) => g.totals.estimatePence + g.totals.actualCostPence > 0)
    .sort((a, b) => b.totals.estimatePence - a.totals.estimatePence);
  const { estimatePence, actualCostPence } = summary.totals;
  const claim = charted[0]
    ? `${charted[0].name} takes ${roughMoney(charted[0].totals.estimatePence)} of the ${roughMoney(estimatePence)} estimate, and ${roughMoney(actualCostPence)} is spent`
    : "No task has a cost yet";
  return (
    <>
      <h1>Budget and areas</h1>
      <figure className="figure">
        <figcaption>
          <h2>{claim}</h2>
        </figcaption>
        <div className="plot-controls">
          <Segmented
            label="Group by"
            options={[
              { value: "area", name: "Area" },
              { value: "mode", name: "Mode" },
            ]}
            value={by}
            onChange={setBy}
          />
        </div>
        {charted.length === 0 ? (
          <p className="empty">
            Add a cost to a task, or ask Claude to estimate your list.
          </p>
        ) : (
          <BarChart groups={charted} title={claim} />
        )}
        <GroupTable groups={groups} by={by} />
        <p className="source">
          Estimated is the middle of each range, for open and done tasks. Left
          to do counts open tasks only. As of{" "}
          {loadedAt.toLocaleString("en-GB", {
            day: "numeric",
            month: "short",
            hour: "2-digit",
            minute: "2-digit",
          })}
          .
        </p>
      </figure>
      <section>
        <h2>Areas</h2>
        <ul className="areas">
          {areas.map((area) => (
            <AreaRow
              key={area.id}
              area={area}
              group={summary.byArea.find((g) => g.key === area.id)}
            />
          ))}
        </ul>
        <AddArea />
      </section>
    </>
  );
}

function GroupTable({ groups, by }: { groups: Group[]; by: "area" | "mode" }) {
  const spend = (g: Group) =>
    g.totals.costMaxPence === 0
      ? "–"
      : g.totals.costMinPence === g.totals.costMaxPence
        ? roughMoney(g.totals.costMaxPence)
        : `${roughMoney(g.totals.costMinPence)} to ${roughMoney(g.totals.costMaxPence)}`;
  return (
    <div
      className="scroll"
      tabIndex={0}
      role="region"
      aria-label="Budget table"
    >
      <table className="budget">
        <thead>
          <tr>
            <th scope="col">{by === "area" ? "Area" : "Mode"}</th>
            <th scope="col">Estimated</th>
            <th scope="col">Spent</th>
            <th scope="col">Left to do</th>
            <th scope="col">Time left</th>
            <th scope="col">Open</th>
          </tr>
        </thead>
        <tbody>
          {groups.map((g) => (
            <tr key={g.key || g.name}>
              <th scope="row">{g.name}</th>
              <td>{roughMoney(g.totals.estimatePence)}</td>
              <td>{roughMoney(g.totals.actualCostPence)}</td>
              <td>{spend(g)}</td>
              <td>
                {g.totals.effortMinutes === 0
                  ? "–"
                  : duration(g.totals.effortMinutes)}
              </td>
              <td>{g.open}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function AreaRow({ area, group }: { area: Area; group: Group | undefined }) {
  const { run } = useStore();
  const [name, setName] = useState<string | null>(null);
  const tasks = (group?.open ?? 0) + (group?.done ?? 0);
  if (name !== null)
    return (
      <li>
        <form
          onSubmit={async (event) => {
            event.preventDefault();
            if (
              name.trim() === area.name ||
              (await run(
                () => api.renameArea(area.id, name),
                `Renamed “${area.name}” to “${name.trim()}”`,
              ))
            )
              setName(null);
          }}
        >
          <input
            type="text"
            aria-label={`New name for ${area.name}`}
            maxLength={60}
            autoFocus
            value={name}
            onChange={(event) => setName(event.target.value)}
          />
          <button type="submit" disabled={!name.trim()}>
            Save
          </button>
          <button type="button" className="quiet" onClick={() => setName(null)}>
            Cancel
          </button>
        </form>
      </li>
    );
  return (
    <li>
      <p>
        {area.name} <span className="note">{count(tasks, "task")}</span>
      </p>
      <button
        type="button"
        aria-label={`Rename ${area.name}`}
        onClick={() => setName(area.name)}
      >
        Rename
      </button>
      <button
        type="button"
        aria-label={`Delete ${area.name}`}
        onClick={() =>
          void run(
            () => api.deleteArea(area.id),
            tasks > 0
              ? `Deleted “${area.name}”. ${count(tasks, "task")} now ${tasks === 1 ? "has" : "have"} no area`
              : `Deleted “${area.name}”`,
          )
        }
      >
        Delete
      </button>
    </li>
  );
}

function AddArea() {
  const { run } = useStore();
  const [name, setName] = useState("");
  return (
    <form
      className="add-area"
      onSubmit={async (event) => {
        event.preventDefault();
        if (await run(() => api.createArea(name), `Added “${name.trim()}”`))
          setName("");
      }}
    >
      <label htmlFor="new-area">New area</label>
      <input
        id="new-area"
        type="text"
        maxLength={60}
        value={name}
        onChange={(event) => setName(event.target.value)}
      />
      <button type="submit" disabled={!name.trim()}>
        Add area
      </button>
    </form>
  );
}
