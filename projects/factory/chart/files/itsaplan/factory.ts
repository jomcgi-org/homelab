// invariant: HOME-640-1
// Narrow, authenticated extension to the pinned itsaplan v1.13.0 API. Use the
// upstream services so activity, status history, notifications, schedules and
// webhook outboxes retain the same behavior as its ordinary routes.
import { createHash } from "node:crypto";
import { Elysia, t } from "elysia";
import { and, eq, inArray, sql } from "drizzle-orm";
import { db, agentRun, aiAgent, issue, label, projectColumn } from "@repo/db";
import { factoryTransaction } from "../../../packages/db/src/client";
import { guards, entityGuard } from "./shared/guards";
import { assertPermission } from "./shared/access";
import { authContext } from "./shared/auth-context";
import { HttpError, errorAnswer } from "./shared/lib";
import {
  createIssue,
  getIssue,
  getIssueProjectId,
  updateIssue,
  restoreIssue,
} from "./modules/issues/service";
import { ISSUE_TEXT_LIMIT } from "./modules/issues/model";
import { createComment } from "./modules/issues/activity";
import { getAssignTriggerAgent } from "./modules/agents/core/service";
import { startDeferred, type DeferredStart as Start } from "./factory-deferred";
import { getProjectById } from "./modules/projects/service";
import pkg from "../../../package.json";

if (pkg.version !== "1.13.0") {
  throw new Error(
    "Revalidate the deferred transaction adapter before upgrading itsaplan",
  );
}

// Startup is serialized across replicas. Upstream migrations run first in the
// init container. No additional database credential is given to the connector.
await db.transaction(async (tx) => {
  await tx.execute(sql`select pg_advisory_xact_lock(118, 118)`);
  await tx.execute(sql`
    create table if not exists factory_review_followup (
      project_id integer not null,
      finding_key text not null,
      issue_id integer not null,
      primary key (project_id, finding_key)
    )
  `);
  await tx.execute(sql`
    create table if not exists factory_deferred_start (
      issue_id integer not null references issue(id) on delete cascade,
      start_date date not null,
      actor_user_id text not null,
      delegate_user_id text not null,
      run_id integer not null,
      primary key (issue_id, start_date)
    )
  `);
  await tx.execute(sql`
    create table if not exists factory_reviewed_head (
      issue_id integer not null references issue(id) on delete cascade,
      head_sha text not null,
      primary key (issue_id, head_sha)
    )
  `);
  await tx.execute(sql`create table if not exists factory_assessment (
    parent_id integer not null references issue(id) on delete cascade,
    work_id text not null, child_id integer not null references issue(id),
    primary key(parent_id,work_id)
  )`);
  await tx.execute(sql`
    create table if not exists factory_idempotent_upsert (
      project_id integer not null,
      resource_kind text not null,
      logical_key text not null,
      authenticated_actor text not null,
      normalized_request_digest text not null,
      result_id integer not null,
      revision integer not null default 1,
      decision_state text,
      updated_at timestamptz not null default now(),
      primary key (project_id, resource_kind, logical_key)
    )
  `);
});

const conflict = (message: string) => new HttpError(409, message);

type IdempotentUpsertRow = {
  authenticatedActor: string;
  normalizedRequestDigest: string;
  resultId: number;
  revision: number;
  decisionState: string | null;
};

type StoredProposalDecision = {
  decision: string;
  choice: string | null;
  digest: string;
  idempotencyKey: string | null;
  actor: string;
  commentId: number;
  baseRevision: number;
  revision: number;
};

function canonicalJson(value: unknown): string {
  if (value === null || typeof value !== "object") {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value.map((item) => (item === undefined ? "null" : canonicalJson(item))).join(",")}]`;
  }
  const record = value as Record<string, unknown>;
  const keys = Object.keys(record)
    .filter((key) => record[key] !== undefined)
    .sort();
  return `{${keys.map((key) => `${JSON.stringify(key)}:${canonicalJson(record[key])}`).join(",")}}`;
}

function requestDigest(normalized: unknown): string {
  return createHash("sha256").update(canonicalJson(normalized)).digest("hex");
}

function sortedUniqueNumbers(values?: number[]): number[] | null {
  if (values === undefined) return null;
  return Array.from(new Set(values)).sort((a, b) => a - b);
}

async function acquireUpsertLock(
  projectId: number,
  resourceKind: string,
  logicalKey: string,
) {
  const lockKey = JSON.stringify([
    "factory_idempotent_upsert",
    projectId,
    resourceKind,
    logicalKey,
  ]);
  await db.execute(
    sql`select pg_advisory_xact_lock(hashtextextended(${lockKey}, 0))`,
  );
}

async function selectUpsertRow(
  projectId: number,
  resourceKind: string,
  logicalKey: string,
): Promise<IdempotentUpsertRow | undefined> {
  const rows = await db.execute<IdempotentUpsertRow>(sql`
    select
      authenticated_actor as "authenticatedActor",
      normalized_request_digest as "normalizedRequestDigest",
      result_id as "resultId",
      revision,
      decision_state as "decisionState"
    from factory_idempotent_upsert
    where project_id = ${projectId}
      and resource_kind = ${resourceKind}
      and logical_key = ${logicalKey}
    for update
  `);
  return rows[0];
}

async function upsertIdempotent(params: {
  projectId: number;
  resourceKind: string;
  logicalKey: string;
  authenticatedActor: string;
  normalizedRequest: unknown;
  expectedRevision?: number;
  create: () => Promise<{
    resultId: number;
    revision?: number;
    decisionState?: string | null;
  }>;
}): Promise<{
  id: number;
  revision: number;
  created: boolean;
  decisionState: string | null;
}> {
  const digest = requestDigest(params.normalizedRequest);
  return factoryTransaction(async () => {
    await acquireUpsertLock(
      params.projectId,
      params.resourceKind,
      params.logicalKey,
    );
    const existing = await selectUpsertRow(
      params.projectId,
      params.resourceKind,
      params.logicalKey,
    );
    if (existing) {
      if (
        params.expectedRevision !== undefined &&
        existing.revision !== params.expectedRevision
      ) {
        throw conflict(
          `Revision mismatch: expected ${params.expectedRevision}, current ${existing.revision}`,
        );
      }
      if (existing.normalizedRequestDigest !== digest) {
        throw conflict(
          `Idempotency key ${params.logicalKey} already bound to a different request payload`,
        );
      }
      return {
        id: existing.resultId,
        revision: existing.revision,
        created: false,
        decisionState: existing.decisionState,
      };
    }
    if (
      params.expectedRevision !== undefined &&
      params.expectedRevision !== 0
    ) {
      throw conflict(
        `Revision mismatch: expected ${params.expectedRevision}, current 0`,
      );
    }
    const created = await params.create();
    const revision = created.revision ?? 1;
    const decisionState = created.decisionState ?? null;
    await db.execute(sql`
      insert into factory_idempotent_upsert (
        project_id,
        resource_kind,
        logical_key,
        authenticated_actor,
        normalized_request_digest,
        result_id,
        revision,
        decision_state
      )
      values (
        ${params.projectId},
        ${params.resourceKind},
        ${params.logicalKey},
        ${params.authenticatedActor},
        ${digest},
        ${created.resultId},
        ${revision},
        ${decisionState}
      )
    `);
    return {
      id: created.resultId,
      revision,
      created: true,
      decisionState,
    };
  });
}

async function resolveDefaultBacklogColumn(
  projectId: number,
  requested?: number,
): Promise<number> {
  if (requested !== undefined) return requested;
  const rows = await db.execute<{ id: number }>(sql`
    select id from project_column
    where project_id = ${projectId} and state_type = 'backlog'
    order by position, id
    limit 1
  `);
  if (!rows[0]) throw conflict("Project has no backlog column");
  return rows[0].id;
}
// INTSEC sync finding keys. A GitHub advisory ID uses its own alphabet only.
const SEMGREP_FINDING =
  "^((sast|sca)/[0-9]+|secrets/[A-Za-z0-9._~%-]+" +
  "|dependabot/GHSA(-[23456789cfghjmpqrvwx]{4}){3})$";
const api = {
  transaction: factoryTransaction,
  conflict,
  async lockIssue(id: number) {
    await db
      .select({ id: issue.id })
      .from(issue)
      .where(eq(issue.id, id))
      .for("update");
  },
  async receipt(r: Start) {
    const rows = await db.execute<{
      actorUserId: string;
      delegateUserId: string;
      runId: number;
    }>(sql`
      select actor_user_id as "actorUserId", delegate_user_id as "delegateUserId", run_id as "runId"
      from factory_deferred_start where issue_id = ${r.issueId} and start_date = ${r.startDate}::date
    `);
    return rows[0];
  },
  async hasRun(id: number, r: Start) {
    const rows = await db
      .select({ id: agentRun.id })
      .from(agentRun)
      .innerJoin(aiAgent, eq(aiAgent.id, agentRun.agentId))
      .where(
        and(
          eq(agentRun.id, id),
          eq(agentRun.issueId, r.issueId),
          eq(agentRun.projectId, r.projectId),
          eq(aiAgent.userId, r.delegateUserId),
          eq(agentRun.trigger, "delegation"),
        ),
      );
    return rows.length === 1;
  },
  async eligible(r: Start) {
    const current = await getIssue(r.issueId);
    const columns = await db
      .select()
      .from(projectColumn)
      .where(eq(projectColumn.projectId, r.projectId));
    const labels = await db
      .select()
      .from(label)
      .where(and(eq(label.projectId, r.projectId), eq(label.name, "deferred")));
    const backlog = columns.find(
      (c) => c.name === "Backlog" && c.stateType === "backlog",
    );
    const todo = columns.find(
      (c) => c.name === "Todo" && c.stateType === "unstarted",
    );
    if (
      !current ||
      !backlog ||
      !todo ||
      current.projectId !== r.projectId ||
      current.columnId !== backlog.id ||
      current.delegateUserId !== null ||
      current.archivedAt !== null ||
      current.startDate !== r.startDate ||
      r.startDate > new Date().toISOString().slice(0, 10) ||
      !labels.some((l) => current.labelIds.includes(l.id))
    ) {
      throw conflict("Issue is no longer eligible for its deferred start");
    }
    const agent = await getAssignTriggerAgent(
      r.projectId,
      r.delegateUserId,
      r.actorUserId,
    );
    if (!agent || r.delegateUserId === r.actorUserId) {
      throw conflict(
        "Coding agent does not accept delegation from this coordinator",
      );
    }
    return { todoId: todo.id, agentId: agent.id };
  },
  comment: createComment,
  update: updateIssue,
  async runs(issueId: number, agentId: number) {
    return (
      await db
        .select({ id: agentRun.id })
        .from(agentRun)
        .where(
          and(
            eq(agentRun.issueId, issueId),
            eq(agentRun.agentId, agentId),
            eq(agentRun.trigger, "delegation"),
          ),
        )
    ).map((row) => row.id);
  },
  async saveReceipt(r: Start, runId: number) {
    await db.execute(sql`
      insert into factory_deferred_start (issue_id, start_date, actor_user_id, delegate_user_id, run_id)
      values (${r.issueId}, ${r.startDate}::date, ${r.actorUserId}, ${r.delegateUserId}, ${runId})
    `);
  },
};

export const factoryRoutes = new Elysia({ name: "factory-deferred" })
  .use(authContext)
  .use(guards)
  .onError(({ code, error, set }) => {
    const answer = errorAnswer(code, error);
    set.status = answer.status;
    return answer.body;
  })
  .macro({
    workItem: entityGuard("work_items", "Issue not found", (p) =>
      getIssueProjectId(Number(p.issueId)),
    ),
  })
  .get(
    "/issues/:issueId/factory-run-phases",
    async ({ params, projectId, user, set }) => {
      await assertPermission(projectId, user, "ai_agents", "read");
      set.headers["cache-control"] = "no-store";
      const endpoint = process.env.FACTORY_RUN_PHASE_URL;
      if (!endpoint) throw new HttpError(503, "Factory run phases unavailable");
      const url = new URL(endpoint);
      url.searchParams.set("issueId", String(params.issueId));
      let response: Response;
      try {
        response = await fetch(url, {
          signal: AbortSignal.timeout(2000),
          redirect: "error",
        });
      } catch {
        throw new HttpError(503, "Factory run phases unavailable");
      }
      if (!response.ok)
        throw new HttpError(503, "Factory run phases unavailable");
      const phases = (await response.json()) as {
        items: {
          runId: number;
          attempt: number;
          phase: string;
          reason: string;
        }[];
      };
      if (!phases.items.length) return { items: [] };
      const runs = await db.execute<{
        id: number;
        attempts: number;
        status: string;
        leased: boolean;
      }>(sql`
        select r.id, r.attempts, r.status,
          (r.status = 'pending' and r.next_attempt_at > now()
            and r.execution_started_at is not null) as leased
        from agent_run r
        join issue i on i.id = r.issue_id and i.project_id = r.project_id
        where r.issue_id = ${params.issueId} and r.project_id = ${projectId}
          and r.document_id is null
          and r.id in (${sql.join(
            phases.items.map((phase) => sql`${phase.runId}`),
            sql`, `,
          )})
      `);
      const attempts = new Map(Array.from(runs, (row) => [row.id, row]));
      return {
        items: phases.items.filter((phase) => {
          const run = attempts.get(phase.runId);
          if (!run || run.attempts !== phase.attempt) return false;
          // A lease may lapse or a result may reach itsaplan before the
          // connector closes its outbox. Keep the same attempt visible.
          return (
            run.leased ||
            (phase.phase === "finishing" &&
              (run.status === "pending" ||
                run.status === "success" ||
                run.status === "failed"))
          );
        }),
      };
    },
    {
      workItem: "read",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
    },
  )
  .get(
    "/issues/:issueId/factory-review",
    async ({ params, projectId, user, set }) => {
      await assertPermission(projectId, user, "ai_agents", "read");
      set.headers["cache-control"] = "no-store";
      const endpoint = process.env.FACTORY_RUN_PHASE_URL;
      if (!endpoint) throw new HttpError(503, "Review queue unavailable");
      const url = new URL("issue-review", endpoint);
      url.searchParams.set("issueId", String(params.issueId));
      let review: unknown;
      try {
        const response = await fetch(url, {
          signal: AbortSignal.timeout(2000),
          redirect: "error",
        });
        if (!response.ok) throw new Error("Review queue unavailable");
        review = await response.json();
      } catch {
        throw new HttpError(503, "Review queue unavailable");
      }
      if ((await getIssueProjectId(params.issueId)) !== projectId)
        throw new HttpError(404, "Issue not found");
      return review;
    },
    {
      workItem: "read",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
    },
  )
  .get(
    "/projects/:projectKey/factory-completed",
    async ({ project, query, set }) => {
      set.headers["cache-control"] = "no-store";
      return db.execute(sql`select distinct i.id,i.title from issue i
        join issue_activity a on a.issue_id=i.id
        where i.project_id=${project.id} and a.kind='activity' and a.action='status'
        and a.payload #>> '{to,stateType}'='completed'
        and a.created_at >= (${query.end}::timestamptz - interval '24 hours')
        and a.created_at < ${query.end}::timestamptz
        order by i.id`);
    },
    {
      permission: ["work_items", "read"],
      params: t.Object({ projectKey: t.String({ minLength: 1 }) }),
      query: t.Object({
        end: t.String({ format: "date-time" }),
      }),
    },
  )
  .get(
    "/projects/:projectKey/factory-review-queue",
    async ({ project, user, set }) => {
      await assertPermission(project.id, user, "ai_agents", "read");
      await assertPermission(project.id, user, "work_items", "read");
      set.headers["cache-control"] = "no-store";
      const endpoint = process.env.FACTORY_RUN_PHASE_URL;
      if (!endpoint) throw new HttpError(503, "Review queue unavailable");
      const url = new URL("project-reviews", endpoint);
      url.searchParams.set("project", project.key);
      let queue: {
        observedAt: string;
        complete: boolean;
        items: {
          issueId: number;
          pullRequest: number;
          head: string;
          phase: "queued" | "reviewing" | "quota-held";
          position?: number;
        }[];
      };
      try {
        const response = await fetch(url, {
          signal: AbortSignal.timeout(2000),
          redirect: "error",
        });
        if (!response.ok) throw new Error("Review queue unavailable");
        queue = await response.json();
      } catch {
        throw new HttpError(503, "Review queue unavailable");
      }
      const { observedAt, complete, items } = queue;
      if (!items.length) return { observedAt, complete, items: [] };
      const rows = await db
        .select({
          id: issue.id,
          sequenceNumber: issue.sequenceNumber,
          title: issue.title,
        })
        .from(issue)
        .where(
          and(
            eq(issue.projectId, project.id),
            inArray(
              issue.id,
              items.map((r) => r.issueId),
            ),
          ),
        );
      const visible = new Map(rows.map((row) => [row.id, row]));
      return {
        observedAt,
        complete,
        items: items.flatMap((r) => {
          const row = visible.get(r.issueId);
          return row
            ? [{ ...r, sequenceNumber: row.sequenceNumber, title: row.title }]
            : [];
        }),
      };
    },
    {
      memberAdmin: ["ai_agents", "read"],
      params: t.Object({ projectKey: t.String({ minLength: 1 }) }),
    },
  )
  .post(
    "/projects/:projectKey/factory-review-followups",
    async ({ project, user, body }) =>
      factoryTransaction(async () => {
        const coordinator = process.env.FACTORY_COORDINATOR;
        const actor = user!.id;
        if (!coordinator)
          throw new HttpError(403, "Factory coordinator is not configured");
        const authorized = await db.execute(sql`
          select a.user_id from ai_agent a join project p on p.team_id = a.team_id
          where p.id = ${project.id} and a.username = ${coordinator} and a.user_id = ${actor}
        `);
        if (!authorized.length)
          throw new HttpError(
            403,
            "Only the configured coordinator can file review follow-ups",
          );
        const { key, ...input } = body;
        await db.execute(
          sql`select pg_advisory_xact_lock(${project.id}::integer, hashtext(${key}))`,
        );
        const rows = await db.execute<{ id: number }>(sql`
        select issue_id as id from factory_review_followup
        where project_id = ${project.id} and finding_key = ${key}
      `);
        if (rows[0]) return rows[0];
        const created = await createIssue(project, input, user!.id);
        await db.execute(sql`
        insert into factory_review_followup (project_id, finding_key, issue_id)
        values (${project.id}, ${key}, ${created.id})
      `);
        return { id: created.id };
      }),
    {
      permission: ["work_items", "create"],
      body: t.Object({
        key: t.String({ minLength: 1, maxLength: 2048 }),
        title: t.String({ minLength: 1 }),
        description: t.String(),
        columnId: t.Integer({ minimum: 1 }),
      }),
    },
  )
  .post(
    "/issues/:issueId/factory-assessment",
    async ({ params, body, user, projectId }) =>
      factoryTransaction(async () => {
        await assertPermission(projectId, user, "work_items", "read");
        const parentId = params.issueId;
        await api.lockIssue(parentId);
        const parent = await getIssue(parentId);
        if (!parent || parent.projectId !== projectId)
          throw conflict("Assessment parent moved");
        const receipt = await db.execute<{ child_id: number }>(
          sql`select child_id from factory_assessment where parent_id=${parentId} and work_id=${body.workId}`,
        );
        if (receipt.length) {
          const childId = receipt[0].child_id;
          await api.lockIssue(childId);
          if ((await getIssueProjectId(childId)) !== projectId)
            throw new HttpError(404, "Assessment unavailable");
          return getIssue(childId);
        }
        const scope = await getProjectById(projectId);
        const [backlog] = await db
          .select()
          .from(projectColumn)
          .where(
            and(
              eq(projectColumn.projectId, projectId),
              eq(projectColumn.name, "Backlog"),
              eq(projectColumn.stateType, "backlog"),
            ),
          );
        if (!backlog || !scope) throw conflict("Missing assessment Backlog");
        const title = Array.from(
          "Assess " + parent.identifier + ": " + parent.title,
        )
          .slice(0, 255)
          .join("");
        const child = await createIssue(
          scope,
          {
            title,
            columnId: backlog.id,
            description:
              "<!-- factory-assessment work-item=" + body.workId + " -->",
          },
          user!.id,
        );
        await db.execute(
          sql`insert into factory_assessment(parent_id,work_id,child_id) values (${parentId},${body.workId},${child.id})`,
        );
        return getIssue(child.id);
      }),
    {
      workItem: "create",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
      body: t.Object({ workId: t.String({ pattern: "^[1-9][0-9]{0,18}$" }) }),
    },
  )
  .post(
    "/issues/:issueId/factory-deferred-start",
    async ({ params, body, user, projectId }) => {
      if (projectId !== body.projectId) throw conflict("Issue changed project");
      return startDeferred(api, {
        ...body,
        projectId,
        issueId: params.issueId,
        actorUserId: user!.id,
        key: `deferred/${params.issueId}/${body.startDate}`,
      });
    },
    {
      workItem: "edit",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
      body: t.Object({
        projectId: t.Integer({ minimum: 1 }),
        startDate: t.String({ format: "date" }),
        delegateUserId: t.String({ minLength: 1 }),
      }),
    },
  )
  .post(
    "/issues/:issueId/factory-reviewing",
    async ({ params, body, user, projectId }) => {
      const id = params.issueId;
      const actor = user!.id;
      return factoryTransaction(async () => {
        const owned = await db.execute<{
          columnId: number;
          applied: boolean;
        }>(sql`
          select i.column_id as "columnId", exists (
            select 1 from factory_reviewed_head h where h.issue_id = i.id
              and h.head_sha = ${body.head}
          ) as applied from issue i
          join project p on p.id = i.project_id
          join ai_agent a on a.team_id = p.team_id and a.user_id = ${actor}
          where i.id = ${id} and p.id = ${projectId} and p.key = 'HOME'
            and a.username = 'factory-coordinator'
          for update of i
        `);
        if (!owned.length) throw new HttpError(403, "Review transition denied");
        if (owned[0].applied) return { moved: false, settled: true };

        const columns = await db.execute<{ id: number; name: string }>(sql`
          select c.id, c.name from project_column c where c.project_id = ${projectId}
            and c.state_type = 'started' and c.name in ('In Progress', 'Reviewing')
          for share of c
        `);
        const names = new Map(Array.from(columns, (c) => [c.name, c.id]));
        const reviewing = names.get("Reviewing");
        if (!reviewing || !names.has("In Progress"))
          throw new HttpError(503, "Review workflow columns unavailable");
        if (owned[0].columnId !== names.get("In Progress"))
          return { moved: false, settled: false };
        const blocked = await db.execute(sql`
          select 1 from issue i where i.id = ${id} and (
            i.archived_at is not null
            or exists (
              select 1 from issue_label il join label l on l.id = il.label_id
              where il.issue_id = i.id and lower(l.name) in ('human', 'needs-human')
            )
          )
        `);
        if (blocked.length) return { moved: false, settled: false };

        const inserted = await db.execute(sql`
          insert into factory_reviewed_head (issue_id, head_sha) values (${id}, ${body.head})
          on conflict do nothing returning issue_id
        `);
        if (!inserted.length) return { moved: false, settled: true };
        await updateIssue(id, { columnId: reviewing }, actor);
        return { moved: true, settled: true };
      });
    },
    {
      workItem: "edit",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
      body: t.Object({ head: t.String({ pattern: "^[0-9a-f]{40}$" }) }),
    },
  )
  .post(
    // invariant: HOME-392-1
    "/projects/:projectKey/factory-semgrep",
    async ({ project, user, body, set }) => {
      if (process.env.FACTORY_INTSEC_SYNC !== "true")
        throw new HttpError(404, "Sync disabled");
      const actor = user!.id;
      const scope = await db.execute<{ labelId: number; columnId: number }>(sql`
        select l.id as "labelId", c.id as "columnId" from ai_agent a
        join label l on l.project_id = ${project.id} and l.name = 'semgrep'
        join project_column c on c.project_id = l.project_id and c.state_type = 'backlog'
        where a.team_id = ${project.teamId} and a.username = 'intsec-sync'
          and a.user_id = ${actor} and ${project.key}::text = 'INTSEC'
        order by c.position, c.id limit 1
      `);
      if (!scope.length) throw new HttpError(403, "Sync scope required");
      if (!body.description.startsWith(`Semgrep finding ID: ${body.finding}\n`))
        throw conflict("Invalid finding identity");
      set.status = 201;
      return createIssue(
        project,
        {
          title: `Semgrep ${body.finding}`,
          description: body.description,
          columnId: scope[0].columnId,
          labelIds: [scope[0].labelId],
        },
        actor,
      );
    },
    {
      permission: ["work_items", "read"],
      body: t.Object({
        finding: t.String({ pattern: SEMGREP_FINDING }),
        description: t.String({ maxLength: ISSUE_TEXT_LIMIT }),
      }),
    },
  )
  .patch(
    "/issues/:issueId/factory-semgrep",
    async ({ params, body, user, projectId }) => {
      if (process.env.FACTORY_INTSEC_SYNC !== "true")
        throw new HttpError(404, "Sync disabled");
      const id = params.issueId;
      const actor = user!.id;
      const marker = `Semgrep finding ID: ${body.finding}\n`;
      return factoryTransaction(async () => {
        const owned = await db.execute(sql`
          select i.id from issue i
          join project p on p.id = i.project_id
          join ai_agent a on a.team_id = p.team_id and a.username = 'intsec-sync'
          join issue_activity h on h.issue_id = i.id and h.kind = 'activity' and h.action = 'created'
          join issue_label il on il.issue_id = i.id
          join label l on l.id = il.label_id and l.project_id = p.id
          where i.id = ${id} and p.id = ${projectId} and p.key = 'INTSEC'
            and a.user_id = ${actor} and h.actor_user_id = a.user_id
            and l.name = 'semgrep' and starts_with(i.description, ${marker})
          for update of i, il, l
        `);
        if (!owned.length)
          throw new HttpError(403, "Finding is not owned by sync");
        if (
          body.description !== undefined &&
          !body.description.startsWith(marker)
        )
          throw conflict("Finding identity changed");
        if (body.columnId !== undefined) {
          const column = await db.execute(sql`
            select id from project_column where id = ${body.columnId}
            and project_id = ${projectId} and state_type in ('backlog','completed') for share
          `);
          if (!column.length) throw conflict("Invalid finding destination");
          // A column move can run the project's subtask automations, which
          // move the parent or subtasks without this route's ownership check.
          // So a finding linked to another issue is never moved here.
          const related = await db.execute(sql`
            select 1 from issue
            where (id = ${id} and parent_id is not null) or parent_id = ${id}
            limit 1
          `);
          if (related.length)
            throw conflict("Finding has a parent or subtasks");
        }
        // Upstream's single-row service leaves archived subtasks untouched.
        if (body.restore) await restoreIssue(id, actor);
        const patch = {
          ...(body.title !== undefined && { title: body.title }),
          ...(body.description !== undefined && {
            description: body.description,
          }),
          ...(body.columnId !== undefined && { columnId: body.columnId }),
        };
        if (Object.keys(patch).length) await updateIssue(id, patch, actor);
        return { ok: true };
      });
    },
    {
      workItem: "read",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
      body: t.Object({
        finding: t.String({ pattern: SEMGREP_FINDING }),
        title: t.Optional(t.String()),
        description: t.Optional(t.String()),
        columnId: t.Optional(t.Integer()),
        restore: t.Optional(t.Boolean()),
      }),
    },
  )
  .put(
    "/projects/:projectKey/factory-human-gates/:gateKey",
    async ({ project, params, body, user, set }) => {
      const actor = user!.id;
      if (body.adoptIssueId !== undefined) {
        await assertPermission(project.id, user, "work_items", "read");
      } else if (!body.title) {
        throw new HttpError(
          400,
          "title is required when adoptIssueId is not provided",
        );
      }
      const labelIds = sortedUniqueNumbers(body.labelIds);
      const normalizedRequest = {
        adoptIssueId: body.adoptIssueId ?? null,
        title: body.title ?? null,
        description: body.description ?? "",
        columnId: body.columnId ?? null,
        priority: body.priority ?? null,
        assigneeUserId: body.assigneeUserId ?? null,
        delegateUserId: body.delegateUserId ?? null,
        parentId: body.parentId ?? null,
        labelIds,
      };
      const result = await upsertIdempotent({
        projectId: project.id,
        resourceKind: "human_gate",
        logicalKey: params.gateKey,
        authenticatedActor: actor,
        normalizedRequest,
        expectedRevision: body.expectedRevision,
        create: async () => {
          if (body.adoptIssueId !== undefined) {
            await api.lockIssue(body.adoptIssueId);
            const target = await getIssue(body.adoptIssueId);
            if (!target || target.projectId !== project.id) {
              throw new HttpError(404, "Adopted issue not found in project");
            }
            const claimed = await db.execute<{ logicalKey: string }>(sql`
              select logical_key as "logicalKey"
              from factory_idempotent_upsert
              where project_id = ${project.id}
                and resource_kind = 'human_gate'
                and result_id = ${body.adoptIssueId}
              limit 1
            `);
            if (claimed.length) {
              throw conflict(
                `Issue ${body.adoptIssueId} is already adopted by another human gate`,
              );
            }
            return { resultId: target.id };
          }
          const columnId = await resolveDefaultBacklogColumn(
            project.id,
            body.columnId,
          );
          const created = await createIssue(
            project,
            {
              title: body.title!,
              description: body.description ?? "",
              columnId,
              ...(body.priority !== undefined && { priority: body.priority }),
              ...(body.assigneeUserId !== undefined && {
                assigneeUserId: body.assigneeUserId,
              }),
              ...(body.delegateUserId !== undefined && {
                delegateUserId: body.delegateUserId,
              }),
              ...(body.parentId !== undefined && { parentId: body.parentId }),
              ...(labelIds !== null && { labelIds }),
            },
            actor,
          );
          return { resultId: created.id };
        },
      });
      set.status = result.created ? 201 : 200;
      return {
        id: result.id,
        gateKey: params.gateKey,
        revision: result.revision,
        created: result.created,
        adopted: body.adoptIssueId !== undefined,
      };
    },
    {
      permission: ["work_items", "create"],
      params: t.Object({
        projectKey: t.String({ minLength: 1 }),
        gateKey: t.String({ minLength: 1, maxLength: 512 }),
      }),
      body: t.Object({
        title: t.Optional(t.String({ minLength: 1, maxLength: 500 })),
        description: t.Optional(t.String({ maxLength: ISSUE_TEXT_LIMIT })),
        columnId: t.Optional(t.Integer({ minimum: 1 })),
        priority: t.Optional(t.Nullable(t.String({ maxLength: 32 }))),
        assigneeUserId: t.Optional(t.Nullable(t.String({ minLength: 1 }))),
        delegateUserId: t.Optional(t.Nullable(t.String({ minLength: 1 }))),
        parentId: t.Optional(t.Nullable(t.Integer({ minimum: 1 }))),
        labelIds: t.Optional(t.Array(t.Integer({ minimum: 1 }))),
        adoptIssueId: t.Optional(t.Integer({ minimum: 1 })),
        expectedRevision: t.Optional(t.Integer({ minimum: 0 })),
      }),
    },
  )
  .put(
    "/issues/:issueId/factory-run-receipts/:receiptKey",
    async ({ params, body, user, projectId, set }) => {
      const actor = user!.id;
      if (
        body.body === undefined &&
        body.runId === undefined &&
        body.turnId === undefined &&
        body.status === undefined &&
        body.summary === undefined
      ) {
        throw new HttpError(
          400,
          "Receipt body or structured fields are required",
        );
      }
      let commentBody: string;
      if (body.body !== undefined) {
        commentBody = body.body;
      } else {
        const lines = [`Factory run receipt: \`${params.receiptKey}\``];
        if (body.status !== undefined) lines.push(`Status: ${body.status}`);
        if (body.runId !== undefined) lines.push(`Run: \`${body.runId}\``);
        if (body.turnId !== undefined) lines.push(`Turn: \`${body.turnId}\``);
        if (body.summary !== undefined && body.summary.length > 0) {
          lines.push("", body.summary);
        }
        if (
          body.metadata !== undefined &&
          Object.keys(body.metadata).length > 0
        ) {
          lines.push("", "```json", canonicalJson(body.metadata), "```");
        }
        commentBody = lines.join("\n");
        if (commentBody.length > ISSUE_TEXT_LIMIT) {
          throw new HttpError(400, "Receipt comment exceeds text limit");
        }
      }
      const normalizedRequest = {
        issueId: params.issueId,
        body: body.body ?? null,
        runId: body.runId ?? null,
        turnId: body.turnId ?? null,
        status: body.status ?? null,
        summary: body.summary ?? null,
        metadata: body.metadata ?? null,
      };
      const result = await upsertIdempotent({
        projectId,
        resourceKind: "run_receipt",
        logicalKey: `${params.issueId}:${params.receiptKey}`,
        authenticatedActor: actor,
        normalizedRequest,
        expectedRevision: body.expectedRevision,
        create: async () => {
          if ((await getIssueProjectId(params.issueId)) !== projectId) {
            throw new HttpError(404, "Issue not found");
          }
          const comment = await createComment({
            issueId: params.issueId,
            actorUserId: actor,
            body: commentBody,
          });
          return { resultId: comment.id };
        },
      });
      set.status = result.created ? 201 : 200;
      return {
        id: result.id,
        issueId: params.issueId,
        receiptKey: params.receiptKey,
        revision: result.revision,
        created: result.created,
      };
    },
    {
      workItem: "edit",
      params: t.Object({
        issueId: t.Numeric({ minimum: 1 }),
        receiptKey: t.String({ minLength: 1, maxLength: 512 }),
      }),
      body: t.Object({
        body: t.Optional(
          t.String({ minLength: 1, maxLength: ISSUE_TEXT_LIMIT }),
        ),
        runId: t.Optional(t.String({ minLength: 1, maxLength: 256 })),
        turnId: t.Optional(t.String({ minLength: 1, maxLength: 256 })),
        status: t.Optional(t.String({ minLength: 1, maxLength: 128 })),
        summary: t.Optional(t.String({ maxLength: ISSUE_TEXT_LIMIT })),
        metadata: t.Optional(t.Record(t.String(), t.Unknown())),
        expectedRevision: t.Optional(t.Integer({ minimum: 0 })),
      }),
    },
  )
  .put(
    "/projects/:projectKey/factory-proposals/:proposalKey",
    async ({ project, params, body, user, set }) => {
      const actor = user!.id;
      const labelIds = sortedUniqueNumbers(body.labelIds);
      let description = body.description ?? "";
      if (body.choices && body.choices.length > 0) {
        const renderedChoices =
          "## Choices\n" +
          body.choices.map((c, idx) => `${idx + 1}. ${c}`).join("\n");
        description =
          description.length > 0
            ? `${description}\n\n${renderedChoices}`
            : renderedChoices;
        if (description.length > ISSUE_TEXT_LIMIT) {
          throw new HttpError(400, "Proposal description exceeds text limit");
        }
      }
      const normalizedRequest = {
        title: body.title,
        description: body.description ?? "",
        choices: body.choices ?? null,
        columnId: body.columnId ?? null,
        priority: body.priority ?? null,
        assigneeUserId: body.assigneeUserId ?? null,
        delegateUserId: body.delegateUserId ?? null,
        parentId: body.parentId ?? null,
        labelIds,
      };
      const result = await upsertIdempotent({
        projectId: project.id,
        resourceKind: "proposal",
        logicalKey: params.proposalKey,
        authenticatedActor: actor,
        normalizedRequest,
        expectedRevision: body.expectedRevision,
        create: async () => {
          const columnId = await resolveDefaultBacklogColumn(
            project.id,
            body.columnId,
          );
          const created = await createIssue(
            project,
            {
              title: body.title,
              description,
              columnId,
              ...(body.priority !== undefined && { priority: body.priority }),
              ...(body.assigneeUserId !== undefined && {
                assigneeUserId: body.assigneeUserId,
              }),
              ...(body.delegateUserId !== undefined && {
                delegateUserId: body.delegateUserId,
              }),
              ...(body.parentId !== undefined && { parentId: body.parentId }),
              ...(labelIds !== null && { labelIds }),
            },
            actor,
          );
          return { resultId: created.id };
        },
      });
      set.status = result.created ? 201 : 200;
      const decision = result.decisionState
        ? (JSON.parse(result.decisionState) as StoredProposalDecision)
        : null;
      return {
        id: result.id,
        proposalKey: params.proposalKey,
        revision: result.revision,
        created: result.created,
        decided: decision !== null,
        ...(decision !== null && {
          decision: decision.decision,
          choice: decision.choice,
        }),
      };
    },
    {
      permission: ["work_items", "create"],
      params: t.Object({
        projectKey: t.String({ minLength: 1 }),
        proposalKey: t.String({ minLength: 1, maxLength: 512 }),
      }),
      body: t.Object({
        title: t.String({ minLength: 1, maxLength: 500 }),
        description: t.Optional(t.String({ maxLength: ISSUE_TEXT_LIMIT })),
        choices: t.Optional(
          t.Array(t.String({ minLength: 1, maxLength: 500 }), {
            minItems: 1,
            maxLength: 20,
          }),
        ),
        columnId: t.Optional(t.Integer({ minimum: 1 })),
        priority: t.Optional(t.Nullable(t.String({ maxLength: 32 }))),
        assigneeUserId: t.Optional(t.Nullable(t.String({ minLength: 1 }))),
        delegateUserId: t.Optional(t.Nullable(t.String({ minLength: 1 }))),
        parentId: t.Optional(t.Nullable(t.Integer({ minimum: 1 }))),
        labelIds: t.Optional(t.Array(t.Integer({ minimum: 1 }))),
        expectedRevision: t.Optional(t.Integer({ minimum: 0 })),
      }),
    },
  )
  .post(
    "/projects/:projectKey/factory-proposals/:proposalKey/decide",
    async ({ project, params, body, user, set }) => {
      await assertPermission(project.id, user, "work_items", "read");
      const actor = user!.id;
      const decisionDigest = requestDigest({
        decision: body.decision,
        choice: body.choice ?? null,
        comment: body.comment ?? null,
        columnId: body.columnId ?? null,
        assigneeUserId:
          body.assigneeUserId === undefined ? "__unset__" : body.assigneeUserId,
        delegateUserId:
          body.delegateUserId === undefined ? "__unset__" : body.delegateUserId,
      });
      const headerLine =
        body.choice !== undefined
          ? `Decision: ${body.decision} (${body.choice})`
          : `Decision: ${body.decision}`;
      const commentBody =
        body.comment !== undefined && body.comment.length > 0
          ? `${headerLine}\n\n${body.comment}`
          : headerLine;
      if (commentBody.length > ISSUE_TEXT_LIMIT) {
        throw new HttpError(400, "Decision comment exceeds text limit");
      }

      const outcome = await factoryTransaction(async () => {
        await acquireUpsertLock(project.id, "proposal", params.proposalKey);
        const proposal = await selectUpsertRow(
          project.id,
          "proposal",
          params.proposalKey,
        );
        if (!proposal) {
          throw new HttpError(404, "Proposal not found");
        }
        if ((await getIssueProjectId(proposal.resultId)) !== project.id) {
          throw new HttpError(404, "Proposal issue not found");
        }
        if (proposal.decisionState !== null) {
          const prev = JSON.parse(
            proposal.decisionState,
          ) as StoredProposalDecision;
          const sameKey =
            body.idempotencyKey === undefined
              ? prev.idempotencyKey === null
              : prev.idempotencyKey === body.idempotencyKey;
          const validRevision =
            body.expectedRevision === undefined ||
            body.expectedRevision === prev.baseRevision ||
            body.expectedRevision === prev.revision;
          if (!validRevision) {
            throw conflict(
              `Revision mismatch: expected ${body.expectedRevision}, current ${prev.revision}`,
            );
          }
          if (
            prev.digest !== decisionDigest ||
            !sameKey ||
            prev.actor !== actor
          ) {
            throw conflict(
              `Proposal ${params.proposalKey} already decided with a conflicting decision`,
            );
          }
          return {
            id: proposal.resultId,
            commentId: prev.commentId,
            proposalKey: params.proposalKey,
            decision: prev.decision,
            choice: prev.choice,
            revision: prev.revision,
            decided: true,
            created: false,
          };
        }
        if (
          body.expectedRevision !== undefined &&
          body.expectedRevision !== proposal.revision
        ) {
          throw conflict(
            `Revision mismatch: expected ${body.expectedRevision}, current ${proposal.revision}`,
          );
        }

        const comment = await createComment({
          issueId: proposal.resultId,
          actorUserId: actor,
          body: commentBody,
        });
        const patch = {
          ...(body.columnId !== undefined && { columnId: body.columnId }),
          ...(body.assigneeUserId !== undefined && {
            assigneeUserId: body.assigneeUserId,
          }),
          ...(body.delegateUserId !== undefined && {
            delegateUserId: body.delegateUserId,
          }),
        };
        if (Object.keys(patch).length > 0) {
          await updateIssue(proposal.resultId, patch, actor);
        }
        const nextRevision = proposal.revision + 1;
        const stored: StoredProposalDecision = {
          decision: body.decision,
          choice: body.choice ?? null,
          digest: decisionDigest,
          idempotencyKey: body.idempotencyKey ?? null,
          actor,
          commentId: comment.id,
          baseRevision: proposal.revision,
          revision: nextRevision,
        };
        await db.execute(sql`
          update factory_idempotent_upsert
          set revision = ${nextRevision},
              decision_state = ${JSON.stringify(stored)},
              updated_at = now()
          where project_id = ${project.id}
            and resource_kind = 'proposal'
            and logical_key = ${params.proposalKey}
        `);
        return {
          id: proposal.resultId,
          commentId: comment.id,
          proposalKey: params.proposalKey,
          decision: stored.decision,
          choice: stored.choice,
          revision: nextRevision,
          decided: true,
          created: true,
        };
      });
      set.status = 200;
      return outcome;
    },
    {
      permission: ["work_items", "edit"],
      params: t.Object({
        projectKey: t.String({ minLength: 1 }),
        proposalKey: t.String({ minLength: 1, maxLength: 512 }),
      }),
      body: t.Object({
        decision: t.String({ minLength: 1, maxLength: 128 }),
        choice: t.Optional(t.String({ minLength: 1, maxLength: 500 })),
        comment: t.Optional(t.String({ maxLength: ISSUE_TEXT_LIMIT })),
        columnId: t.Optional(t.Integer({ minimum: 1 })),
        assigneeUserId: t.Optional(t.Nullable(t.String({ minLength: 1 }))),
        delegateUserId: t.Optional(t.Nullable(t.String({ minLength: 1 }))),
        expectedRevision: t.Optional(t.Integer({ minimum: 1 })),
        idempotencyKey: t.Optional(t.String({ minLength: 1, maxLength: 512 })),
      }),
    },
  )
  .put(
    "/issues/:issueId/factory-comments/:idempotencyKey",
    async ({ params, body, user, projectId, set }) => {
      const actor = user!.id;
      const normalizedRequest = {
        issueId: params.issueId,
        body: body.body,
        replyToId: body.replyToId ?? null,
      };
      const result = await upsertIdempotent({
        projectId,
        resourceKind: "comment",
        logicalKey: `${params.issueId}:${params.idempotencyKey}`,
        authenticatedActor: actor,
        normalizedRequest,
        expectedRevision: body.expectedRevision,
        create: async () => {
          if ((await getIssueProjectId(params.issueId)) !== projectId) {
            throw new HttpError(404, "Issue not found");
          }
          const comment = await createComment({
            issueId: params.issueId,
            actorUserId: actor,
            body: body.body,
            replyToId: body.replyToId,
          });
          return { resultId: comment.id };
        },
      });
      set.status = result.created ? 201 : 200;
      return {
        id: result.id,
        issueId: params.issueId,
        idempotencyKey: params.idempotencyKey,
        revision: result.revision,
        created: result.created,
      };
    },
    {
      workItem: "edit",
      params: t.Object({
        issueId: t.Numeric({ minimum: 1 }),
        idempotencyKey: t.String({ minLength: 1, maxLength: 512 }),
      }),
      body: t.Object({
        body: t.String({ minLength: 1, maxLength: ISSUE_TEXT_LIMIT }),
        replyToId: t.Optional(t.Nullable(t.Integer({ minimum: 1 }))),
        expectedRevision: t.Optional(t.Integer({ minimum: 0 })),
      }),
    },
  );
