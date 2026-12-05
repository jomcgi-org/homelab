// The integration_test target overlays this onto pinned upstream itsaplan.
import { beforeEach, expect, test } from "bun:test";
import {
  db,
  agentRun,
  issue,
  issueActivity,
  issueLabel,
  projectColumn,
  projectMember,
  teamMember,
  user,
} from "@repo/db";
import { and, eq, sql } from "drizzle-orm";
import {
  app,
  apiKeyApi,
  authedApi,
  createProject,
} from "./__tests__/helpers/app";
import { signUpTestUser } from "./__tests__/helpers/auth";
import { createAgent, setAgentProjectRole } from "./__tests__/helpers/agents";
import { resetDb } from "./__tests__/helpers/db";
import { factoryRoutes } from "./factory";
import { setSubtaskAutomationSettings } from "./modules/projects/service";

app.use(factoryRoutes);
beforeEach(resetDb);

async function fixture(email?: string) {
  const owner = await signUpTestUser({ email });
  const client = authedApi(owner.cookie);
  expect(
    (await createProject(client, { key: "HOME", name: "Homelab" })).status,
  ).toBe(201);
  const project = (await client.projects({ projectKey: "HOME" }).get()).data!;
  const backlog = project.columns.find((c) => c.name === "Backlog")!;
  const todo = project.columns.find((c) => c.name === "Todo")!;
  const label = (
    await client
      .projects({ projectKey: "HOME" })
      .labels.post({ name: "deferred", color: "#123456" })
  ).data!;
  const coder = (
    await createAgent(client, "HOME", {
      name: "Coder",
      username: "coder",
      kind: "external",
      runnerScope: "team",
      triggerOnAssign: true,
    })
  ).data!;
  const coordinator = (
    await createAgent(client, "HOME", {
      name: "Coordinator",
      username: "coordinator",
      kind: "external",
      runnerScope: "team",
    })
  ).data!;
  const created = await client.projects({ projectKey: "HOME" }).issues.post({
    title: "Deferred assessment",
    columnId: backlog.id,
    startDate: "2026-01-01",
    labelIds: [label.id],
  });
  expect(created.status).toBe(201);
  const id = created.data!.id;
  const body = {
    projectId: project.project.id,
    startDate: "2026-01-01",
    delegateUserId: coder.agent.userId,
  };
  const send = (
    headers: Record<string, string> = { "x-api-key": coordinator.apiKey! },
  ) =>
    app.handle(
      new Request(`http://localhost/issues/${id}/factory-deferred-start`, {
        method: "POST",
        headers: { "content-type": "application/json", ...headers },
        body: JSON.stringify(body),
      }),
    );
  return {
    id,
    body,
    send,
    backlog,
    label,
    todo,
    coder,
    coordinator,
    owner,
    client,
    project,
    teamId: project.project.teamId,
  };
}

test("a new issue credits its creator for the original title", async () => {
  const { id, owner } = await fixture();
  const [creation] = await db
    .select()
    .from(issueActivity)
    .where(
      and(eq(issueActivity.issueId, id), eq(issueActivity.action, "created")),
    );
  expect(creation.actorUserId).toBe(owner.userId);
  expect(creation.payload.title).toEqual({ value: "Deferred assessment" });
});

test("run phase reads exclude stale attempts and require issue access", async () => {
  const { id, coder, coordinator, owner, client, project, send } =
    await fixture();
  expect((await send()).status).toBe(200);
  await db
    .update(agentRun)
    .set({ nextAttemptAt: new Date(0) })
    .where(eq(agentRun.issueId, id));
  const run = (await apiKeyApi(coder.apiKey!)["agent-runs"].claim.post()).data!
    .run!;
  let reads = 0;
  let current = {
    runId: run.id,
    attempt: run.attempts,
    phase: "waiting",
    reason: "Waiting for an agent slot.",
  };
  const ownerAPI = authedApi(owner.cookie);
  expect(
    (await createProject(ownerAPI, { key: "OTHER", name: "Other" })).status,
  ).toBe(201);
  const other = ownerAPI.projects({ projectKey: "OTHER" });
  const otherProject = (await other.get()).data!;
  const otherIssue = await other.issues.post({
    title: "Another project",
    columnId: otherProject.columns.find((column) => column.name === "Backlog")!
      .id,
  });
  expect(otherIssue.status).toBe(201);
  const foreignIssueId = otherIssue.data!.id;
  const review = {
    pullRequest: 42,
    head: "a".repeat(40),
    phase: "queued",
    position: 3,
    observedAt: new Date().toISOString(),
  };
  const source = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      reads++;
      const url = new URL(request.url);
      if (url.pathname === "/project-reviews") {
        expect(url.searchParams.get("project")).toBe("HOME");
        return Response.json({
          observedAt: review.observedAt,
          complete: true,
          items: [
            { ...review, issueId: id },
            { ...review, issueId: foreignIssueId, position: 4 },
          ],
        });
      }
      expect(url.searchParams.get("issueId")).toBe(String(id));
      if (url.pathname === "/issue-review") return Response.json(review);
      return Response.json({
        items: [
          current,
          { ...current, attempt: run.attempts - 1 },
          { ...current, runId: run.id + 1 },
        ],
      });
    },
  });
  process.env.FACTORY_RUN_PHASE_URL = source.url.href;
  try {
    const url = `http://localhost/issues/${id}/factory-run-phases`;
    expect((await app.handle(new Request(url))).status).toBe(401);
    expect(reads).toBe(0);
    const response = await app.handle(
      new Request(url, { headers: { cookie: owner.cookie } }),
    );
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ items: [current] });
    const read = () =>
      app.handle(new Request(url, { headers: { cookie: owner.cookie } }));
    current = { ...current, phase: "finishing", reason: "" };
    expect(await (await read()).json()).toEqual({ items: [current] });
    await db
      .update(agentRun)
      .set({ nextAttemptAt: new Date(0) })
      .where(eq(agentRun.id, run.id));
    expect(await (await read()).json()).toEqual({ items: [current] });
    await db
      .update(agentRun)
      .set({ nextAttemptAt: new Date(Date.now() + 60_000) })
      .where(eq(agentRun.id, run.id));
    const result = await apiKeyApi(coder.apiKey!)
      ["agent-runs"]({
        runId: run.id,
      })
      .result.post({
        attempt: run.attempts,
        status: "success",
        output: "done",
      });
    expect(result.status).toBe(204);
    expect(await (await read()).json()).toEqual({ items: [current] });
    await db
      .update(agentRun)
      .set({ attempts: run.attempts + 1 })
      .where(eq(agentRun.id, run.id));
    expect(await (await read()).json()).toEqual({ items: [] });

    const reviewURL = `http://localhost/issues/${id}/factory-review`;
    const readsBeforeDenial = reads;
    expect((await app.handle(new Request(reviewURL))).status).toBe(401);
    for (const permission of ["work_items", "ai_agents"] as const) {
      const role = await client
        .teams({ teamId: project.project.teamId })
        .roles.post({
          name: `Read only ${permission}`,
          permissions: { [permission]: { read: true } },
        });
      expect(role.status).toBe(201);
      const membership = await setAgentProjectRole(
        client,
        "HOME",
        coordinator.agent.userId,
        role.data!.id,
      );
      expect(membership.status).toBe(204);
      const response = await app.handle(
        new Request(reviewURL, {
          headers: { "x-api-key": coordinator.apiKey! },
        }),
      );
      expect(response.status).toBe(403);
    }
    expect(reads).toBe(readsBeforeDenial);
    const reviewResponse = await app.handle(
      new Request(reviewURL, { headers: { cookie: owner.cookie } }),
    );
    expect(reviewResponse.status).toBe(200);
    expect(await reviewResponse.json()).toEqual(review);

    const projectQueueURL =
      "http://localhost/projects/HOME/factory-review-queue";
    const readsBeforeProjectDenial = reads;
    expect((await app.handle(new Request(projectQueueURL))).status).toBe(401);
    expect(reads).toBe(readsBeforeProjectDenial);
    const projectQueue = await app.handle(
      new Request(projectQueueURL, { headers: { cookie: owner.cookie } }),
    );
    expect(projectQueue.status).toBe(200);
    const body = await projectQueue.json();
    expect(body.items).toHaveLength(1);
    expect(body.items[0]).toMatchObject({ ...review, issueId: id });

    const oldWrite = await app.handle(
      new Request(`http://localhost/agent-runs/${run.id}/factory-phase`, {
        method: "POST",
        headers: { "x-api-key": coder.apiKey! },
      }),
    );
    expect(oldWrite.status).toBe(404);
  } finally {
    delete process.env.FACTORY_RUN_PHASE_URL;
    source.stop(true);
  }
});

async function effects(id: number) {
  return {
    comments: await db
      .select()
      .from(issueActivity)
      .where(
        and(eq(issueActivity.issueId, id), eq(issueActivity.kind, "comment")),
      ),
    runs: await db.select().from(agentRun).where(eq(agentRun.issueId, id)),
    issue: (await db.select().from(issue).where(eq(issue.id, id)))[0],
    receipts: await db.execute(
      sql`select * from factory_deferred_start where issue_id = ${id}`,
    ),
  };
}

test("real coordinator delegation queues one run and concurrent replays reuse it", async () => {
  const f = await fixture();
  const responses = await Promise.all([f.send(), f.send(), f.send()]);
  expect(responses.map((r) => r.status)).toEqual([200, 200, 200]);
  const receipts = await Promise.all(responses.map((r) => r.json()));
  expect(receipts[1]).toEqual(receipts[0]);
  expect(receipts[2]).toEqual(receipts[0]);
  const state = await effects(f.id);
  expect(state.comments).toHaveLength(1);
  expect(state.comments[0].actorUserId).toBe(f.coordinator.agent.userId);
  expect(state.issue.columnId).toBe(f.todo.id);
  expect(state.issue.delegateUserId).toBe(f.coder.agent.userId);
  expect(state.runs).toHaveLength(1);
  expect(state.runs[0].id).toBe((receipts[0] as { runId: number }).runId);
  expect(state.runs[0].agentId).toBe(f.coder.agent.id);
  expect(state.runs[0].trigger).toBe("delegation");
  expect(state.receipts).toHaveLength(1);
  const activity = await db
    .select()
    .from(issueActivity)
    .where(eq(issueActivity.issueId, f.id))
    .orderBy(issueActivity.id);
  expect(
    activity
      .filter((row) => row.id >= state.comments[0].id)
      .map((row) => (row.kind === "comment" ? "comment" : row.action)),
  ).toEqual(["comment", "status", "delegate"]);
});

for (const failure of ["throw", "skip"]) {
  test(`real enqueue ${failure} rolls back delegate, move and comment; retry starts once`, async () => {
    const f = await fixture();
    const triggerBody =
      failure === "throw"
        ? "raise exception 'injected enqueue failure';"
        : "return null;";
    await db.execute(
      sql.raw(
        "create function factory_test_fail_enqueue() returns trigger language plpgsql as $$ begin " +
          triggerBody +
          " end $$",
      ),
    );
    await db.execute(sql`create trigger factory_test_fail_enqueue before insert on agent_run
    for each row execute function factory_test_fail_enqueue()`);
    try {
      expect((await f.send()).status).toBe(500);
      const state = await effects(f.id);
      expect(state.issue.delegateUserId).toBeNull();
      expect(state.issue.columnId).toBe(f.backlog.id);
      expect(state.comments).toHaveLength(0);
      expect(state.runs).toHaveLength(0);
      expect(state.receipts).toHaveLength(0);
    } finally {
      await db.execute(
        sql`drop trigger factory_test_fail_enqueue on agent_run`,
      );
      await db.execute(sql`drop function factory_test_fail_enqueue()`);
    }
    expect((await f.send()).status).toBe(200);
    expect((await f.send()).status).toBe(200);
    const recovered = await effects(f.id);
    expect(recovered.comments).toHaveLength(1);
    expect(recovered.runs).toHaveLength(1);
  });
}

test("existing authentication and project access checks still apply", async () => {
  const f = await fixture();
  expect((await f.send({})).status).toBe(401);
  const outsider = await signUpTestUser();
  expect((await f.send({ cookie: outsider.cookie })).status).toBe(403);
  expect((await effects(f.id)).comments).toHaveLength(0);
});

for (const change of ["delegate", "future", "label", "column", "archived"]) {
  test(`server rechecks ${change} before any write`, async () => {
    const f = await fixture();
    if (change === "label") {
      await db.delete(issueLabel).where(eq(issueLabel.issueId, f.id));
    } else {
      const patch = {
        delegate: { delegateUserId: f.coder.agent.userId },
        future: { startDate: "2999-01-01" },
        column: { columnId: f.todo.id },
        archived: { archivedAt: new Date() },
      }[change]!;
      await db.update(issue).set(patch).where(eq(issue.id, f.id));
    }
    if (change === "future") f.body.startDate = "2999-01-01";
    expect((await f.send()).status).toBe(409);
    expect((await effects(f.id)).comments).toHaveLength(0);
    expect((await effects(f.id)).runs).toHaveLength(0);
  });
}

test("WIP refusal rolls back; capacity returning starts once with the same key", async () => {
  const f = await fixture();
  // One existing Todo issue fills the column.
  await db
    .update(projectColumn)
    .set({ wipLimit: 1, wipMode: "hard" })
    .where(eq(projectColumn.id, f.todo.id));
  const [occupant] = await db
    .insert(issue)
    .values({
      projectId: f.body.projectId,
      sequenceNumber: 2,
      columnId: f.todo.id,
      title: "Full",
    })
    .returning();
  for (let attempt = 0; attempt < 2; attempt++) {
    const response = await f.send();
    expect(response.status).toBe(409);
    expect((await response.json()).code).toBe("wip_limit_exceeded");
    const state = await effects(f.id);
    expect(state.comments).toHaveLength(0);
    expect(state.runs).toHaveLength(0);
    expect(state.receipts).toHaveLength(0);
    expect(state.issue.columnId).toBe(f.backlog.id);
    expect(state.issue.delegateUserId).toBeNull();
  }
  await db
    .update(issue)
    .set({ columnId: f.backlog.id })
    .where(eq(issue.id, occupant.id));
  expect((await f.send()).status).toBe(200);
  expect((await f.send()).status).toBe(200);
  const recovered = await effects(f.id);
  expect(recovered.comments).toHaveLength(1);
  expect(recovered.runs).toHaveLength(1);
  expect(recovered.receipts).toHaveLength(1);
  expect(recovered.issue.columnId).toBe(f.todo.id);
  expect(recovered.issue.delegateUserId).toBe(f.coder.agent.userId);
});

// invariant: HOME-392-1
test("the sync key can restore and update only its own INTSEC finding", async () => {
  const owner = authedApi((await signUpTestUser()).cookie);
  const projectKey = "INTSEC";
  const project = await createProject(owner, {
    key: projectKey,
    name: "Security",
  });
  expect(project.status).toBe(201);
  const setup = owner.projects({ projectKey });
  const { columns } = (await setup.get()).data!;
  const label = (await setup.labels.post({ name: "semgrep" })).data!;
  const agent = (
    await createAgent(owner, projectKey, {
      username: "intsec-sync",
      name: "INTSEC sync",
      kind: "external",
    })
  ).data!;
  const role = await owner.teams({ teamId: project.data!.teamId }).roles.post({
    name: "INTSEC sync",
    permissions: { work_items: { read: true } },
  });
  expect(role.status).toBe(201);
  expect(
    (
      await setAgentProjectRole(
        owner,
        projectKey,
        agent.agent.userId,
        role.data!.id,
      )
    ).status,
  ).toBe(204);
  const sync = apiKeyApi(agent.apiKey!);
  const finding = "sast/97";
  const description = `Semgrep finding ID: ${finding}\n\nOriginal`;
  const fields = {
    title: "Finding",
    description,
    columnId: columns.find((c) => c.stateType === "backlog")!.id,
    labelIds: [label.id],
  };
  expect((await sync.projects({ projectKey }).issues.post(fields)).status).toBe(
    403,
  );
  const createFinding = (description: string) =>
    app.handle(
      new Request("http://localhost/projects/INTSEC/factory-semgrep", {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-api-key": agent.apiKey!,
        },
        body: JSON.stringify({ finding, description }),
      }),
    );
  expect((await createFinding(description.padEnd(50001, "x"))).status).toBe(
    400,
  );
  // Dependabot advisories (HOME-1161) take only a strict GHSA ID.
  for (const [key, status] of [
    ["dependabot/GHSA-2222-3333-4444", 201],
    ["dependabot/GHSA-aaaa-3333-4444", 400],
    ["dependabot/GHSA-2222-3333-444", 400],
    ["dependabot/CVE-2026-0001", 400],
    ["dependabot/GHSA-2222-3333-4444/x", 400],
  ] as const)
    expect(
      (
        await app.handle(
          new Request("http://localhost/projects/INTSEC/factory-semgrep", {
            method: "POST",
            headers: {
              "content-type": "application/json",
              "x-api-key": agent.apiKey!,
            },
            body: JSON.stringify({
              finding: key,
              description: `Semgrep finding ID: ${key}\n\nOriginal`,
            }),
          }),
        )
      ).status,
    ).toBe(status);
  const own = await createFinding(description);
  const owned = await own.json();
  const human = await setup.issues.post(fields);
  expect([own.status, human.status]).toEqual([201, 201]);
  const archivedAt = new Date();
  for (const id of [owned.id, human.data!.id])
    await db.update(issue).set({ archivedAt }).where(eq(issue.id, id));

  const payload = {
    finding,
    restore: true,
    title: "Updated",
    description: description + " updated",
    columnId: columns.find((c) => c.stateType === "completed")!.id,
  };
  const send = (id: number) =>
    app.handle(
      new Request(`http://localhost/issues/${id}/factory-semgrep`, {
        method: "PATCH",
        headers: {
          "content-type": "application/json",
          "x-api-key": agent.apiKey!,
        },
        body: JSON.stringify(payload),
      }),
    );
  expect(
    (
      await sync
        .issues({ issueId: human.data!.id })
        .patch({ title: "Direct edit" })
    ).status,
  ).toBe(403);
  const before = await effects(human.data!.id);
  expect((await send(human.data!.id)).status).toBe(403);
  expect(await effects(human.data!.id)).toEqual(before);
  // With subtask automation on, closing a finding linked to a human-owned
  // parent would move that parent. The route refuses any linked finding.
  await setSubtaskAutomationSettings(project.data!.id, {
    completeParent: true,
    closeSubtasks: true,
  });
  const parent = await setup.issues.post({ ...fields, title: "Human parent" });
  expect(parent.status).toBe(201);
  await db
    .update(issue)
    .set({ parentId: parent.data!.id })
    .where(eq(issue.id, owned.id));
  const parentBefore = await effects(parent.data!.id);
  expect((await send(owned.id)).status).toBe(409);
  expect(await effects(parent.data!.id)).toEqual(parentBefore);
  await db.update(issue).set({ parentId: null }).where(eq(issue.id, owned.id));
  await setSubtaskAutomationSettings(project.data!.id, {
    completeParent: false,
    closeSubtasks: false,
  });

  expect((await send(owned.id)).status).toBe(200);
  expect((await effects(owned.id)).issue).toMatchObject({
    archivedAt: null,
    title: payload.title,
    description: payload.description,
    columnId: payload.columnId,
  });
});

test("connector records Joe's pick as joesessions and restores the removed delegate", async () => {
  const f = await fixture("joe@example.com");
  const password = "fixture-session-password";
  const sessions = await signUpTestUser({
    email: "joe-sessions@jomcgi.dev",
    password,
    team: false,
  });
  await db
    .update(user)
    .set({ username: "joesessions" })
    .where(eq(user.id, sessions.userId));
  await db
    .insert(teamMember)
    .values({ teamId: f.project.project.teamId, userId: sessions.userId });
  await db
    .insert(projectMember)
    .values({ projectId: f.project.project.id, userId: sessions.userId });
  const item = f.client.issues({ issueId: f.id });
  expect(
    (
      await item.patch({
        columnId: f.todo.id,
        assigneeUserId: f.owner.userId,
        delegateUserId: f.coder.agent.userId,
      })
    ).status,
  ).toBe(200);
  expect(
    (
      await item.patch({
        delegateUserId: null,
        description: "## Choices\n1. Ship (Recommended)\n2. Wait",
      })
    ).status,
  ).toBe(200);

  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: (request) => app.handle(request),
  });
  try {
    const probe = Bun.spawn([process.env.DECISION_PROBE!], {
      env: {
        ...process.env,
        TEST_PLAN_URL: server.url.origin,
        TEST_READ_KEY: f.coordinator.apiKey!,
        TEST_SESSION_PASSWORD: password,
      },
      stderr: "inherit",
    });
    expect(await probe.exited).toBe(0);
    const state = await effects(f.id);
    expect(state.comments.map((c) => [c.actorUserId, c.body])).toEqual([
      [sessions.userId, "Decision: Wait"],
    ]);
    expect(state.issue.delegateUserId).toBe(f.coder.agent.userId);
  } finally {
    server.stop(true);
  }
}, 30000);

test("the coordinator enters Reviewing once per head and preserves manual moves", async () => {
  const { owner, coder, id } = await fixture();
  const ownerAPI = authedApi(owner.cookie);
  const project = ownerAPI.projects({ projectKey: "HOME" });
  const started = (await project.get()).data!.columns.find(
    (column) => column.name === "In Progress",
  )!;
  const reviewing = await project.columns.post({
    name: "Reviewing",
    stateType: "started",
  });
  expect(reviewing.status).toBe(201);
  const coordinator = (
    await createAgent(ownerAPI, "HOME", {
      name: "Factory coordinator",
      username: "factory-coordinator",
      kind: "external",
    })
  ).data!;
  const move = (key: string, head: string) =>
    app.handle(
      new Request(`http://localhost/issues/${id}/factory-reviewing`, {
        method: "POST",
        headers: { "content-type": "application/json", "x-api-key": key },
        body: JSON.stringify({ head }),
      }),
    );
  const setStarted = async () => {
    expect(
      (await ownerAPI.issues({ issueId: id }).patch({ columnId: started.id }))
        .status,
    ).toBe(200);
  };

  const head = "a".repeat(40);
  expect(await (await move(coordinator.apiKey!, head)).json()).toEqual({
    moved: false,
    settled: false,
  });
  await setStarted();
  await db
    .update(issue)
    .set({ archivedAt: new Date() })
    .where(eq(issue.id, id));
  expect(await (await move(coordinator.apiKey!, head)).json()).toEqual({
    moved: false,
    settled: false,
  });
  await db.update(issue).set({ archivedAt: null }).where(eq(issue.id, id));
  expect((await move(coder.apiKey!, head)).status).toBe(403);
  const hold = await project.labels.post({ name: "needs-human" });
  const labelIds = [hold.data!.id];
  expect(
    (await ownerAPI.issues({ issueId: id }).patch({ labelIds })).status,
  ).toBe(200);
  expect(await (await move(coordinator.apiKey!, head)).json()).toEqual({
    moved: false,
    settled: false,
  });
  expect(
    (await ownerAPI.issues({ issueId: id }).patch({ labelIds: [] })).status,
  ).toBe(200);
  const applied = await move(coordinator.apiKey!, head);
  expect(applied.status).toBe(200);
  expect(await applied.json()).toEqual({ moved: true, settled: true });
  expect((await ownerAPI.issues({ issueId: id }).get()).data?.columnId).toBe(
    reviewing.data!.id,
  );

  await setStarted();
  expect(await (await move(coordinator.apiKey!, head)).json()).toEqual({
    moved: false,
    settled: true,
  });
  expect((await ownerAPI.issues({ issueId: id }).get()).data?.columnId).toBe(
    started.id,
  );
});

test("concurrent review follow-up requests commit one backlog issue", async () => {
  const f = await fixture();
  const input = {
    key: "review-followup/example/homelab/42/F1",
    columnId: f.backlog.id,
    title: "Follow-up",
    description: "Review details",
  };
  const send = (apiKey = f.coordinator.apiKey!) =>
    app.handle(
      new Request("http://localhost/projects/HOME/factory-review-followups", {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-api-key": apiKey,
        },
        body: JSON.stringify(input),
      }),
    );
  const ordinary = apiKeyApi(f.coder.apiKey!);
  expect(
    (
      await ordinary
        .projects({ projectKey: "HOME" })
        .issues.post({ title: "Ordinary issue", columnId: f.backlog.id })
    ).status,
  ).toBe(201);
  expect((await send(f.coder.apiKey!)).status).toBe(403);
  const responses = await Promise.all([send(), send()]);
  expect(responses.map((r) => r.status)).toEqual([200, 200]);
  expect(await responses[0].json()).toEqual(await responses[1].json());
  const matches = await db
    .select()
    .from(issue)
    .where(eq(issue.title, input.title));
  expect(matches).toHaveLength(1);
  expect(matches[0].columnId).toBe(f.backlog.id);
  expect(matches[0].delegateUserId).toBeNull();
});

test("assessment create retries return the same child after a lost response", async () => {
  const f = await fixture();
  const send = () =>
    app.handle(
      new Request(`http://localhost/issues/${f.id}/factory-assessment`, {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-api-key": f.coordinator.apiKey!,
        },
        body: JSON.stringify({ workId: "119" }),
      }),
    );
  const first = await send();
  expect(first.status).toBe(200);
  const child = await first.json();
  const retries = await Promise.all([send(), send()]);
  for (const response of retries)
    expect((await response.json()).id).toBe(child.id);
  expect(await db.select().from(issue)).toHaveLength(2);

  const other = await createProject(f.client, { key: "OTHER", name: "Other" });
  expect(other.status).toBe(201);
  const foreign = (await f.client.projects({ projectKey: "OTHER" }).get())
    .data!;
  await db
    .update(issue)
    .set({
      projectId: foreign.project.id,
      columnId: foreign.columns[0].id,
      description: "destination-only text",
    })
    .where(eq(issue.id, child.id));
  const replay = await send();
  expect(replay.status).toBe(404);
  expect(await replay.text()).not.toContain("destination-only text");

  const role = await f.client.teams({ teamId: f.teamId }).roles.post({
    name: "Create only",
    permissions: { work_items: { create: true, read: false } },
  });
  expect(role.status).toBe(201);
  expect(
    (
      await setAgentProjectRole(
        f.client,
        "HOME",
        f.coordinator.agent.userId,
        role.data!.id,
      )
    ).status,
  ).toBe(204);
  expect((await send()).status).toBe(403);
});

async function boardFixture() {
  const f = await fixture();
  const tracker = f.client.issues({ issueId: f.id });
  const description =
    "Context from the parent.\n\n**Done when:**\n1. Build it.\n2. Test it.\n~~~text\nShared example\n~~~\n\n**Notes**\nKeep this.";
  const patch = async (fields: Parameters<typeof tracker.patch>[0]) => {
    const reply = await tracker.patch(fields);
    expect(reply.status).toBe(200);
  };
  await patch({
    title: "Reviewed title",
    description,
    columnId: f.todo.id,
    labelIds: [],
  });
  const read = async () => (await tracker.get()).data!;
  const apply = async (
    op: string,
    fields: Record<string, unknown> = {},
    id = f.id,
  ) => {
    const source = (await f.client.issues({ issueId: id }).get()).data!;
    const body = {
      op,
      actionId: "131",
      target: source.identifier,
      updatedAt: source.updatedAt,
      writers: [f.owner.userId],
      delegate: f.coder.agent.userId,
      slots: 4,
      partition: [[2], [1]],
      localRefusal: "",
      ...fields,
    };
    const res = await app.handle(
      new Request(`http://localhost/issues/${id}/factory-triage-v2`, {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-api-key": f.coordinator.apiKey!,
        },
        body: JSON.stringify(body),
      }),
    );
    expect(res.status).toBe(200);
    return res.json();
  };
  const refused = async (op: string, check: string, changes = {}) =>
    expect(await apply(op, changes)).toEqual({ result: "refused", check });
  const revert = async (op: string, actionId: string, fields = {}) =>
    app.handle(
      new Request(`http://localhost/issues/${f.id}/factory-triage-revert`, {
        method: "POST",
        headers: {
          "content-type": "application/json",
          "x-api-key": f.coordinator.apiKey!,
        },
        body: JSON.stringify({ op, actionId, ...fields }),
      }),
    );
  return { ...f, apply, revert, patch, read, refused, description, tracker };
}

test("restore an audited legacy priority only while its change is current", async () => {
  const f = await boardFixture();
  const before = (await f.read()).priority;
  const started = new Date().toISOString();
  const change = async () => {
    const response = await app.handle(
      new Request(`http://localhost/issues/${f.id}`, {
        method: "PATCH",
        headers: {
          "content-type": "application/json",
          "x-api-key": f.coordinator.apiKey!,
        },
        body: JSON.stringify({ priority: "high" }),
      }),
    );
    expect(response.status).toBe(200);
  };
  await change();
  const restore = () =>
    f.revert("set_priority", "94", {
      legacy: {
        before,
        applied: "high",
        started,
        finished: new Date(Date.now() + 1).toISOString(),
      },
    });
  expect((await restore()).status).toBe(200);
  expect((await f.read()).priority).toBe(before);
  await change();
  await f.patch({ title: "Later edit" });
  expect((await restore()).status).toBe(409);
  expect((await f.read()).priority).toBe("high");
});

test("triage split refuses an open issue in progress", async () => {
  const f = await boardFixture();
  const started = f.project.columns.find((c) => c.name === "In Progress")!;
  await f.patch({ columnId: started.id });
  await f.refused("split", "column");
  expect((await f.read()).subtasks).toHaveLength(0);
});

test("triage split commits only parent text, its partition, hashes and blocking links once", async () => {
  const f = await boardFixture();
  await f.refused("split", "partition", { partition: [[1], [1]] });
  await f.refused("split", "partition", { partition: [[1], [3]] });
  await f.refused("split", "title_writer", { writers: [] });
  expect(await f.apply("split", { updatedAt: "old" })).toEqual({
    result: "stale",
  });
  expect((await f.read()).subtasks).toHaveLength(0);
  expect(await f.apply("split", { localRefusal: "active_work" })).toEqual({
    result: "refused",
    check: "active_work",
  });
  // Free-form planner reasons never form part of the connector's request.
  // An extra model property cannot become child text, even at this boundary.
  expect(
    await f.apply("split", { reason: "MODEL CHILD TITLE AND BODY" }),
  ).toEqual({ result: "done" });
  expect(await f.apply("split", { updatedAt: "old" })).toEqual({
    result: "done",
  });
  await f.refused("split", "already_split", { actionId: "132" });
  const parent = await f.read();
  expect(parent.subtasks).toHaveLength(2);
  expect(
    parent.links.filter((l) => l.kind === "blocks" && l.direction === "inward"),
  ).toHaveLength(2);
  for (const child of parent.subtasks) {
    const detail = (await f.client.issues({ issueId: child.id }).get()).data!;
    const first = detail.title === "Reviewed title (part 1 of 2)";
    expect(detail.title).toBe(
      first ? "Reviewed title (part 1 of 2)" : "Reviewed title (part 2 of 2)",
    );
    expect(detail.description).toBe(
      "Context from the parent.\n\n**Done when:**\n" +
        (first ? "1. Test it." : "1. Build it.") +
        "\n~~~text\nShared example\n~~~\n\n**Notes**\nKeep this.",
    );
  }
  const child = parent.subtasks[0].id;
  expect(await f.apply("delegate", { writers: [], slots: 0 }, child)).toEqual({
    result: "refused",
    check: "free_slots",
  });
  await f.client
    .issues({ issueId: child })
    .patch({ description: "Edited child" });
  expect(await f.apply("delegate", { writers: [] }, child)).toEqual({
    result: "refused",
    check: "title_writer",
  });
});

test("split refuses a subtask with a complete partition", async () => {
  const f = await boardFixture();
  const parent = (
    await f.client
      .projects({ projectKey: "HOME" })
      .issues.post({ title: "Parent", columnId: f.todo.id })
  ).data!;
  await db.update(issue).set({ parentId: parent.id }).where(eq(issue.id, f.id));
  await f.refused("split", "parent");
  expect((await f.read()).subtasks).toHaveLength(0);
});

test("delegate requires current eligible work, trusted fields, blockers and a free slot", async () => {
  const f = await boardFixture();
  expect(await f.apply("delegate", { updatedAt: "stale" })).toEqual({
    result: "stale",
  });
  await f.refused("delegate", "target", { target: "HOME-999" });
  await f.refused("delegate", "coding_agent", { delegate: f.owner.userId });
  await f.refused("delegate", "free_slots", { slots: 0 });
  await f.refused("delegate", "title_writer", { writers: [] });
  await db
    .update(issueActivity)
    .set({ actorUserId: f.coder.agent.userId })
    .where(
      and(
        eq(issueActivity.issueId, f.id),
        eq(issueActivity.action, "description"),
      ),
    );
  await f.refused("delegate", "description_writer");
  await f.patch({ description: "```md\n## Done when\n- example\n```" });
  await f.refused("delegate", "done_when");
  await f.patch({ description: "No checklist" });
  await f.refused("delegate", "done_when");
  await f.patch({ description: f.description, columnId: f.backlog.id });
  await f.refused("delegate", "column");
  await f.patch({ columnId: f.todo.id, assigneeUserId: f.owner.userId });
  await f.refused("delegate", "human_owned");
  await f.patch({ assigneeUserId: null, labelIds: [f.label.id] });
  await f.refused("delegate", "deferred");
  await f.patch({ labelIds: [] });
  const blocker = (
    await f.client
      .projects({ projectKey: "HOME" })
      .issues.post({ title: "Dependency", columnId: f.todo.id })
  ).data!;
  await f.tracker.links.post({ targetIssueId: blocker.id, kind: "blocked_by" });
  await f.refused("delegate", "blockers");
  const done = f.project.columns.find((c) => c.stateType === "completed")!;
  await f.client.issues({ issueId: blocker.id }).patch({ columnId: done.id });
  expect(await f.apply("delegate")).toEqual({ result: "done" });
  expect(await f.apply("delegate", { updatedAt: "old" })).toEqual({
    result: "done",
  });
  expect((await f.read()).delegateUserId).toBe(f.coder.agent.userId);
  await f.refused("delegate", "no_delegate", { actionId: "132" });
  await f.refused("cancel", "active_work");
  expect((await f.revert("delegate", "131")).status).toBe(200);
  expect((await f.read()).delegateUserId).toBeNull();
});

test("move checks the current column and restores the original position", async () => {
  const f = await boardFixture();
  const before = await f.read();
  const position = before.position + 10;
  await f.refused("move", "same_column", { column: f.backlog.id, position });
  expect((await f.read()).position).toBe(before.position);
  expect(await f.apply("move", { column: before.columnId, position })).toEqual({
    result: "done",
  });
  expect((await f.read()).position).toBe(position);
  expect((await f.revert("move", "131")).status).toBe(200);
  expect((await f.read()).position).toBe(before.position);
});

test("cancel requires an open issue and a trusted outgoing duplicate", async () => {
  const f = await boardFixture();
  await f.refused("cancel", "trusted_duplicate");
  const other = (
    await f.client
      .projects({ projectKey: "HOME" })
      .issues.post({ title: "Original", columnId: f.todo.id })
  ).data!;
  await f.tracker.links.post({ targetIssueId: other.id, kind: "duplicates" });
  await f.refused("cancel", "trusted_duplicate", { writers: [] });
  expect(await f.apply("cancel", { updatedAt: "old" })).toEqual({
    result: "stale",
  });
  expect((await f.read()).columnId).toBe(f.todo.id);
  const canceled = f.project.columns.find((c) => c.stateType === "canceled")!;
  await db
    .update(projectColumn)
    .set({ stateType: "completed" })
    .where(eq(projectColumn.id, canceled.id));
  await f.refused("cancel", "canceled_column");
  expect((await f.read()).columnId).toBe(f.todo.id);
  await db
    .update(projectColumn)
    .set({ stateType: "canceled" })
    .where(eq(projectColumn.id, canceled.id));
  expect(await f.apply("cancel")).toEqual({ result: "done" });
  expect((await f.read()).columnId).toBe(
    f.project.columns.find((c) => c.stateType === "canceled")!.id,
  );
  await f.refused("cancel", "open", { actionId: "132" });
  expect((await f.revert("cancel", "131")).status).toBe(200);
  expect((await f.read()).columnId).toBe(f.todo.id);
});

test("board receipt guards revision, disabled retries and conditional restoration", async () => {
  const f = await boardFixture();
  await f.patch({ priority: "low" });
  await f.refused("set_priority", "priority_value", { priority: "unknown" });
  expect(
    await f.apply("set_priority", {
      priority: "high",
      beforePriority: "medium",
    }),
  ).toEqual({ result: "refused", check: "priority_snapshot" });
  expect((await f.read()).priority).toBe("low");
  const snapshot = await f.read();
  await f.patch({ priority: "medium" });
  expect(
    await f.apply("set_priority", {
      priority: "high",
      updatedAt: snapshot.updatedAt,
    }),
  ).toEqual({ result: "stale" });
  expect((await f.read()).priority).toBe("medium");
  expect(
    await f.apply("set_priority", { priority: "high", receiptOnly: true }),
  ).toEqual({ result: "observed" });
  expect((await f.read()).priority).toBe("medium");
  expect(
    await f.apply("set_priority", {
      priority: "high",
      beforePriority: "medium",
    }),
  ).toEqual({ result: "done" });
  expect(await f.apply("set_priority", { receiptOnly: true })).toEqual({
    result: "done",
  });
  expect((await f.revert("set_priority", "131")).status).toBe(200);
  expect((await f.read()).priority).toBe("medium");
  await f.patch({ priority: "low" });
  await f.patch({ priority: "high" });
  expect((await f.revert("set_priority", "131")).status).toBe(409);
  expect((await f.read()).priority).toBe("high");
  await f.refused("move", "same_column", {
    column: f.backlog.id,
    position: 120,
  });
  expect(await f.apply("move", { column: f.todo.id, position: 120 })).toEqual({
    result: "done",
  });
  expect((await f.read()).position).toBe(120);
  expect((await f.revert("move", "131")).status).toBe(200);
  expect((await f.read()).position).toBe(snapshot.position);
  expect(
    await f.apply("move", {
      actionId: "132",
      column: f.todo.id,
      position: 120,
    }),
  ).toEqual({ result: "done" });
  await f.patch({ columnId: f.backlog.id });
  expect((await f.revert("move", "132")).status).toBe(409);
  expect((await f.read()).columnId).toBe(f.backlog.id);
});
