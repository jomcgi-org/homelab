// The integration_test target overlays this onto pinned upstream itsaplan.
import { beforeEach, expect, test } from "bun:test";
import { db, issue, issueActivity, projectColumn } from "@repo/db";
import { and, eq, sql } from "drizzle-orm";
import { app, authedApi, createProject } from "./__tests__/helpers/app";
import { signUpTestUser } from "./__tests__/helpers/auth";
import { createAgent, setAgentProjectRole } from "./__tests__/helpers/agents";
import { resetDb } from "./__tests__/helpers/db";
import { factoryRoutes } from "./factory";

app.use(factoryRoutes);
beforeEach(resetDb);

async function fixture() {
  const owner = await signUpTestUser();
  const client = authedApi(owner.cookie);
  expect(
    (await createProject(client, { key: "HOME", name: "Homelab" })).status,
  ).toBe(201);
  const project = (await client.projects({ projectKey: "HOME" }).get()).data!;
  const backlog = project.columns.find((c) => c.name === "Backlog")!;
  const todo = project.columns.find((c) => c.name === "Todo")!;
  const labelA = (
    await client
      .projects({ projectKey: "HOME" })
      .labels.post({ name: "gate", color: "#123456" })
  ).data!;
  const labelB = (
    await client
      .projects({ projectKey: "HOME" })
      .labels.post({ name: "v2", color: "#654321" })
  ).data!;
  const apply = (
    await createAgent(client, "HOME", {
      name: "Author Apply",
      username: "author-apply",
      kind: "external",
      runnerScope: "team",
    })
  ).data!;
  const coder = (
    await createAgent(client, "HOME", {
      name: "Coder",
      username: "coder",
      kind: "external",
      runnerScope: "team",
    })
  ).data!;
  const readOnly = (
    await createAgent(client, "HOME", {
      name: "Reader",
      username: "reader",
      kind: "external",
      runnerScope: "team",
    })
  ).data!;
  const readRole = await client
    .teams({ teamId: project.project.teamId })
    .roles.post({
      name: "Read only",
      permissions: { work_items: { read: true } },
    });
  expect(readRole.status).toBe(201);
  expect(
    (
      await setAgentProjectRole(
        client,
        "HOME",
        readOnly.agent.userId,
        readRole.data!.id,
      )
    ).status,
  ).toBe(204);
  const issueRes = await client.projects({ projectKey: "HOME" }).issues.post({
    title: "Existing issue",
    columnId: backlog.id,
  });
  expect(issueRes.status).toBe(201);
  return {
    owner,
    client,
    project,
    backlog,
    todo,
    labelA,
    labelB,
    apply,
    coder,
    readOnly,
    issueId: issueRes.data!.id,
  };
}

function req(
  path: string,
  method: "PUT" | "POST",
  body: unknown,
  headers: Record<string, string>,
) {
  return app.handle(
    new Request(`http://localhost${path}`, {
      method,
      headers: { "content-type": "application/json", ...headers },
      body: JSON.stringify(body),
    }),
  );
}

test("human gates upsert idempotently, handle concurrent retries, and reject conflicts", async () => {
  const f = await fixture();
  const keyHeaders = { "x-api-key": f.apply.apiKey! };
  const path = "/projects/HOME/factory-human-gates/pr-42-approval";
  const payload = {
    title: "Approve PR #42",
    description: "Needs Joe approval",
    columnId: f.backlog.id,
    priority: "high",
    labelIds: [f.labelB.id, f.labelA.id],
  };

  // Auth and permission checks.
  expect((await req(path, "PUT", payload, {})).status).toBe(401);
  const outsider = await signUpTestUser();
  expect(
    (await req(path, "PUT", payload, { cookie: outsider.cookie })).status,
  ).toBe(403);
  expect(
    (await req(path, "PUT", payload, { "x-api-key": f.readOnly.apiKey! }))
      .status,
  ).toBe(403);

  // Non-zero expectedRevision on nonexistent key fails with 409.
  expect(
    (await req(path, "PUT", { ...payload, expectedRevision: 1 }, keyHeaders))
      .status,
  ).toBe(409);

  // Concurrent retries create exactly one issue.
  const concurrent = await Promise.all([
    req(path, "PUT", payload, keyHeaders),
    req(path, "PUT", payload, keyHeaders),
    req(path, "PUT", payload, keyHeaders),
    req(path, "PUT", payload, keyHeaders),
  ]);
  const statuses = concurrent.map((r) => r.status).sort();
  expect(statuses).toEqual([200, 200, 200, 201]);
  const bodies = await Promise.all(concurrent.map((r) => r.json()));
  const firstId = bodies[0].id;
  for (const body of bodies) {
    expect(body.id).toBe(firstId);
    expect(body.revision).toBe(1);
    expect(body.gateKey).toBe("pr-42-approval");
    expect(body.adopted).toBe(false);
  }
  expect(bodies.filter((b) => b.created)).toHaveLength(1);
  expect(
    await db.select().from(issue).where(eq(issue.title, payload.title)),
  ).toHaveLength(1);

  // Canonical normalization: reversed labelIds and duplicate labels match digest.
  const reordered = await req(
    path,
    "PUT",
    {
      labelIds: [f.labelA.id, f.labelB.id, f.labelA.id],
      priority: "high",
      columnId: f.backlog.id,
      description: "Needs Joe approval",
      title: "Approve PR #42",
      expectedRevision: 1,
    },
    keyHeaders,
  );
  expect(reordered.status).toBe(200);
  expect(await reordered.json()).toEqual({
    id: firstId,
    gateKey: "pr-42-approval",
    revision: 1,
    created: false,
    adopted: false,
  });

  // Digest mismatch and expectedRevision mismatch return 409 Conflict.
  expect(
    (
      await req(
        path,
        "PUT",
        { ...payload, title: "Different title" },
        keyHeaders,
      )
    ).status,
  ).toBe(409);
  expect(
    (await req(path, "PUT", { ...payload, expectedRevision: 2 }, keyHeaders))
      .status,
  ).toBe(409);
  expect(
    (
      await req(
        path,
        "PUT",
        { ...payload, adoptIssueId: f.issueId },
        keyHeaders,
      )
    ).status,
  ).toBe(409);

  // Durable ledger row recorded authenticated actor and digest.
  const ledger = await db.execute<{
    authenticated_actor: string;
    result_id: number;
    revision: number;
  }>(sql`
    select authenticated_actor, result_id, revision
    from factory_idempotent_upsert
    where project_id = ${f.project.project.id}
      and resource_kind = 'human_gate'
      and logical_key = 'pr-42-approval'
  `);
  expect(ledger).toHaveLength(1);
  expect(ledger[0]).toEqual({
    authenticated_actor: f.apply.agent.userId,
    result_id: firstId,
    revision: 1,
  });
});

test("human gate adoptIssueId adopts once in the same project and rejects conflicts", async () => {
  const f = await fixture();
  const keyHeaders = { "x-api-key": f.apply.apiKey! };

  // Create-only role cannot adopt issues without work_items:read.
  const createOnly = (
    await createAgent(f.client, "HOME", {
      name: "Create Only",
      username: "create-only",
      kind: "external",
      runnerScope: "team",
    })
  ).data!;
  const createRole = await f.client
    .teams({ teamId: f.project.project.teamId })
    .roles.post({
      name: "Create only",
      permissions: { work_items: { create: true, read: false } },
    });
  expect(createRole.status).toBe(201);
  expect(
    (
      await setAgentProjectRole(
        f.client,
        "HOME",
        createOnly.agent.userId,
        createRole.data!.id,
      )
    ).status,
  ).toBe(204);
  expect(
    (
      await req(
        "/projects/HOME/factory-human-gates/coexist-1",
        "PUT",
        { adoptIssueId: f.issueId },
        { "x-api-key": createOnly.apiKey! },
      )
    ).status,
  ).toBe(403);

  // Adopting an issue from another project returns 404.
  expect(
    (await createProject(f.client, { key: "OTHER", name: "Other" })).status,
  ).toBe(201);
  const otherProj = (await f.client.projects({ projectKey: "OTHER" }).get())
    .data!;
  const foreignIssue = (
    await f.client.projects({ projectKey: "OTHER" }).issues.post({
      title: "Foreign",
      columnId: otherProj.columns[0].id,
    })
  ).data!;
  expect(
    (
      await req(
        "/projects/HOME/factory-human-gates/coexist-foreign",
        "PUT",
        { adoptIssueId: foreignIssue.id },
        keyHeaders,
      )
    ).status,
  ).toBe(404);

  // Second issue in HOME for conflict testing.
  const secondIssue = (
    await f.client.projects({ projectKey: "HOME" }).issues.post({
      title: "Second issue",
      columnId: f.backlog.id,
    })
  ).data!;

  // First adoption succeeds without creating a new issue.
  const issuesBefore = (await db.select().from(issue)).length;
  const adopt = await req(
    "/projects/HOME/factory-human-gates/coexist-1",
    "PUT",
    { adoptIssueId: f.issueId },
    keyHeaders,
  );
  expect(adopt.status).toBe(201);
  expect(await adopt.json()).toEqual({
    id: f.issueId,
    gateKey: "coexist-1",
    revision: 1,
    created: true,
    adopted: true,
  });
  expect((await db.select().from(issue)).length).toBe(issuesBefore);

  // Identical retry returns 200 with original adopted issue ID.
  const retry = await req(
    "/projects/HOME/factory-human-gates/coexist-1",
    "PUT",
    { adoptIssueId: f.issueId },
    keyHeaders,
  );
  expect(retry.status).toBe(200);
  expect(await retry.json()).toEqual({
    id: f.issueId,
    gateKey: "coexist-1",
    revision: 1,
    created: false,
    adopted: true,
  });

  // Conflicting adoptIssueId on the same gateKey returns 409.
  expect(
    (
      await req(
        "/projects/HOME/factory-human-gates/coexist-1",
        "PUT",
        { adoptIssueId: secondIssue.id },
        keyHeaders,
      )
    ).status,
  ).toBe(409);

  // Adopting the already-adopted issue under a different gateKey returns 409.
  expect(
    (
      await req(
        "/projects/HOME/factory-human-gates/coexist-2",
        "PUT",
        { adoptIssueId: f.issueId },
        keyHeaders,
      )
    ).status,
  ).toBe(409);

  // Concurrent adoption of the same issue under two different gate keys allows only one.
  const race = await Promise.all([
    req(
      "/projects/HOME/factory-human-gates/race-a",
      "PUT",
      { adoptIssueId: secondIssue.id },
      keyHeaders,
    ),
    req(
      "/projects/HOME/factory-human-gates/race-b",
      "PUT",
      { adoptIssueId: secondIssue.id },
      keyHeaders,
    ),
  ]);
  expect(race.map((r) => r.status).sort()).toEqual([201, 409]);
});

test("run receipts record one idempotent comment per (issueId, receiptKey)", async () => {
  const f = await fixture();
  const keyHeaders = { "x-api-key": f.apply.apiKey! };
  const path = `/issues/${f.issueId}/factory-run-receipts/turn-0001`;
  const payload = {
    runId: "run-123",
    turnId: "turn-0001",
    status: "succeeded",
    summary: "Implemented Slice 1B",
    metadata: { sha: "abc123", attempts: 1 },
  };

  expect((await req(path, "PUT", payload, {})).status).toBe(401);
  expect(
    (await req(path, "PUT", payload, { "x-api-key": f.readOnly.apiKey! }))
      .status,
  ).toBe(403);
  expect((await req(path, "PUT", {}, keyHeaders)).status).toBe(400);

  // Concurrent retries post exactly one comment.
  const concurrent = await Promise.all([
    req(path, "PUT", payload, keyHeaders),
    req(path, "PUT", payload, keyHeaders),
    req(
      path,
      "PUT",
      { ...payload, metadata: { attempts: 1, sha: "abc123" } },
      keyHeaders,
    ),
  ]);
  expect(concurrent.map((r) => r.status).sort()).toEqual([200, 200, 201]);
  const results = await Promise.all(concurrent.map((r) => r.json()));
  const commentId = results[0].id;
  for (const res of results) {
    expect(res.id).toBe(commentId);
    expect(res.issueId).toBe(f.issueId);
    expect(res.receiptKey).toBe("turn-0001");
    expect(res.revision).toBe(1);
  }
  const comments = await db
    .select()
    .from(issueActivity)
    .where(
      and(
        eq(issueActivity.issueId, f.issueId),
        eq(issueActivity.kind, "comment"),
      ),
    );
  expect(comments).toHaveLength(1);
  expect(comments[0].id).toBe(commentId);
  expect(comments[0].body).toContain("turn-0001");
  expect(comments[0].body).toContain("Implemented Slice 1B");

  // Digest mismatch and revision mismatch return 409.
  expect(
    (await req(path, "PUT", { ...payload, status: "failed" }, keyHeaders))
      .status,
  ).toBe(409);
  expect(
    (await req(path, "PUT", { ...payload, expectedRevision: 2 }, keyHeaders))
      .status,
  ).toBe(409);

  // Same receiptKey on a second issue in the same project succeeds independently.
  const otherIssue = (
    await f.client.projects({ projectKey: "HOME" }).issues.post({
      title: "Other issue",
      columnId: f.backlog.id,
    })
  ).data!;
  const otherRes = await req(
    `/issues/${otherIssue.id}/factory-run-receipts/turn-0001`,
    "PUT",
    payload,
    keyHeaders,
  );
  expect(otherRes.status).toBe(201);
  expect((await otherRes.json()).id).not.toBe(commentId);
});

test("proposals upsert and decide enforce revisions, idempotency, conflicts, and atomic rollback", async () => {
  const f = await fixture();
  const applyHeaders = { "x-api-key": f.apply.apiKey! };
  const ownerHeaders = { cookie: f.owner.cookie };
  const putPath = "/projects/HOME/factory-proposals/slice-1-plan";
  const decidePath = `${putPath}/decide`;
  const proposalBody = {
    title: "Adopt Temporal + direct ATE",
    description: "Proposal summary",
    choices: ["Approve (Recommended)", "Defer"],
    columnId: f.backlog.id,
    priority: "medium",
    labelIds: [f.labelA.id],
  };

  // Deciding before creation returns 404.
  expect(
    (
      await req(
        decidePath,
        "POST",
        { decision: "approve", choice: "Approve (Recommended)" },
        ownerHeaders,
      )
    ).status,
  ).toBe(404);

  // Concurrent PUT creates one proposal issue with rendered choices.
  const createdAll = await Promise.all([
    req(putPath, "PUT", proposalBody, applyHeaders),
    req(putPath, "PUT", proposalBody, applyHeaders),
  ]);
  expect(createdAll.map((r) => r.status).sort()).toEqual([200, 201]);
  const createdJson = await Promise.all(createdAll.map((r) => r.json()));
  const proposalIssueId = createdJson[0].id;
  expect(createdJson[1].id).toBe(proposalIssueId);
  expect(createdJson[0].revision).toBe(1);
  const [storedIssue] = await db
    .select()
    .from(issue)
    .where(eq(issue.id, proposalIssueId));
  expect(storedIssue.description).toContain(
    "## Choices\n1. Approve (Recommended)\n2. Defer",
  );

  // Conflicting PUT fails with 409.
  expect(
    (
      await req(
        putPath,
        "PUT",
        { ...proposalBody, title: "Changed title" },
        applyHeaders,
      )
    ).status,
  ).toBe(409);

  // Auth & permission check on decide.
  expect(
    (await req(decidePath, "POST", { decision: "approve" }, {})).status,
  ).toBe(401);
  expect(
    (
      await req(
        decidePath,
        "POST",
        { decision: "approve" },
        { "x-api-key": f.readOnly.apiKey! },
      )
    ).status,
  ).toBe(403);

  // Wrong expectedRevision fails with 409 without side effects.
  expect(
    (
      await req(
        decidePath,
        "POST",
        { decision: "approve", expectedRevision: 2 },
        ownerHeaders,
      )
    ).status,
  ).toBe(409);

  // Atomic rollback: hard WIP limit on Todo rolls back decision comment and revision.
  await db
    .update(projectColumn)
    .set({ wipLimit: 1, wipMode: "hard" })
    .where(eq(projectColumn.id, f.todo.id));
  const occupant = (
    await f.client.projects({ projectKey: "HOME" }).issues.post({
      title: "Todo occupant",
      columnId: f.todo.id,
    })
  ).data!;
  const decidePayload = {
    decision: "approve",
    choice: "Approve (Recommended)",
    comment: "Looks good, start Slice 1.",
    columnId: f.todo.id,
    delegateUserId: f.coder.agent.userId,
    expectedRevision: 1,
    idempotencyKey: "decide-req-1",
  };
  const wipBlocked = await req(decidePath, "POST", decidePayload, ownerHeaders);
  expect(wipBlocked.status).toBe(409);
  expect(
    await db
      .select()
      .from(issueActivity)
      .where(
        and(
          eq(issueActivity.issueId, proposalIssueId),
          eq(issueActivity.kind, "comment"),
        ),
      ),
  ).toHaveLength(0);

  // Free Todo capacity, then run concurrent identical decide retries.
  expect(
    (
      await f.client
        .issues({ issueId: occupant.id })
        .patch({ columnId: f.backlog.id })
    ).status,
  ).toBe(200);
  const decideConcurrent = await Promise.all([
    req(decidePath, "POST", decidePayload, ownerHeaders),
    req(decidePath, "POST", decidePayload, ownerHeaders),
    req(decidePath, "POST", decidePayload, ownerHeaders),
  ]);
  expect(decideConcurrent.map((r) => r.status)).toEqual([200, 200, 200]);
  const decideBodies = await Promise.all(decideConcurrent.map((r) => r.json()));
  const commentId = decideBodies[0].commentId;
  for (const body of decideBodies) {
    expect(body.id).toBe(proposalIssueId);
    expect(body.commentId).toBe(commentId);
    expect(body.revision).toBe(2);
    expect(body.decision).toBe("approve");
    expect(body.choice).toBe("Approve (Recommended)");
    expect(body.decided).toBe(true);
  }
  expect(decideBodies.filter((b) => b.created)).toHaveLength(1);

  const commentsAfter = await db
    .select()
    .from(issueActivity)
    .where(
      and(
        eq(issueActivity.issueId, proposalIssueId),
        eq(issueActivity.kind, "comment"),
      ),
    );
  expect(commentsAfter).toHaveLength(1);
  expect(commentsAfter[0].actorUserId).toBe(f.owner.userId);
  expect(commentsAfter[0].body).toBe(
    "Decision: approve (Approve (Recommended))\n\nLooks good, start Slice 1.",
  );
  const [updatedIssue] = await db
    .select()
    .from(issue)
    .where(eq(issue.id, proposalIssueId));
  expect(updatedIssue.columnId).toBe(f.todo.id);
  expect(updatedIssue.delegateUserId).toBe(f.coder.agent.userId);

  // Conflicting decision, different idempotencyKey, wrong revision, or different actor all return 409.
  expect(
    (
      await req(
        decidePath,
        "POST",
        { ...decidePayload, decision: "reject" },
        ownerHeaders,
      )
    ).status,
  ).toBe(409);
  expect(
    (
      await req(
        decidePath,
        "POST",
        { ...decidePayload, idempotencyKey: "decide-req-2" },
        ownerHeaders,
      )
    ).status,
  ).toBe(409);
  expect(
    (
      await req(
        decidePath,
        "POST",
        { ...decidePayload, expectedRevision: 3 },
        ownerHeaders,
      )
    ).status,
  ).toBe(409);
  expect(
    (await req(decidePath, "POST", decidePayload, applyHeaders)).status,
  ).toBe(409);

  // Retrying the original PUT still succeeds idempotently and reports revision 2 + decided state.
  const putRetry = await req(putPath, "PUT", proposalBody, applyHeaders);
  expect(putRetry.status).toBe(200);
  expect(await putRetry.json()).toEqual({
    id: proposalIssueId,
    proposalKey: "slice-1-plan",
    revision: 2,
    created: false,
    decided: true,
    decision: "approve",
    choice: "Approve (Recommended)",
  });
});

test("factory comments post once per (issueId, idempotencyKey) and reject body mismatch", async () => {
  const f = await fixture();
  const keyHeaders = { "x-api-key": f.apply.apiKey! };
  const path = `/issues/${f.issueId}/factory-comments/comment-key-1`;

  expect((await req(path, "PUT", { body: "Hello" }, {})).status).toBe(401);
  expect(
    (
      await req(
        path,
        "PUT",
        { body: "Hello" },
        { "x-api-key": f.readOnly.apiKey! },
      )
    ).status,
  ).toBe(403);
  expect(
    (await req(path, "PUT", { body: "x".repeat(50001) }, keyHeaders)).status,
  ).toBe(400);

  const concurrent = await Promise.all([
    req(path, "PUT", { body: "Deterministic status update" }, keyHeaders),
    req(path, "PUT", { body: "Deterministic status update" }, keyHeaders),
    req(path, "PUT", { body: "Deterministic status update" }, keyHeaders),
  ]);
  expect(concurrent.map((r) => r.status).sort()).toEqual([200, 200, 201]);
  const bodies = await Promise.all(concurrent.map((r) => r.json()));
  const commentId = bodies[0].id;
  for (const body of bodies) {
    expect(body.id).toBe(commentId);
    expect(body.issueId).toBe(f.issueId);
    expect(body.idempotencyKey).toBe("comment-key-1");
    expect(body.revision).toBe(1);
  }
  expect(bodies.filter((b) => b.created)).toHaveLength(1);

  const comments = await db
    .select()
    .from(issueActivity)
    .where(
      and(
        eq(issueActivity.issueId, f.issueId),
        eq(issueActivity.kind, "comment"),
      ),
    );
  expect(comments).toHaveLength(1);
  expect(comments[0].body).toBe("Deterministic status update");

  // Body mismatch and expectedRevision mismatch return 409 Conflict.
  expect(
    (await req(path, "PUT", { body: "Mutated status update" }, keyHeaders))
      .status,
  ).toBe(409);
  expect(
    (
      await req(
        path,
        "PUT",
        { body: "Deterministic status update", expectedRevision: 2 },
        keyHeaders,
      )
    ).status,
  ).toBe(409);

  // Same key on another issue succeeds independently.
  const otherIssue = (
    await f.client.projects({ projectKey: "HOME" }).issues.post({
      title: "Second issue",
      columnId: f.backlog.id,
    })
  ).data!;
  const otherRes = await req(
    `/issues/${otherIssue.id}/factory-comments/comment-key-1`,
    "PUT",
    { body: "Different issue, same key" },
    keyHeaders,
  );
  expect(otherRes.status).toBe(201);
  expect((await otherRes.json()).id).not.toBe(commentId);
});
