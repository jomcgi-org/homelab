import { useId, useState, type FormEvent, type ReactNode } from "react";
import {
  api,
  type Mode,
  type Owner,
  type Status,
  type Task,
  type TaskFields,
} from "../api";
import {
  impactNames,
  isOpen,
  localMinute,
  modeNames,
  ownerNames,
  parsePounds,
  poundsText,
  statusNames,
  urgencyNames,
} from "../format";
import { useData, useStore } from "../store";
import { TaskState } from "./TaskRow";
import { Segmented, Sheet } from "./ui";

/** The form holds text, as the person types it. */
type Form = { [K in keyof TaskFields]: string };

const formOf = (task?: Task): Form => ({
  title: task?.title ?? "",
  description: task?.description ?? "",
  areaId: task?.areaId ?? "",
  status: task?.status ?? "todo",
  owner: task?.owner ?? "either",
  executionMode: task?.executionMode ?? "diy",
  urgency: String(task?.urgency ?? 2),
  impact: String(task?.impact ?? 2),
  effortMinutes: task?.effortMinutes?.toString() ?? "",
  costMinPence: poundsText(task?.costMinPence ?? null),
  costMaxPence: poundsText(task?.costMaxPence ?? null),
  actualCostPence: poundsText(task?.actualCostPence ?? null),
  dueDate: task?.dueDate ?? "",
  targetDate: task?.targetDate ?? "",
  remindAt: task?.remindAt ? localMinute(task.remindAt) : "",
  recurrenceDays: task?.recurrenceDays?.toString() ?? "",
  blockedById: task?.blockedById ?? "",
});

const wholeNumber = (text: string, name: string): number | null => {
  if (text.trim() === "") return null;
  if (!/^\d+$/.test(text.trim()))
    throw new Error(`${name} must be a whole number`);
  return Number(text);
};

/** The fields that differ from what the person opened. */
export function changesOf(before: Form, now: Form): Partial<TaskFields> {
  const fields: TaskFields = {
    title: now.title.trim(),
    description: now.description,
    areaId: now.areaId || null,
    status: now.status as Status,
    owner: now.owner as Owner,
    executionMode: now.executionMode as Mode,
    urgency: Number(now.urgency),
    impact: Number(now.impact),
    effortMinutes: wholeNumber(now.effortMinutes, "The time"),
    costMinPence: parsePounds(now.costMinPence),
    costMaxPence: parsePounds(now.costMaxPence),
    actualCostPence: parsePounds(now.actualCostPence),
    dueDate: now.dueDate || null,
    targetDate: now.targetDate || null,
    remindAt: now.remindAt ? new Date(now.remindAt).toISOString() : null,
    recurrenceDays: wholeNumber(now.recurrenceDays, "The repeat"),
    blockedById: now.blockedById || null,
  };
  return Object.fromEntries(
    Object.entries(fields).filter(
      ([key]) => before[key as keyof Form] !== now[key as keyof Form],
    ),
  );
}

const choices = <T extends string>(names: Record<T, string>) =>
  (Object.entries(names) as [T, string][]).map(([value, name]) => ({
    value,
    name,
  }));
const steps = (names: string[]) =>
  names.slice(1).map((name, i) => ({ value: String(i + 1), name }));

const effortPresets = [
  [15, "15 min"],
  [30, "30 min"],
  [60, "1 h"],
  [120, "2 h"],
  [240, "Half day"],
  [480, "Day"],
] as const;
const repeatPresets = [
  [7, "Week"],
  [14, "2 weeks"],
  [30, "Month"],
  [91, "Quarter"],
  [365, "Year"],
] as const;

export function TaskEditor({
  id,
  onClose,
}: {
  id: string;
  onClose: () => void;
}) {
  const { tasks } = useData();
  const task = tasks.find((t) => t.id === id);
  if (id !== "new" && !task)
    return (
      <Sheet title="Task not found" onClose={onClose} light>
        <p>This task does not exist. Someone may have deleted it.</p>
      </Sheet>
    );
  return <Editor task={task} onClose={onClose} />;
}

function Editor({
  task,
  onClose,
}: {
  task: Task | undefined;
  onClose: () => void;
}) {
  const { areas, tasks } = useData();
  const { run } = useStore();
  const [before] = useState(() => formOf(task));
  const [form, setForm] = useState(before);
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState(false);

  const set = (key: keyof Form) => (value: string) =>
    setForm((old) => ({ ...old, [key]: value }));
  const input = (key: keyof Form) => ({
    value: form[key],
    onChange: (event: { target: { value: string } }) =>
      set(key)(event.target.value),
  });

  const act = async (change: () => Promise<unknown>, done: string) => {
    setBusy(true);
    setProblem("");
    let failure = "";
    const ok = await run(
      () =>
        change().catch((error: unknown) => {
          failure = error instanceof Error ? error.message : String(error);
          throw error;
        }),
      done,
    );
    setBusy(false);
    if (ok) onClose();
    else setProblem(failure);
  };

  /** null: the form has a problem, and the person sees it. */
  const readChanges = (): Partial<TaskFields> | null => {
    try {
      const changes = changesOf(before, form);
      if (form.title.trim()) return changes;
      setProblem("The task needs a title");
    } catch (error) {
      setProblem(error instanceof Error ? error.message : String(error));
    }
    return null;
  };

  const save = (event: FormEvent) => {
    event.preventDefault();
    const changes = readChanges();
    if (!changes) return;
    if (Object.keys(changes).length === 0) {
      onClose();
      return;
    }
    void act(
      () => (task ? api.updateTask(task.id, changes) : api.createTask(changes)),
      `${task ? "Saved" : "Added"} “${form.title.trim()}”`,
    );
  };

  const complete = (open: Task) => {
    const changes = readChanges();
    if (!changes) return;
    // The button decides the status, not the field.
    const { status: _, ...fields } = changes;
    void act(
      () => api.completeTask(open.id, fields),
      `Completed “${form.title.trim()}”`,
    );
  };

  const blockers = tasks
    .filter(
      (t) => t.id !== task?.id && (isOpen(t) || t.id === task?.blockedById),
    )
    .sort((a, b) => a.title.localeCompare(b.title));

  return (
    <Sheet title={task ? "Edit task" : "New task"} onClose={onClose}>
      <form className="editor" onSubmit={save} noValidate>
        {task && (
          <p className="task-facts">
            <TaskState task={task} />
          </p>
        )}
        <Field label="Title">
          {(id) => (
            <input
              id={id}
              type="text"
              maxLength={200}
              required
              {...input("title")}
            />
          )}
        </Field>
        <div className="pair">
          <Field label="Area">
            {(id) => (
              <select id={id} {...input("areaId")}>
                <option value="">No area</option>
                {areas.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.name}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label="Status">
            {(id) => (
              <select id={id} {...input("status")}>
                {choices(statusNames).map((s) => (
                  <option key={s.value} value={s.value}>
                    {s.name}
                  </option>
                ))}
              </select>
            )}
          </Field>
        </div>
        <Segmented
          label="Owner"
          options={choices(ownerNames)}
          value={form.owner as Owner}
          onChange={set("owner")}
        />
        <Segmented
          label="How"
          options={choices(modeNames)}
          value={form.executionMode as Mode}
          onChange={set("executionMode")}
        />
        <Segmented
          label="Urgency"
          options={steps(urgencyNames)}
          value={form.urgency}
          onChange={set("urgency")}
        />
        <Segmented
          label="Impact"
          options={steps(impactNames)}
          value={form.impact}
          onChange={set("impact")}
        />
        {task && isOpen(task) && <Score task={task} />}

        <PresetNumber
          label="Time in minutes"
          presets={effortPresets}
          value={form.effortMinutes}
          onChange={set("effortMinutes")}
        />
        <div className="triple">
          <Field label="Lowest cost (£)">
            {(id) => (
              <input
                id={id}
                type="text"
                inputMode="decimal"
                {...input("costMinPence")}
              />
            )}
          </Field>
          <Field label="Highest cost (£)">
            {(id) => (
              <input
                id={id}
                type="text"
                inputMode="decimal"
                {...input("costMaxPence")}
              />
            )}
          </Field>
          <Field label="Actual cost (£)">
            {(id) => (
              <input
                id={id}
                type="text"
                inputMode="decimal"
                {...input("actualCostPence")}
              />
            )}
          </Field>
        </div>
        <div className="triple">
          <Field label="Due date">
            {(id) => <input id={id} type="date" {...input("dueDate")} />}
          </Field>
          <Field label="Target date">
            {(id) => <input id={id} type="date" {...input("targetDate")} />}
          </Field>
          <Field label="Reminder">
            {(id) => (
              <input id={id} type="datetime-local" {...input("remindAt")} />
            )}
          </Field>
        </div>
        <PresetNumber
          label="Repeat after days"
          presets={repeatPresets}
          value={form.recurrenceDays}
          onChange={set("recurrenceDays")}
        />
        <Field label="Blocked by">
          {(id) => (
            <select id={id} {...input("blockedById")}>
              <option value="">Nothing</option>
              {blockers.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.title}
                </option>
              ))}
            </select>
          )}
        </Field>
        <Field label="Notes">
          {(id) => <textarea id={id} rows={5} {...input("description")} />}
        </Field>

        <div className="editor-foot">
          {problem && (
            <p className="state bad" role="alert">
              <span aria-hidden="true">■</span> Not saved. {problem}
            </p>
          )}
          <div className="buttons">
            <button type="submit" className="primary" disabled={busy}>
              {task ? "Save" : "Add task"}
            </button>
            {task && isOpen(task) && (
              <button
                type="button"
                disabled={busy}
                onClick={() => complete(task)}
              >
                Complete
              </button>
            )}
            {task && (
              <button
                type="button"
                className="last"
                disabled={busy}
                onClick={() =>
                  void act(
                    () => api.deleteTask(task.id),
                    `Deleted “${task.title}”`,
                  )
                }
              >
                Delete
              </button>
            )}
          </div>
        </div>
      </form>
    </Sheet>
  );
}

function Field({
  label,
  children,
}: {
  label: string;
  children: (id: string) => ReactNode;
}) {
  const id = useId();
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {children(id)}
    </div>
  );
}

function PresetNumber({
  label,
  presets,
  value,
  onChange,
}: {
  label: string;
  presets: readonly (readonly [number, string])[];
  value: string;
  onChange: (value: string) => void;
}) {
  const id = useId();
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <div className="presets">
        <input
          id={id}
          type="text"
          inputMode="numeric"
          value={value}
          onChange={(event) => onChange(event.target.value)}
        />
        {presets.map(([number, name]) => (
          <button
            key={number}
            type="button"
            aria-pressed={value === String(number)}
            onClick={() =>
              onChange(value === String(number) ? "" : String(number))
            }
          >
            {name}
          </button>
        ))}
      </div>
    </div>
  );
}

/** The sum behind the priority number. */
function Score({ task }: { task: Task }) {
  return (
    <details className="score">
      <summary>Priority {task.priorityScore} of 100</summary>
      <table>
        <tbody>
          {task.priorityReasons.map((reason) => (
            <tr key={reason.label}>
              <th scope="row">{reason.label}</th>
              <td>
                {reason.points < 0 ? "−" : "+"}
                {Math.abs(reason.points)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </details>
  );
}
