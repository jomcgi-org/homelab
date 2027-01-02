export type Status =
  "inbox" | "todo" | "in_progress" | "waiting" | "done" | "archived";
export type Owner = "joe" | "anna" | "both" | "either";
export type Mode = "diy" | "contractor" | "purchase" | "admin";

export interface Area {
  id: string;
  name: string;
  sortOrder: number;
}

/** The fields that a person can set. */
export interface TaskFields {
  title: string;
  description: string;
  areaId: string | null;
  status: Status;
  owner: Owner;
  executionMode: Mode;
  urgency: number;
  impact: number;
  effortMinutes: number | null;
  costMinPence: number | null;
  costMaxPence: number | null;
  actualCostPence: number | null;
  dueDate: string | null;
  targetDate: string | null;
  remindAt: string | null;
  recurrenceDays: number | null;
  blockedById: string | null;
}

export interface Task extends TaskFields {
  id: string;
  /** The next occurrence that the completion of this task added. */
  spawnedTaskId: string | null;
  completedAt: string | null;
  createdAt: string;
  updatedAt: string;
  areaName: string;
  blockedByTitle: string;
  blocked: boolean;
  overdue: boolean;
  priorityScore: number;
  priorityReasons: { label: string; points: number }[];
}

export interface Totals {
  effortMinutes: number;
  costMinPence: number;
  costMaxPence: number;
  actualCostPence: number;
  estimatePence: number;
}

export interface Group {
  key: string;
  name: string;
  open: number;
  done: number;
  totals: Totals;
}

export interface Activity {
  id: string;
  batchId: string | null;
  actorName: string;
  action: string;
  summary: string;
  undoneAt: string | null;
  createdAt: string;
  canUndo: boolean;
}

export interface Summary {
  counts: {
    open: number;
    overdue: number;
    snoozed: number;
    dueThisWeek: number;
    urgent: number;
    doneThisWeek: number;
  };
  totals: Totals;
  overdueTasks: Task[];
  dueSoonTasks: Task[];
  topPriorityTasks: Task[];
  byArea: Group[];
  byMode: Group[];
  recentActivity: Activity[];
}

export interface Reminders {
  overdue: Task[];
  today: Task[];
  thisWeek: Task[];
  upcoming: Task[];
  unscheduledUrgent: Task[];
}

export interface Me {
  user: { sub: string; name: string; email: string; groups: string[] };
  links: { homeAssistantUrl: string; publicBaseUrl: string };
  ai: { enabled: boolean; model: string };
}

export interface ChatMessage {
  id: string;
  role: "user" | "assistant";
  authorName: string;
  content: string;
  toolCalls: { name: string; ok: boolean; changes: string[]; error?: string }[];
  batchId: string | null;
  canUndo: boolean;
  createdAt: string;
}

export interface ChatState {
  messages: ChatMessage[];
  /** The name of the person that Claude is answering, or "". */
  busy: string;
}

export interface CalendarToken {
  id: string;
  label: string;
  createdAt: string;
}

/** What every change of a task, an area or a reminder returns. */
export interface Changed {
  activityId: string;
}

export class ApiError extends Error {
  /** 0: no answer of the app came back. */
  readonly status: number;
  constructor(status: number, message: string) {
    super(message.charAt(0).toUpperCase() + message.slice(1));
    this.status = status;
  }
}

const offline =
  "The house server does not answer. If you were away for a while, reload the page to sign in again.";

async function call<T>(
  method: string,
  path: string,
  body?: unknown,
): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, {
      method,
      headers: body === undefined ? {} : { "Content-Type": "application/json" },
      body: body === undefined ? null : JSON.stringify(body),
    });
  } catch {
    throw new ApiError(0, offline);
  }
  let data: unknown;
  try {
    data = await response.json();
  } catch {
    // An error page of the edge, such as a sign-in or a time limit.
    throw new ApiError(0, offline);
  }
  if (!response.ok) {
    const message = (data as { error?: unknown } | null)?.error;
    throw new ApiError(
      response.status,
      typeof message === "string" ? message : `Error ${response.status}`,
    );
  }
  return data as T;
}

const get = <T>(path: string) => call<T>("GET", path);

export const api = {
  me: () => get<Me>("/api/me"),
  summary: () => get<Summary>("/api/summary"),
  tasks: async () => (await get<{ tasks: Task[] }>("/api/tasks")).tasks,
  areas: async () => (await get<{ areas: Area[] }>("/api/areas")).areas,
  reminders: () => get<Reminders>("/api/reminders"),

  createTask: (fields: Partial<TaskFields>) =>
    call<Changed>("POST", "/api/tasks", fields),
  updateTask: (id: string, fields: Partial<TaskFields>) =>
    call<Changed>("PATCH", `/api/tasks/${id}`, fields),
  deleteTask: (id: string) => call<Changed>("DELETE", `/api/tasks/${id}`),
  /** Saves the fields and completes the task in one step. */
  completeTask: (id: string, fields?: Partial<Omit<TaskFields, "status">>) =>
    call<Changed & { nextTask: TaskFields | null }>(
      "POST",
      `/api/tasks/${id}/complete`,
      fields,
    ),
  snooze: (id: string, to: { days: number } | { until: string }) =>
    call<Changed>("POST", `/api/reminders/${id}/snooze`, to),

  createArea: (name: string) => call<Changed>("POST", "/api/areas", { name }),
  renameArea: (id: string, name: string) =>
    call<Changed>("PATCH", `/api/areas/${id}`, { name }),
  deleteArea: (id: string) => call<Changed>("DELETE", `/api/areas/${id}`),

  undo: (activityId: string) =>
    call<unknown>("POST", `/api/activity/${activityId}/undo`),
  undoBatch: (batchId: string) =>
    call<unknown>("POST", `/api/activity/batch/${batchId}/undo`),

  calendarTokens: async () =>
    (await get<{ tokens: CalendarToken[] }>("/api/calendar/tokens")).tokens,
  mintCalendarToken: (label: string) =>
    call<{ url: string; token: CalendarToken }>(
      "POST",
      "/api/calendar/tokens",
      { label },
    ),
  revokeCalendarToken: (id: string) =>
    call<unknown>("DELETE", `/api/calendar/tokens/${id}`),

  chat: () => get<ChatState>("/api/chat/messages"),
  sendChat: (message: string) =>
    call<ChatState>("POST", "/api/chat/messages", { message }),
  newChat: () => call<ChatState>("DELETE", "/api/chat/messages"),
};
