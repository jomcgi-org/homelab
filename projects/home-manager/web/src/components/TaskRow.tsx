import type { ReactNode } from "react";
import { api, type Status, type Task } from "../api";
import {
  costRange,
  count,
  dateLine,
  daysUntil,
  duration,
  everyName,
  isOpen,
  modeNames,
  moneyRange,
  ownerNames,
  statusNames,
  urgencyNames,
} from "../format";
import { useSheet } from "../router";
import { useStore } from "../store";
import { UrgencyMark } from "./ui";

export function CompleteButton({ task }: { task: Task }) {
  const { run } = useStore();
  const open = isOpen(task);
  return (
    <button
      type="button"
      className="tick"
      aria-label={open ? `Complete ${task.title}` : `Open ${task.title} again`}
      onClick={() =>
        void (open
          ? run(
              () => api.completeTask(task.id),
              task.recurrenceDays
                ? `Completed “${task.title}”. The next one is on the list`
                : `Completed “${task.title}”`,
            )
          : run(
              () => api.updateTask(task.id, { status: "todo" }),
              `Opened “${task.title}” again`,
            ))
      }
    >
      <svg viewBox="0 0 22 22" width="22" height="22" aria-hidden="true">
        <rect x="1" y="1" width="20" height="20" rx="2" />
        <path
          d="M5.5 11.5 9.5 15.5 17 7"
          className={open ? "tick-hint" : "tick-on"}
        />
      </svg>
    </button>
  );
}

/** Words for the state of a task that a reader must not miss. */
export function TaskState({ task }: { task: Task }) {
  return (
    <>
      {task.overdue && task.dueDate && (
        <span className="state bad">
          <span aria-hidden="true">▲</span> Overdue{" "}
          {count(-daysUntil(task.dueDate), "day")}
        </span>
      )}
      {task.blocked && (
        <span className="state warn">
          <span aria-hidden="true">■</span> Blocked by “{task.blockedByTitle}”
        </span>
      )}
      {!isOpen(task) && (
        <span className="state">{statusNames[task.status]}</span>
      )}
    </>
  );
}

/**
 * One task in a list. `controls` adds the inline status and urgency of the
 * Tasks page, and `actions` is any other control.
 */
export function TaskRow({
  task,
  controls = false,
  actions,
}: {
  task: Task;
  controls?: boolean;
  actions?: ReactNode;
}) {
  const sheet = useSheet("task");
  const { run } = useStore();
  const cost = costRange(task);
  const facts = [
    task.areaName,
    task.owner === "either" ? "" : ownerNames[task.owner],
    modeNames[task.executionMode],
    dateLine(task),
    task.recurrenceDays ? everyName(task.recurrenceDays) : "",
  ].filter(Boolean);
  return (
    <li className={controls ? "task with-controls" : "task"}>
      <CompleteButton task={task} />
      <div className="task-text">
        <button
          type="button"
          className="task-title"
          aria-haspopup="dialog"
          onClick={() => sheet.open(task.id)}
        >
          {task.title}
        </button>
        <p className="task-facts">
          <TaskState task={task} />
          {!controls && isOpen(task) && task.urgency >= 3 && (
            <UrgencyMark urgency={task.urgency} />
          )}
          <span>{facts.join(" · ")}</span>
        </p>
      </div>
      {controls && (
        <div className="task-controls">
          <div className="urgency-pick">
            <UrgencyGlyph urgency={task.urgency} />
            <select
              aria-label={`Urgency of ${task.title}`}
              value={task.urgency}
              onChange={(event) => {
                const urgency = Number(event.target.value);
                void run(
                  () => api.updateTask(task.id, { urgency }),
                  `“${task.title}” is now ${urgencyNames[urgency]}`,
                );
              }}
            >
              {[1, 2, 3, 4].map((u) => (
                <option key={u} value={u}>
                  {urgencyNames[u]}
                </option>
              ))}
            </select>
          </div>
          <div>
            <select
              aria-label={`Status of ${task.title}`}
              value={task.status}
              onChange={(event) => {
                const status = event.target.value as Status;
                void run(
                  () => api.updateTask(task.id, { status }),
                  `“${task.title}” is now ${statusNames[status]}`,
                );
              }}
            >
              {Object.entries(statusNames).map(([value, name]) => (
                <option key={value} value={value}>
                  {name}
                </option>
              ))}
            </select>
          </div>
        </div>
      )}
      <dl className="task-numbers">
        <div>
          <dt>Time</dt>
          <dd>
            {task.effortMinutes === null ? "–" : duration(task.effortMinutes)}
          </dd>
        </div>
        <div>
          <dt>Cost</dt>
          <dd>{cost ? moneyRange(...cost) : "–"}</dd>
        </div>
        <div>
          <dt>Priority</dt>
          <dd>{isOpen(task) ? task.priorityScore : "–"}</dd>
        </div>
      </dl>
      {actions && <div className="task-actions">{actions}</div>}
    </li>
  );
}

function UrgencyGlyph({ urgency }: { urgency: number }) {
  return (
    <span className="glyph-only" aria-hidden="true">
      <UrgencyMark urgency={urgency} />
    </span>
  );
}

export function TaskList({
  tasks,
  empty,
  label,
  controls,
  actions,
}: {
  tasks: Task[];
  empty: string;
  label: string;
  controls?: boolean;
  actions?: (task: Task) => ReactNode;
}) {
  if (tasks.length === 0) return <p className="empty">{empty}</p>;
  return (
    <ul className="tasks" aria-label={label}>
      {tasks.map((task) => (
        <TaskRow
          key={task.id}
          task={task}
          controls={controls ?? false}
          actions={actions?.(task)}
        />
      ))}
    </ul>
  );
}
