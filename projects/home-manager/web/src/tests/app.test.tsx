import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { App } from "../App";
import type { ChatMessage } from "../api";
import { fakeServer, kitchen, task } from "./fixtures";

const open = (path: string) => {
  window.history.replaceState(null, "", path);
  return render(<App />);
};
const press = (name: string | RegExp) =>
  fireEvent.click(screen.getByRole("button", { name }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("home", () => {
  test("links to Home Assistant and completes with an undo", async () => {
    const server = fakeServer([
      task({
        id: "t1",
        title: "Gutters",
        overdue: true,
        dueDate: "2020-01-01",
      }),
    ]);
    open("/");
    await screen.findByRole("heading", {
      name: "1 task needs attention this week",
    });
    expect(
      screen.getByRole("link", { name: /Home Assistant/ }).getAttribute("href"),
    ).toBe("https://ha.example");

    const list = screen.getByRole("list", { name: "Needs attention" });
    fireEvent.click(
      within(list).getByRole("button", { name: "Complete Gutters" }),
    );
    await screen.findByText("Completed “Gutters”");
    press("Undo");
    await screen.findByText("Undone");
    fireEvent.click(
      within(list).getByRole("button", { name: "+3d, snooze for 3 days" }),
    );
    await screen.findByText("Snoozed “Gutters” for 3 days");
    expect(server.calls).toEqual([
      "POST /api/tasks/t1/complete",
      "POST /api/activity/act-1/undo",
      'POST /api/reminders/t1/snooze {"days":3}',
    ]);
  });

  test("quick capture adds to the inbox, and keeps the text on a failure", async () => {
    const server = fakeServer([]);
    open("/");
    const field = await screen.findByLabelText("What needs to happen?");
    fireEvent.change(field, { target: { value: " Buy paint " } });
    server.replies["POST /api/tasks"] = {
      status: 500,
      body: { error: "Something went wrong on the server" },
    };
    press("Add task");
    await screen.findByText("Something went wrong on the server");
    expect((field as HTMLInputElement).value).toBe(" Buy paint ");
    delete server.replies["POST /api/tasks"];
    press("Add task");
    await screen.findByText("Added “Buy paint” to the inbox");
    expect(server.calls.at(-1)).toBe(
      'POST /api/tasks {"title":"Buy paint","status":"inbox"}',
    );
    expect((field as HTMLInputElement).value).toBe("");
  });

  test("a failed load says why and tries again", async () => {
    const server = fakeServer([]);
    server.replies["GET /api/summary"] = {
      status: 500,
      body: { error: "No database" },
    };
    open("/");
    await screen.findByText(/No database/);
    delete server.replies["GET /api/summary"];
    press("Try again");
    await screen.findByRole("heading", {
      name: "Nothing needs attention this week",
    });
    expect(screen.queryByText(/No database/)).toBeNull();
  });
});

describe("tasks", () => {
  test("filters, and changes the urgency in the list", async () => {
    const server = fakeServer([
      task({
        id: "a",
        title: "Shelf",
        owner: "joe",
        areaId: kitchen.id,
        areaName: "Kitchen",
      }),
      task({ id: "b", title: "Boiler service", owner: "anna", urgency: 4 }),
      task({ id: "c", title: "Old one", status: "done" }),
      task({ id: "d", title: "Gate", owner: "both" }),
      task({ id: "e", title: "Dropped", status: "archived" }),
    ]);
    open("/tasks");
    const titles = async () =>
      within(await screen.findByRole("list", { name: "Tasks" }))
        .getAllByRole("button", {
          name: /^(Shelf|Boiler service|Old one|Gate|Dropped)$/,
        })
        .map((b) => b.textContent);
    expect((await titles()).sort()).toEqual([
      "Boiler service",
      "Gate",
      "Shelf",
    ]);
    press("Joe");
    expect((await titles()).sort()).toEqual(["Gate", "Shelf"]);
    press("All");
    press("Urgent");
    expect(await titles()).toEqual(["Boiler service"]);
    press("Urgent");
    press("Show done");
    expect((await titles()).at(-1)).toBe("Old one");
    expect(await titles()).not.toContain("Dropped");
    press("Show done");
    press("Show archived");
    expect((await titles()).at(-1)).toBe("Dropped");
    expect(await titles()).not.toContain("Old one");
    fireEvent.change(screen.getByLabelText("Urgency of Shelf"), {
      target: { value: "3" },
    });
    await screen.findByText("“Shelf” is now High");
    expect(server.calls).toEqual(['PATCH /api/tasks/a {"urgency":3}']);
  });

  test("the editor sends only the changed fields", async () => {
    const server = fakeServer([
      task({
        id: "t1",
        title: "Shelf",
        costMinPence: 1000,
        dueDate: "2027-02-01",
      }),
    ]);
    open("/tasks?task=t1");
    const sheet = await screen.findByRole("dialog");
    const set = (label: string, value: string) =>
      fireEvent.change(within(sheet).getByLabelText(label), {
        target: { value },
      });
    set("Highest cost (£)", "abc");
    fireEvent.click(within(sheet).getByRole("button", { name: "Save" }));
    await within(sheet).findByText(/"abc" is not an amount/);
    set("Highest cost (£)", "£25.50");
    set("Due date", "");
    set("Area", kitchen.id);
    fireEvent.click(within(sheet).getByRole("button", { name: "2 h" }));
    fireEvent.click(within(sheet).getByRole("button", { name: "Large" }));
    fireEvent.click(within(sheet).getByRole("button", { name: "Save" }));
    await screen.findByText("Saved “Shelf”");
    const [, body] = server.calls[0]!.split("/api/tasks/t1 ");
    expect(JSON.parse(body!)).toEqual({
      areaId: kitchen.id,
      impact: 3,
      effortMinutes: 120,
      costMaxPence: 2550,
      dueDate: null,
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});

describe("completing in the editor", () => {
  const openShelf = async () => {
    const server = fakeServer([
      task({ id: "t1", title: "Shelf", recurrenceDays: 7 }),
    ]);
    open("/tasks?task=t1");
    const sheet = within(await screen.findByRole("dialog"));
    return {
      server,
      sheet,
      set: (label: string, value: string) =>
        fireEvent.change(sheet.getByLabelText(label), { target: { value } }),
      complete: () =>
        fireEvent.click(sheet.getByRole("button", { name: "Complete" })),
    };
  };

  test("saves the edits in the same request", async () => {
    const { server, sheet, set, complete } = await openShelf();
    set("Actual cost (£)", "abc");
    complete();
    await sheet.findByText(/"abc" is not an amount/);
    set("Title", " ");
    set("Actual cost (£)", "12.50");
    complete();
    await sheet.findByText(/The task needs a title/);
    expect(server.calls).toEqual([]);
    set("Title", "Oak shelf");
    set("Status", "waiting");
    complete();
    await screen.findByText("Completed “Oak shelf”");
    expect(server.calls).toEqual([
      'POST /api/tasks/t1/complete {"title":"Oak shelf","actualCostPence":1250}',
    ]);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  test("keeps the edits when the server refuses", async () => {
    const { server, sheet, set, complete } = await openShelf();
    server.replies["POST /api/tasks/t1/complete"] = {
      status: 400,
      body: { error: "the lowest cost is above the highest cost" },
    };
    set("Title", "Oak shelf");
    complete();
    await sheet.findByText(/Not saved. The lowest cost is above/);
    expect(sheet.getByDisplayValue("Oak shelf")).toBeTruthy();
  });
});

test("a refused reopening says why", async () => {
  const server = fakeServer([
    task({ id: "t1", title: "Bins", status: "done", recurrenceDays: 7 }),
  ]);
  server.replies["PATCH /api/tasks/t1"] = {
    status: 409,
    body: { error: "the next “Bins” is already done. Delete it first" },
  };
  open("/tasks");
  fireEvent.click(await screen.findByRole("button", { name: "Show done" }));
  press("Open Bins again");
  await screen.findByText("The next “Bins” is already done. Delete it first");
  expect(server.calls).toEqual(['PATCH /api/tasks/t1 {"status":"todo"}']);
});

describe("prioritize", () => {
  const list = () => [
    task({
      id: "a",
      title: "Tap",
      effortMinutes: 30,
      costMaxPence: 2000,
      priorityScore: 70,
      urgency: 4,
    }),
    task({
      id: "b",
      title: "Loft",
      effortMinutes: 600,
      costMaxPence: 90_000,
      priorityScore: 55,
    }),
    task({ id: "c", title: "Mystery", priorityScore: 30 }),
  ];
  test("a mark opens its task, and the axis changes", async () => {
    fakeServer(list());
    open("/prioritize");
    await screen.findByRole("heading", {
      name: "1 of 2 high-priority tasks cost £100 or less",
    });
    expect(screen.getByText("1 task has no cost estimate")).toBeTruthy();
    press("Time (h)");
    await screen.findByRole("heading", {
      name: "1 of 2 high-priority tasks take 1 h or less",
    });
    const marks = screen
      .getAllByRole("button")
      .filter((b) => b.classList.contains("point"));
    expect(marks.map((m) => m.getAttribute("aria-label"))).toEqual([
      "Tap, priority 70, £20, 30 min",
      "Loft, priority 55, £900, 10 h",
    ]);
    expect(marks.map((m) => m.getAttribute("tabindex"))).toEqual(["0", "-1"]);
    fireEvent.keyDown(marks[0]!, { key: "ArrowRight" });
    expect(document.activeElement).toBe(marks[1]);
    fireEvent.keyDown(marks[1]!, { key: "Enter" });
    expect(await screen.findByDisplayValue("Loft")).toBeTruthy();
  });
  test("the planner lists and marks what fits", async () => {
    fakeServer(list());
    const { container } = open("/prioritize");
    await screen.findByText("Weekend and budget planner");
    await screen.findByText(
      "3 tasks ready: 10 h 30 min (+ 1 unestimated) and up to £920 (+ 1 unquoted).",
    );
    press("3 h");
    await screen.findByText("1 task fits: 30 min of 3 h and up to £20.");
    expect(container.querySelectorAll(".point.faded")).toHaveLength(1);
    expect(container.querySelectorAll(".ring:not(.thin)")).toHaveLength(1);
  });
});

test("budget claims the largest area and edits areas", async () => {
  const server = fakeServer([]);
  open("/budget");
  await screen.findByRole("heading", {
    name: "Kitchen takes £900 of the £900 estimate, and £10 is spent",
  });
  press("Rename Kitchen");
  fireEvent.change(screen.getByLabelText("New name for Kitchen"), {
    target: { value: "Diner" },
  });
  press("Save");
  await screen.findByText("Renamed “Kitchen” to “Diner”");
  press("Delete Kitchen");
  await screen.findByText(/Deleted “Kitchen”/);
  expect(server.calls).toEqual([
    'PATCH /api/areas/area-kitchen {"name":"Diner"}',
    "DELETE /api/areas/area-kitchen",
  ]);
});

test("a calendar link shows once", async () => {
  const server = fakeServer([]);
  server.replies["POST /api/calendar/tokens"] = {
    status: 201,
    body: {
      token: { id: "k", label: "Phone", createdAt: "2027-01-01T10:00:00Z" },
      url: "https://home.example/cal/secret.ics",
    },
  };
  open("/reminders");
  fireEvent.change(await screen.findByLabelText("Name of the device"), {
    target: { value: "Phone" },
  });
  press("Make a link");
  await screen.findByDisplayValue("https://home.example/cal/secret.ics");
  expect(server.calls).toEqual(['POST /api/calendar/tokens {"label":"Phone"}']);
});

describe("chat", () => {
  const answer = (fields: Partial<ChatMessage> = {}): ChatMessage => ({
    id: "m2",
    role: "assistant",
    authorName: "Claude",
    content: "Added **two** tasks:\n- one\n- two",
    toolCalls: [
      {
        name: "create_tasks",
        ok: true,
        changes: ["Added “one”", "Added “two”"],
      },
      { name: "update_task", ok: false, changes: [], error: "task not found" },
    ],
    batchId: "batch-1",
    canUndo: true,
    createdAt: "2027-01-01T10:00:00Z",
    ...fields,
  });
  const question: ChatMessage = {
    ...answer(),
    id: "m1",
    role: "user",
    authorName: "Joe",
    content: "plan it",
    toolCalls: [],
    batchId: null,
    canUndo: false,
  };

  test("shows the changes of an answer and undoes them", async () => {
    const server = fakeServer([]);
    open("/chat");
    const field = await screen.findByLabelText("Message to Claude");
    fireEvent.change(field, { target: { value: "plan it" } });
    server.replies["POST /api/chat/messages"] = {
      body: { messages: [question, answer()], busy: "" },
    };
    fireEvent.keyDown(field, { key: "Enter" });
    await screen.findByText("two", { selector: "strong" });
    expect(screen.getByText("2 changes")).toBeTruthy();
    expect(
      screen.getByText(/update_task did not work: task not found/),
    ).toBeTruthy();
    server.state.chat = {
      messages: [question, answer({ canUndo: false })],
      busy: "",
    };
    press("Undo these changes");
    await screen.findByText("Undone");
    expect(server.calls).toEqual([
      'POST /api/chat/messages {"message":"plan it"}',
      "POST /api/activity/batch/batch-1/undo",
    ]);
  });

  test("keeps the message when Claude fails", async () => {
    const server = fakeServer([]);
    server.replies["POST /api/chat/messages"] = {
      status: 502,
      body: { error: "Claude did not answer" },
    };
    open("/chat");
    fireEvent.click(
      await screen.findByRole("button", { name: /What fits in 3 h/ }),
    );
    await screen.findByText("Claude did not answer");
    expect(
      (screen.getByLabelText("Message to Claude") as HTMLTextAreaElement).value,
    ).toMatch(/^What fits in 3 hours/);
  });

  test("a turn that the edge cut off goes on", async () => {
    fakeServer([], { messages: [], busy: "Joe" });
    const serverFetch = globalThis.fetch;
    vi.stubGlobal("fetch", async (path: string, init?: RequestInit) =>
      init?.method === "POST"
        ? new Response("<html>504</html>", { status: 504 })
        : serverFetch(path, init),
    );
    open("/");
    const capture = await screen.findByLabelText("What needs to happen?");
    fireEvent.change(capture, { target: { value: "plan it" } });
    press("Send to Claude");
    const sheet = await screen.findByRole("dialog");
    await within(sheet).findByText(/Claude is working/);
    expect(within(sheet).queryByRole("alert")).toBeNull();
  });
});

test("no page has an inline style, because the policy refuses it", async () => {
  fakeServer([
    task({
      effortMinutes: 30,
      costMaxPence: 2000,
      overdue: true,
      dueDate: "2020-01-01",
    }),
  ]);
  for (const path of [
    "/",
    "/tasks?task=new",
    "/prioritize",
    "/budget",
    "/reminders",
    "/chat",
    "/nothing",
  ]) {
    const { container, unmount } = open(path);
    await waitFor(() => expect(container.querySelector("h1")).toBeTruthy());
    expect(document.querySelectorAll("[style], style, script")).toHaveLength(0);
    unmount();
  }
});
