import { vi } from "vitest";
import type { Activity, ChatState, Group, Summary, Task } from "../api";

const noTotals = {
  effortMinutes: 0,
  costMinPence: 0,
  costMaxPence: 0,
  actualCostPence: 0,
  estimatePence: 0,
};

export const kitchen = { id: "area-kitchen", name: "Kitchen", sortOrder: 1 };

let serial = 0;
export const task = (fields: Partial<Task> = {}): Task => ({
  id: `task-${++serial}`,
  title: "Fix the tap",
  description: "",
  areaId: null,
  status: "todo",
  owner: "either",
  executionMode: "diy",
  urgency: 2,
  impact: 2,
  effortMinutes: null,
  costMinPence: null,
  costMaxPence: null,
  actualCostPence: null,
  dueDate: null,
  targetDate: null,
  remindAt: null,
  recurrenceDays: null,
  blockedById: null,
  spawnedTaskId: null,
  completedAt: null,
  createdAt: "2027-01-01T10:00:00Z",
  updatedAt: "2027-01-01T10:00:00Z",
  areaName: "",
  blockedByTitle: "",
  blocked: false,
  overdue: false,
  priorityScore: 40,
  priorityReasons: [{ label: "Normal urgency", points: 20 }],
  ...fields,
});

const group = (name: string, key: string, pence = 0): Group => ({
  key,
  name,
  open: pence ? 1 : 0,
  done: 0,
  totals: { ...noTotals, estimatePence: pence, costMaxPence: pence },
});

/** A server for the page. `calls` has each change as "METHOD path body". */
export function fakeServer(tasks: Task[], chat?: Partial<ChatState>) {
  const calls: string[] = [];
  const replies: Record<string, { status?: number; body: unknown }> = {};
  const state = {
    tasks,
    activity: [] as Activity[],
    chat: { messages: [], busy: "", ...chat } as ChatState,
  };
  const summary = (): Summary => ({
    counts: {
      open: state.tasks.length,
      overdue: state.tasks.filter((t) => t.overdue).length,
      snoozed: 0,
      dueThisWeek: 0,
      urgent: 0,
      doneThisWeek: 0,
    },
    totals: { ...noTotals, estimatePence: 90_000, actualCostPence: 1_000 },
    overdueTasks: state.tasks.filter((t) => t.overdue),
    dueSoonTasks: [],
    topPriorityTasks: state.tasks,
    byArea: [group("Kitchen", kitchen.id, 90_000)],
    byMode: [group("DIY", "diy", 90_000), group("Admin", "admin")],
    recentActivity: state.activity,
  });
  const read: Record<string, () => unknown> = {
    "/api/me": () => ({
      user: { sub: "s", name: "Joe", email: "", groups: [] },
      links: {
        homeAssistantUrl: "https://ha.example",
        publicBaseUrl: "https://home.example",
      },
      ai: { enabled: true, model: "anthropic/claude-sonnet-5.6" },
    }),
    "/api/summary": summary,
    "/api/tasks": () => ({ tasks: state.tasks }),
    "/api/areas": () => ({ areas: [kitchen] }),
    "/api/reminders": () => ({
      overdue: state.tasks.filter((t) => t.overdue),
      today: [],
      thisWeek: [],
      upcoming: [],
      unscheduledUrgent: [],
    }),
    "/api/calendar/tokens": () => ({ tokens: [] }),
    "/api/chat/messages": () => state.chat,
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string, init: RequestInit = {}) => {
      const method = init.method ?? "GET";
      const key = `${method} ${path}`;
      if (method !== "GET") calls.push(`${key} ${init.body ?? ""}`.trim());
      const reply = replies[key];
      if (reply)
        return new Response(JSON.stringify(reply.body), {
          status: reply.status ?? 200,
        });
      const body = method === "GET" ? read[path]?.() : { activityId: "act-1" };
      return body === undefined
        ? new Response("<html>", { status: 404 })
        : new Response(JSON.stringify(body));
    }),
  );
  return { calls, replies, state };
}
