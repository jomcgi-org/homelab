// invariant: HOME-640-1
// Narrow, authenticated extension to the pinned itsaplan v1.13.0 API. Use the
// upstream services so activity, status history, notifications, schedules and
// webhook outboxes retain the same behavior as its ordinary routes.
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
import { listIssueDevelopmentLinks } from "./modules/git/development";
import { hasDoneWhen, splitDescriptions } from "./factory-triage";
import { addIssueLink, listIssueLinks } from "./modules/issues/links";
import { createHash } from "node:crypto";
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
  await tx.execute(sql`create table if not exists factory_triage_receipt (
    issue_id integer not null references issue(id) on delete cascade,
    action_id text not null, op text not null, primary key(issue_id,action_id,op)
  )`);
  await tx.execute(
    sql`alter table factory_triage_receipt add column if not exists effect jsonb`,
  );
  await tx.execute(sql`create table if not exists factory_triage_child (
    issue_id integer primary key references issue(id) on delete cascade,
    title_hash text not null, description_hash text not null
  )`);
  await tx.execute(sql`create table if not exists factory_assessment (
    parent_id integer not null references issue(id) on delete cascade,
    work_id text not null, child_id integer not null references issue(id),
    primary key(parent_id,work_id)
  )`);
});

const conflict = (message: string) => new HttpError(409, message);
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
    "/issues/:issueId/factory-triage-v2",
    async ({ params, projectId, user, body }) =>
      factoryTransaction(async () => {
        const actor = user!.id,
          id = params.issueId;
        const authorized = await db.execute(
          sql`select 1 from ai_agent a join project p on p.team_id=a.team_id where p.id=${projectId} and p.key='HOME' and a.username=${process.env.FACTORY_COORDINATOR ?? ""} and a.user_id=${actor}`,
        );
        if (!authorized.length)
          throw new HttpError(403, "Coordinator required");
        await assertPermission(projectId, user, "work_items", "read");
        if (body.op === "split")
          await assertPermission(projectId, user, "work_items", "create");
        await api.lockIssue(id);
        const current = await getIssue(id);
        const refused = (check: string) => ({ result: "refused", check });
        if (
          !current ||
          current.projectId !== projectId ||
          current.identifier !== body.target
        )
          return refused("target");
        const receipt = await db.execute(
          sql`select 1 from factory_triage_receipt where issue_id=${id} and action_id=${body.actionId} and op=${body.op}`,
        );
        if (receipt.length) return { result: "done" };
        if (body.receiptOnly) return { result: "observed" };
        if (current.updatedAt !== body.updatedAt) return { result: "stale" };
        if (body.localRefusal) return refused(body.localRefusal);
        const columns = await db
          .select()
          .from(projectColumn)
          .where(eq(projectColumn.projectId, projectId));
        const column = columns.find((c) => c.id === current.columnId);
        if (
          !column ||
          current.archivedAt ||
          ["completed", "canceled"].includes(column.stateType)
        )
          return refused("open");
        const labels = await db
          .select()
          .from(label)
          .where(eq(label.projectId, projectId));
        const tagged = (name: string) =>
          labels.some(
            (l) =>
              l.name.toLowerCase() === name && current.labelIds.includes(l.id),
          );
        if (tagged("human") || tagged("needs-human"))
          return refused("human_owned");
        if (current.assigneeUserId && !current.delegateUserId) {
          const assigned = await db.execute(
            sql`select 1 from ai_agent where user_id=${current.assigneeUserId}`,
          );
          if (!assigned.length) return refused("human_owned");
        }
        const links = await listIssueLinks(id);
        const digest = (s: string) =>
          createHash("sha256").update(s).digest("hex");
        if (body.op === "delegate" || body.op === "split") {
          if (current.delegateUserId) return refused("no_delegate");
          if (
            column.name !== "Todo" &&
            !(body.op === "split" && column.name === "Backlog")
          )
            return refused("column");
          const hashes =
            body.op === "delegate" &&
            (await db.execute(
              sql`select 1 from factory_triage_child where issue_id=${id} and title_hash=${digest(current.title)} and description_hash=${digest(current.description)}`,
            ));
          if (!hashes || !hashes.length) {
            for (const field of ["title", "description"] as const) {
              const [last] = await db.execute<{ actor: string; value: string }>(
                sql`select actor_user_id as actor, (case when action='created' then payload->${field}::text else payload->'to' end)->>'value' as value from issue_activity where issue_id=${id} and kind='activity' and action in ('created',${field}) order by created_at desc,id desc limit 1`,
              );
              if (
                !last ||
                last.value !== current[field] ||
                !body.writers.includes(last.actor)
              )
                return refused(field + "_writer");
            }
          }
        }
        let checklistHash: string | null = null;
        if (body.op === "move") {
          if (current.columnId !== body.column || body.position === undefined)
            return refused("same_column");
          await updateIssue(id, { position: body.position }, actor);
        } else if (body.op === "set_priority") {
          if (current.priority === "urgent") return refused("urgent");
          if (
            body.priority !== "high" &&
            body.priority !== "medium" &&
            body.priority !== "low"
          )
            return refused("priority_value");
          if ((current.priority ?? "") !== body.beforePriority)
            return refused("priority_snapshot");
          if (current.priority === body.priority)
            return refused("priority_unchanged");
          await updateIssue(id, { priority: body.priority }, actor);
        } else if (body.op === "delegate") {
          if (tagged("deferred")) return refused("deferred");
          if (
            links.some(
              (l) =>
                l.kind === "blocks" &&
                l.direction === "inward" &&
                !columns.some(
                  (c) =>
                    c.id === l.issue.columnId && c.stateType === "completed",
                ),
            )
          )
            return refused("blockers");
          const checklist = await db.execute(
            sql`select 1 from issue_checklist c join issue_checklist_item i on i.checklist_id=c.id where c.issue_id=${id} and lower(c.title)='done when' limit 1`,
          );
          if (!checklist.length && !hasDoneWhen(current.description))
            return refused("done_when");
          const coder = await getAssignTriggerAgent(
            projectId,
            body.delegate,
            actor,
          );
          if (!coder) return refused("coding_agent");
          await db.execute(
            sql`select pg_advisory_xact_lock(119,${coder.id}::integer)`,
          );
          const [runs] = await db.execute<{ n: number }>(
            sql`select count(*)::int n from agent_run where agent_id=${coder.id} and status='pending'`,
          );
          if (runs.n >= body.slots) return refused("free_slots");
          const before = await api.runs(id, coder.id);
          await updateIssue(id, { delegateUserId: body.delegate }, actor);
          if (
            (await api.runs(id, coder.id)).filter((n) => !before.includes(n))
              .length !== 1
          )
            throw conflict("Missing delegated run");
        } else {
          const busy = await db.execute(
            sql`select 1 from agent_run where issue_id=${id} and status='pending' limit 1`,
          );
          if (
            busy.length ||
            (await listIssueDevelopmentLinks(id)).some(
              (link) => link.kind === "pull_request" && link.state === "open",
            )
          )
            return refused("active_work");
          if (body.op === "cancel") {
            let trusted = false;
            for (const link of links.filter(
              (l) => l.kind === "duplicates" && l.direction === "outward",
            )) {
              const [event] = await db.execute<{
                action: string;
                actor: string;
              }>(
                sql`select action,actor_user_id actor from issue_activity where issue_id=${id} and kind='activity' and action in ('link_add','link_remove') and payload->'subject'->>'value'='duplicates' and payload->'to'->>'id'=${String(link.issue.id)} order by created_at desc,id desc limit 1`,
              );
              if (
                event?.action === "link_add" &&
                body.writers.includes(event.actor)
              )
                trusted = true;
            }
            if (!trusted) return refused("trusted_duplicate");
            const canceled = columns.find((c) => c.stateType === "canceled");
            if (!canceled) return refused("canceled_column");
            await updateIssue(id, { columnId: canceled.id }, actor);
          } else {
            const split = splitDescriptions(
              current.description,
              body.partition,
            );
            if (!split) return refused("partition");
            const { descriptions, checklist } = split;
            checklistHash = digest(JSON.stringify(checklist));
            const scope = await getProjectById(projectId);
            if (
              (
                await db.execute(
                  sql`select 1 from factory_triage_receipt where issue_id=${id} and op='split' and (effect->>'checklistHash' is null or effect->>'checklistHash'=${checklistHash})`,
                )
              ).length
            )
              return refused("already_split");
            if (!scope || current.parentId) return refused("parent");
            for (const [index, description] of descriptions.entries()) {
              const title =
                current.title +
                " (part " +
                (index + 1) +
                " of " +
                descriptions.length +
                ")";
              const child = await createIssue(
                scope,
                {
                  parentId: id,
                  title,
                  description,
                  columnId: current.columnId,
                },
                actor,
              );
              await addIssueLink(child.id, id, "blocks", actor);
              await db.execute(
                sql`insert into factory_triage_child values (${child.id},${digest(title)},${digest(description)})`,
              );
            }
          }
        }
        const after = await getIssue(id);
        if (!after) throw conflict("Missing board issue");
        const field =
          body.op === "move"
            ? "position"
            : body.op === "cancel"
              ? "columnId"
              : body.op === "delegate"
                ? "delegateUserId"
                : "priority";
        const effect = JSON.stringify({
          checklistHash,
          before: current[field],
          applied: after[field],
          updatedAt: after.updatedAt,
          column: after.columnId,
        });
        await db.execute(
          sql`insert into factory_triage_receipt (issue_id,action_id,op,effect) values (${id},${body.actionId},${body.op},${effect}::jsonb)`,
        );
        return { result: "done" };
      }),
    {
      workItem: "edit",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
      body: t.Object({
        op: t.Union([
          t.Literal("delegate"),
          t.Literal("cancel"),
          t.Literal("split"),
          t.Literal("move"),
          t.Literal("set_priority"),
        ]),
        actionId: t.String({ pattern: "^[1-9][0-9]*$" }),
        target: t.String(),
        updatedAt: t.String(),
        writers: t.Array(t.String()),
        delegate: t.String(),
        slots: t.Integer({ minimum: 0 }),
        partition: t.Array(t.Array(t.Integer())),
        localRefusal: t.String(),
        receiptOnly: t.Optional(t.Boolean()),
        beforePriority: t.Optional(t.String()),
        priority: t.Optional(t.String()),
        position: t.Optional(t.Number()),
        column: t.Optional(t.Number()),
      }),
    },
  )
  .post(
    "/issues/:issueId/factory-triage-revert",
    async ({ params, projectId, user, body }) =>
      factoryTransaction(async () => {
        const id = params.issueId,
          actor = user!.id;
        const coordinator = await db.execute(
          sql`select 1 from ai_agent a join project p on p.team_id=a.team_id where p.id=${projectId} and p.key='HOME' and a.username=${process.env.FACTORY_COORDINATOR ?? ""} and a.user_id=${actor}`,
        );
        if (!coordinator.length)
          throw new HttpError(403, "Coordinator required");
        await assertPermission(projectId, user, "work_items", "read");
        await api.lockIssue(id);
        const current = await getIssue(id);
        const [row] = await db.execute<{
          effect: {
            before: string | number | null;
            updatedAt: string;
            applied: string | number | null;
            column: number;
          };
        }>(
          sql`select effect from factory_triage_receipt where issue_id=${id} and action_id=${body.actionId} and op=${body.op}`,
        );
        if (!row && body.op === "set_priority" && body.legacy) {
          const audit = body.legacy;
          if (
            !current ||
            current.projectId !== projectId ||
            current.priority !== audit.applied
          )
            throw conflict("Priority no longer current");
          // Match the coordinator's transition to the current issue row version.
          const matches =
            await db.execute(sql`select 1 from issue i join issue_activity h
            on h.issue_id=i.id and i.updated_at <= h.created_at where i.id=${id}
            and h.id=(select h2.id from issue_activity h2 where h2.issue_id=i.id and h2.kind='activity' order by h2.created_at desc,h2.id desc limit 1)
            and i.updated_at >= ${audit.started}::timestamptz
            and h.actor_user_id=${actor} and h.kind='activity' and h.action='priority'
            and h.created_at between ${audit.started}::timestamptz and ${audit.finished}::timestamptz
            and h.payload->'from'->>'value' is not distinct from ${audit.before}::text
            and h.payload->'to'->>'value'=${audit.applied}`);
          if (!matches.length)
            throw conflict("Legacy priority revision unavailable");
          await updateIssue(id, { priority: audit.before }, actor);
          return { result: "done" };
        }
        const field =
          body.op === "move"
            ? "position"
            : body.op === "cancel"
              ? "columnId"
              : body.op === "delegate"
                ? "delegateUserId"
                : "priority";
        if (
          !current ||
          current.projectId !== projectId ||
          !row?.effect ||
          current.updatedAt !== row.effect.updatedAt ||
          current[field] !== row.effect.applied ||
          (body.op === "move" && current.columnId !== row.effect.column)
        )
          throw conflict("Board action no longer current");
        await updateIssue(id, { [field]: row.effect.before }, actor);
        return { result: "done" };
      }),
    {
      workItem: "edit",
      params: t.Object({ issueId: t.Numeric({ minimum: 1 }) }),
      body: t.Object({
        actionId: t.String(),
        legacy: t.Optional(
          t.Object({
            before: t.Union([
              t.Null(),
              t.Literal("urgent"),
              t.Literal("high"),
              t.Literal("medium"),
              t.Literal("low"),
            ]),
            applied: t.String(),
            started: t.String(),
            finished: t.String(),
          }),
        ),
        op: t.Union([
          t.Literal("move"),
          t.Literal("cancel"),
          t.Literal("delegate"),
          t.Literal("set_priority"),
        ]),
      }),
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
  );
