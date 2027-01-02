import type { Mode, Owner, Status, Task } from "./api";

export const statusNames: Record<Status, string> = {
  inbox: "Inbox",
  todo: "To do",
  in_progress: "In progress",
  waiting: "Waiting",
  done: "Done",
  archived: "Archived",
};
export const ownerNames: Record<Owner, string> = {
  either: "Either",
  joe: "Joe",
  anna: "Anna",
  both: "Both",
};
export const modeNames: Record<Mode, string> = {
  diy: "DIY",
  contractor: "Contractor",
  purchase: "Purchase",
  admin: "Admin",
};
export const urgencyNames = ["", "Low", "Normal", "High", "Urgent"];
export const impactNames = ["", "Small", "Medium", "Large"];

export const isOpen = (task: Task) =>
  task.status !== "done" && task.status !== "archived";

/** Whole pounds have no pence: £40, £12.50, £1,200. */
export function money(pence: number): string {
  const whole = pence % 100 === 0;
  return `£${(pence / 100).toLocaleString("en-GB", {
    minimumFractionDigits: whole ? 0 : 2,
    maximumFractionDigits: whole ? 0 : 2,
  })}`;
}

/** For a headline or a chart, where pence are noise. */
export const roughMoney = (pence: number) =>
  money(Math.round(pence / 100) * 100);

/** Both ends of the estimate. One known end stands for both. */
export function costRange(
  task: Pick<Task, "costMinPence" | "costMaxPence">,
): [number, number] | null {
  const low = task.costMinPence ?? task.costMaxPence;
  const high = task.costMaxPence ?? task.costMinPence;
  return low === null || high === null ? null : [low, high];
}

export function moneyRange(low: number, high: number): string {
  return low === high ? money(low) : `${money(low)} to ${money(high)}`;
}

export function duration(minutes: number): string {
  const h = Math.floor(minutes / 60);
  const m = minutes % 60;
  if (h === 0) return `${m} min`;
  return m === 0 ? `${h} h` : `${h} h ${m} min`;
}

/** Reads what a person types as pounds. null is an empty field. */
export function parsePounds(text: string): number | null {
  const clean = text.replace(/[£,\s]/g, "");
  if (clean === "") return null;
  if (!/^\d+(\.\d{1,2})?$/.test(clean))
    throw new Error(`"${text}" is not an amount in pounds`);
  return Math.round(Number(clean) * 100);
}

export const poundsText = (pence: number | null) =>
  pence === null
    ? ""
    : pence % 100 === 0
      ? String(pence / 100)
      : (pence / 100).toFixed(2);

const pad = (n: number) => String(n).padStart(2, "0");

/** The calendar day of a moment, in the zone of this browser. */
export const dayOf = (at: Date) =>
  `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}`;

export const localMinute = (iso: string) => {
  const at = new Date(iso);
  return `${dayOf(at)}T${pad(at.getHours())}:${pad(at.getMinutes())}`;
};

const noon = (day: string) => new Date(`${day}T12:00:00`);

export const daysUntil = (day: string, now = new Date()) =>
  Math.round((noon(day).getTime() - noon(dayOf(now)).getTime()) / 86_400_000);

export function dayName(day: string, now = new Date()): string {
  const days = daysUntil(day, now);
  if (days === 0) return "today";
  if (days === 1) return "tomorrow";
  if (days === -1) return "yesterday";
  const date = noon(day);
  if (days > 0 && days < 7)
    return date.toLocaleDateString("en-GB", { weekday: "long" });
  return date.toLocaleDateString("en-GB", {
    day: "numeric",
    month: "short",
    ...(date.getFullYear() === now.getFullYear() ? {} : { year: "numeric" }),
  });
}

export function momentName(iso: string, now = new Date()): string {
  const at = new Date(iso);
  const time = at.toLocaleTimeString("en-GB", {
    hour: "2-digit",
    minute: "2-digit",
  });
  return `${dayName(dayOf(at), now)}, ${time}`;
}

/** The next Saturday after today. */
export function nextSaturday(now = new Date()): string {
  const at = new Date(now);
  at.setDate(at.getDate() + ((6 - at.getDay() + 7) % 7 || 7));
  return dayOf(at);
}

/** The one date line of a task in a list. */
export function dateLine(task: Task, now = new Date()): string {
  const parts: string[] = [];
  if (task.dueDate && !task.overdue)
    parts.push(`Due ${dayName(task.dueDate, now)}`);
  if (!task.dueDate && task.targetDate)
    parts.push(`Target ${dayName(task.targetDate, now)}`);
  if (task.remindAt && new Date(task.remindAt) > now)
    parts.push(`Reminder ${momentName(task.remindAt, now)}`);
  return parts.join(" · ");
}

const periods: Record<number, string> = {
  1: "day",
  7: "week",
  14: "2 weeks",
  30: "month",
  91: "quarter",
  365: "year",
};
export const everyName = (days: number) =>
  `Every ${periods[days] ?? `${days} days`}`;

export const count = (n: number, one: string, many = `${one}s`) =>
  `${n} ${n === 1 ? one : many}`;
