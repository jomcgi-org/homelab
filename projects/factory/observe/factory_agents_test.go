package observe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory-storyboard/publishrule"
	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
)

const coderAtespace = "factory-r-homelab"

// embargoed matches a row of embargoed security work in a relation's JSON.
// GITHUB-1 is no HUB key.
const embargoed = `(^|[^A-Z])(INTSEC|HUB)-[0-9]|factory-intsec|EMBARGOED`

// embargoSeed records, as the connector, one HOME work item and two
// embargoed ones (INTSEC, and HUB through a HUB binding; HUB's issue ID is
// not its work item ID, and triage_index has no HUB row) and a row of each in
// most tables, its text naming the issue key or EMBARGOED. joe_decision
// accepts HOME keys only, so it gets the HOME row alone. Then, for each
// namespace and link path a row policy checks, a HOME row that the path
// ties to embargoed work.
const embargoSeed = `
INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project, kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
 VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory-r-homelab', 'homelab-codex', 'factory/', 2),
  ('intsec', 'org', 'intsec', 'main', 'INTSEC', 'factory-intsec', 'audit', 'factory/', 2),
  ('hub', 'org', 'hub', 'main', 'HUB', 'factory-r-homelab', 'homelab-codex', 'factory/', 2);
INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id, blocked_reason)
 VALUES ('homelab', 1, 'HOME-1', 'factory/HOME-1', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's1', 'visible'),
  ('intsec', 7, 'INTSEC-7', 'factory/INTSEC-7', 'audit', 'factory-intsec', 'audit', 's7', 'EMBARGOED'),
  ('hub', 30, 'HUB-3', 'factory/HUB-3', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's3', 'EMBARGOED');
INSERT INTO run (id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 SELECT issue_id, agent_key, id, issue_id, issue_key, 'initial', blocked_reason, '', 1, 'closed' FROM work_item;
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch, kagent_outcome, finished_at)
 SELECT r.id, r.id, 1, 1, 1, 'd-' || w.issue_key, 'initial', 'm' || r.id, w.kagent_namespace, w.kagent_agent, w.session_id, 't' || r.id,
  'completed', 1, 'TASK_STATE_COMPLETED', '2026-12-01T12:00:00Z'
 FROM run r JOIN work_item w ON w.id = r.work_item_id;
INSERT INTO task_transcript (run_id, attempt, task_id, base_offset, state)
 SELECT r.id, 1, 't' || r.id, 0, convert_to('{"events":[{"type":"message","id":"m","delta":"' || r.prompt || '"}]}', 'UTF8') FROM run r;
INSERT INTO pull_request (id, work_item_id, number, node_id, head_sha, state, created_at)
 SELECT issue_id, id, issue_id + 8000, 'node-' || issue_key, 'head-' || issue_id, 'open', '2026-11-02T12:00:00Z' FROM work_item;
INSERT INTO triage_index (issue_key, issue_id, title, status, description_sha256)
 VALUES ('HOME-1', 1, 'visible', 'Todo', 'x'), ('INTSEC-7', 7, 'EMBARGOED', 'Todo', 'x');
INSERT INTO codex_call (id, atespace, session_id, actor_uid, started_at, delivery_attempt_id)
 SELECT id + 100, kagent_namespace, lower(context_id), 'u', '2026-12-01T10:05:00Z', id FROM delivery_attempt;
INSERT INTO codex_usage (call_id, response_id, input_tokens, cached_input_tokens, output_tokens, model)
 SELECT c.id, 'r' || c.id, 10, 1, 1, w.issue_key FROM codex_call c JOIN delivery_attempt a ON a.id = c.delivery_attempt_id
 JOIN run r ON r.id = a.run_id JOIN work_item w ON w.id = r.work_item_id;
-- Every other covered table gets each work item's row; text names its key.
INSERT INTO planner_schedule (name, namespace, ceiling, min_interval, cooldown, per_run) VALUES ('triage', 'factory-r-homelab-planner', 'backlog', '1h', '1h', 1);
INSERT INTO planner_run (run_id, schedule) VALUES ('p1', 'triage');
INSERT INTO triage_action (run_id, op, target, args, reason, state_before, result)
 SELECT 'p1', 'set_priority', issue_key, '{}', blocked_reason, '{}', 'done' FROM work_item;
INSERT INTO triage_read (message_id, operation, target, writer_epoch) SELECT 'tr' || id, 'read', issue_key, 1 FROM work_item;
INSERT INTO planner_proposal (run_id, fingerprint, disposition, issue_key, title) SELECT 'p1', 'f' || id, 'backlog', issue_key, blocked_reason FROM work_item;
-- joe_decision accepts HOME keys only (a CHECK), so it holds no embargoed row.
INSERT INTO joe_decision (issue_key, field, new_value, rationale, guild_id, channel_id, message_id, author_id)
 VALUES ('HOME-1', 'priority', 'high', 'visible', '1', '2', '3', '4');
INSERT INTO activation_followup (work_item_id, issue_id, issue_key) SELECT id, issue_id, issue_key FROM work_item;
INSERT INTO storyboard_approved_message (itsaplan_project, issue_key, session_id, task_id, text_sha256)
 SELECT b.itsaplan_project, w.issue_key, 's', 't', repeat('b', 64) FROM work_item w JOIN repo_binding b ON b.name = w.binding_name;
INSERT INTO renovate_major (repository, number, issue_id, issue_key) SELECT 'r', issue_id, issue_id, issue_key FROM work_item;
INSERT INTO bosun_request (guild_id, channel_id, message_id, author_id, title, description, issue_id, issue_key, state)
 SELECT '1', '2', (100 + id)::text, '4', blocked_reason, issue_key, issue_id, issue_key, 'filed' FROM work_item;
INSERT INTO deferred_fence (issue_id) SELECT issue_id FROM work_item;
INSERT INTO triage_digest (day, changes, issue_id) SELECT '2026-12-01'::date + id::int, issue_id::int, issue_id FROM work_item;
INSERT INTO outbox (kind, dedupe_key, run_id, payload) SELECT 'comment', 'o' || id, id, jsonb_build_object('text', prompt) FROM run;
INSERT INTO cancellation (delivery_attempt_id, run_id, reason, state) SELECT a.id, a.run_id, 'run_canceled', 'pending' FROM delivery_attempt a;
INSERT INTO admission_read (message_id, run_id, run_attempt, operation, resource, writer_epoch) SELECT 'ar' || id, id, 1, 'read', prompt, 1 FROM run;
INSERT INTO task_metadata_read (message_id, attempt_id, task_id, context_id, writer_epoch) SELECT 'tm' || id, id, decision_id, 'c', 1 FROM delivery_attempt;
INSERT INTO unassigned_worker_loss (attempt_id, session_id, actor_uid, crashed_at, actor_version) SELECT id, decision_id, 'u', now(), 1 FROM delivery_attempt;
INSERT INTO worker_fence (attempt_id, session_id, namespace, pod, uid) SELECT id, decision_id, kagent_namespace, 'p', 'u' || id FROM delivery_attempt;
INSERT INTO scoped_worker_fence (attempt_id, session_id, namespace, pod, uid) SELECT id, decision_id, kagent_namespace, 'p', 'su' || id FROM delivery_attempt;
INSERT INTO delivery_outcome (node_id, work_item_id, abandoned, arm) SELECT 'n' || id, id, true, issue_key FROM work_item;
INSERT INTO merge_lesson (work_item_id, head_sha, lesson) SELECT id, 'h', blocked_reason FROM work_item;
INSERT INTO recovery_hold (target_attempt_id, work_item_id, fingerprint, snapshot, reason, not_before)
 SELECT r.id, w.id, repeat(w.id::text, 64), jsonb_build_object('key', w.issue_key), w.blocked_reason, now() FROM work_item w JOIN run r ON r.work_item_id = w.id;
INSERT INTO session_deletion (context_id, work_item_id, reason, writer_epoch, caller_identity) SELECT 'c' || id, id, 'done', 1, blocked_reason FROM work_item;
INSERT INTO assessment (work_id, parent_id, days, measure, issue_url, pr_url) SELECT id, id, 3, blocked_reason, 'u', 'https://x/' || issue_key FROM work_item;
INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at)
 SELECT p.id, p.head_sha, p.number, 'success', w.blocked_reason, w.issue_key, now() FROM pull_request p JOIN work_item w ON w.id = p.work_item_id;
INSERT INTO review_event (pull_request_id, github_node_id, commit_sha, author, kind, disposition)
 SELECT p.id, p.node_id, 'c', w.blocked_reason, 'changes_requested', 'acted' FROM pull_request p JOIN work_item w ON w.id = p.work_item_id;
INSERT INTO delivery_read (message_id, pull_request_id, operation, resource, writer_epoch) SELECT 'dr' || id, id, 'read', node_id, 1 FROM pull_request;
INSERT INTO human_gate_issue (id, repository, number, pull_request_id, issue_id, head_sha, state, description)
 SELECT p.id, 'r', p.number, p.id, w.issue_id, p.head_sha, 'Todo', w.blocked_reason FROM pull_request p JOIN work_item w ON w.id = p.work_item_id;
INSERT INTO human_gate_attempt (message_id, gate_id, operation, revision, payload, writer_epoch)
 SELECT 'hg' || g.id, g.id, 'create', 1, jsonb_build_object('text', g.description), 1 FROM human_gate_issue g;
INSERT INTO pending_merge_review (binding_name, number, head_sha, pr_url) SELECT binding_name, issue_id::int, 'h', 'https://x/' || issue_key FROM work_item;
INSERT INTO worker_deletion (operation_id, writer_epoch, namespace, pod, uid, actor_version) SELECT 'wd' || id, 1, kagent_namespace, 'p', 'u', 1 FROM work_item;
INSERT INTO worker_pool_capacity (namespace, pool, ready, busy) SELECT DISTINCT kagent_namespace, 'p', 1, 0 FROM work_item;
-- An accepted attempt of each of HOME and HUB, which accepted_actor_call
-- lists, and a deferred start of each with no run, whose payload names
-- its issue.
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch)
 SELECT r.id + 1000, r.id, 2, 1, 1, 'accepted-' || w.issue_key, 'continuation', 'am' || r.id, w.kagent_namespace,
  w.kagent_agent, w.session_id, 'at' || r.id, 'accepted', 1
 FROM run r JOIN work_item w ON w.id = r.work_item_id WHERE w.issue_key IN ('HOME-1', 'HUB-3');
INSERT INTO codex_call (id, atespace, session_id, actor_uid, started_at, delivery_attempt_id)
 SELECT id + 1000, kagent_namespace, context_id, 'actor-' || id, now(), id FROM delivery_attempt WHERE state = 'accepted';
INSERT INTO outbox (kind, dedupe_key, payload)
 VALUES ('deferred_start', 'deferred/1', '{"Binding": "homelab", "ProjectKey": "HOME", "IssueID": 1}'),
  ('deferred_start', 'deferred/7', '{"Binding": "intsec", "ProjectKey": "INTSEC", "IssueID": 7, "Title": "EMBARGOED"}');
-- Alert tickets: a HOME issue, an INTSEC issue and the security agent's
-- namespace in the labels.
INSERT INTO alert_ticket (fingerprint, alertname, labels, last_firing_at, issue_id, issue_key)
 VALUES ('fh', 'visible', '{"namespace": "factory-r-homelab"}', now(), 1, 'HOME-1'),
  ('fi', 'EMBARGOED', '{}', now(), 7, 'INTSEC-7'),
  ('fn', 'EMBARGOED', '{"namespace": "factory-intsec"}', now(), NULL, NULL);
-- A deferred start of INTSEC-99, which has no work item or triage row
-- yet: its fence, digest and outbox row stay hidden too.
INSERT INTO deferred_fence (issue_id) VALUES (99);
INSERT INTO triage_digest (day, changes, issue_id) VALUES ('2026-12-20', 99, 99);
INSERT INTO outbox (kind, dedupe_key, payload)
 VALUES ('deferred_start', 'deferred/99', '{"Binding": "intsec", "ProjectKey": "INTSEC", "IssueID": 99, "Title": "EMBARGOED"}');
-- A grant block of the security agent, whose scope names its namespace.
INSERT INTO grant_block (scope, class, reason) VALUES ('kagent:factory-intsec/audit', 'credential', 'EMBARGOED');
-- Namespace and link paths (HOME-1163); each row stays hidden.
-- A binding of another project in the security namespace, with HOME-6
-- on it.
INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project, kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
 VALUES ('intsec-ns', 'org', 'intsec-ns', 'main', 'OPS', 'factory-intsec', 'audit', 'factory/', 2);
-- HOME-2: a HOME work item whose run has an attempt in the security
-- namespace. HOME-3: its turn attempt is the INTSEC run's attempt.
INSERT INTO work_item (id, binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id, blocked_reason)
 VALUES (20, 'homelab', 2, 'HOME-2', 'factory/HOME-2', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's20', 'EMBARGOED'),
  (21, 'homelab', 3, 'HOME-3', 'factory/HOME-3', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's21', 'EMBARGOED'),
  (22, 'intsec-ns', 6, 'HOME-6', 'factory/HOME-6', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's22', 'EMBARGOED');
-- Run 124 has no work item: only its agent key names its work.
INSERT INTO run (id, agent_key, work_item_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 VALUES (120, 'homelab-codex', 20, 'HOME-2', 'initial', 'EMBARGOED', '', 1, 'closed'),
  (121, 'homelab-codex', 21, 'HOME-3', 'initial', 'EMBARGOED', '', 1, 'closed'),
  (122, 'homelab-codex', 22, 'HOME-6', 'initial', 'EMBARGOED', '', 1, 'closed'),
  (124, 'homelab-codex', NULL, 'HOME-4', 'initial', 'EMBARGOED', '', 1, 'closed');
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch)
 VALUES (120, 120, 1, 1, 1, 'd-HOME-2', 'initial', 'm120', 'factory-r-homelab', 'homelab-codex', 's20', 't120', 'completed', 1),
  (1120, 120, 2, 1, 1, 'd-HOME-2b', 'continuation', 'm1120', 'factory-intsec', 'audit', 's20', 't1120', 'completed', 1),
  (122, 122, 1, 1, 1, 'd-HOME-6', 'initial', 'm122', 'factory-r-homelab', 'homelab-codex', 's22', 't122', 'completed', 1),
  (124, 124, 1, 1, 1, 'd-HOME-4', 'initial', 'm124', 'factory-r-homelab', 'homelab-codex', 's24', 't124', 'completed', 1);
UPDATE work_item SET turn_attempt_id = 7 WHERE id = 21;
INSERT INTO pull_request (id, work_item_id, number, node_id, head_sha, state, created_at)
 SELECT id + 100, id, id + 8100, 'node-' || issue_key, 'head', 'open', now() FROM work_item WHERE id >= 20;
INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at)
 SELECT id, head_sha, number, 'success', 'EMBARGOED', 'EMBARGOED', now() FROM pull_request WHERE id >= 120;
INSERT INTO delivery_outcome (node_id, work_item_id, abandoned, arm) SELECT 'n' || id, id, true, 'EMBARGOED' FROM work_item WHERE id >= 20;
INSERT INTO merge_lesson (work_item_id, head_sha, lesson) SELECT id, 'h', 'EMBARGOED' FROM work_item WHERE id >= 20;
-- A HOME PR's review event of the INTSEC run's round.
INSERT INTO review_event (pull_request_id, github_node_id, commit_sha, author, kind, disposition, round_run_id)
 VALUES (1, 'event-INTSEC-round', 'c2', 'EMBARGOED', 'changes_requested', 'acted', 7);
-- Codex calls: the security atespace on a HOME attempt, no attempt, and
-- HOME-2's attempt.
INSERT INTO codex_call (id, atespace, session_id, actor_uid, started_at, delivery_attempt_id)
 VALUES (3000, 'factory-intsec', 's', 'u', now(), 1), (3001, 'factory-r-homelab', 's', 'EMBARGOED', now(), NULL),
  (3002, 'factory-r-homelab', 's', 'EMBARGOED', now(), 120);
INSERT INTO codex_usage (call_id, response_id, input_tokens, cached_input_tokens, output_tokens, model)
 VALUES (3000, 'r3000', 1, 1, 1, 'EMBARGOED'), (3001, 'r3001', 1, 1, 1, 'EMBARGOED'), (3002, 'r3002', 1, 1, 1, 'EMBARGOED');
-- Triage and planner rows that name an INTSEC key past their own, and a
-- proposal not filed yet.
INSERT INTO triage_index (issue_key, issue_id, title, status, description_sha256, blocked_by)
 VALUES ('HOME-5', 5, 'EMBARGOED', 'Todo', 'x', 'HOME-1 INTSEC-7');
INSERT INTO triage_action (run_id, op, target, args, reason, state_before, result)
 VALUES ('p1', 'rank', 'HOME-1', '{"keys": ["HOME-1", "INTSEC-7"]}', 'EMBARGOED', '{}', 'done'),
  ('p1', 'set_priority', 'HOME-1', '{}', 'EMBARGOED', '{"blocked_by": "INTSEC-7"}', 'done');
INSERT INTO planner_proposal (run_id, fingerprint, disposition, issue_key, title) VALUES ('p1', 'f-unfiled', 'backlog', NULL, 'EMBARGOED');
-- HOME-2's issue by key alone: HOME-2 is hidden only because an attempt
-- of its run ran in factory-intsec, so its index row, a triage action on
-- it, its proposal and Joe's decision on it stay hidden, as does every
-- visible row whose blocker list, summary, rank list, title or lesson names
-- HOME-2, and a HOME-1 run that carries HOME-2's key.
INSERT INTO triage_index (issue_key, issue_id, title, status, description_sha256, blocked_by, summary)
 VALUES ('HOME-2', 2, 'EMBARGOED', 'Todo', 'x', '', 'EMBARGOED'),
  ('HOME-7', 7, 'EMBARGOED', 'Todo', 'x', 'HOME-2', NULL),
  ('HOME-8', 8, 'EMBARGOED', 'Todo', 'x', '', 'EMBARGOED like HOME-2');
INSERT INTO triage_action (run_id, op, target, args, reason, state_before, result)
 VALUES ('p1', 'set_priority', 'HOME-2', '{}', 'EMBARGOED', '{}', 'done'),
  ('p1', 'rank', 'HOME-1', '{"keys": ["HOME-1", "HOME-2"]}', 'EMBARGOED', '{}', 'done'),
  ('p1', 'set_priority', 'HOME-1', '{}', 'EMBARGOED after HOME-2', '{}', 'done'),
  -- GITHUB-1 is no INTSEC or HUB key and no hidden issue: visible.
  ('p1', 'set_priority', 'HOME-1', '{}', 'visible', '{"blocked_by": "GITHUB-1"}', 'done');
INSERT INTO planner_proposal (run_id, fingerprint, disposition, issue_key, title)
 VALUES ('p1', 'f-home2', 'backlog', 'HOME-2', 'EMBARGOED'), ('p1', 'f-title', 'backlog', 'HOME-9', 'EMBARGOED after HOME-2');
INSERT INTO joe_decision (issue_key, field, new_value, rationale, guild_id, channel_id, message_id, author_id)
 VALUES ('HOME-2', 'note', 'EMBARGOED', 'EMBARGOED', '1', '2', '5', '4');
-- HOME-11: run 125 on its work item carries HOME-2's key, so the whole
-- work item is hidden: run 125 and its own-key run 126, their attempts,
-- a Codex call, the PR, its verdict, outcome and lesson, and a review event
-- of run 125's round on HOME-1's visible PR.
INSERT INTO work_item (id, binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id, blocked_reason)
 VALUES (24, 'homelab', 11, 'HOME-11', 'factory/HOME-11', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's24', 'EMBARGOED');
INSERT INTO run (id, agent_key, work_item_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 VALUES (125, 'homelab-codex', 24, 'HOME-2', 'initial', 'EMBARGOED', '', 1, 'closed'),
  (126, 'homelab-codex', 24, 'HOME-11', 'initial', 'EMBARGOED', '', 1, 'closed');
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch)
 VALUES (126, 126, 1, 1, 1, 'd-HOME-11', 'initial', 'm126', 'factory-r-homelab', 'homelab-codex', 's126', 't126', 'completed', 1);
INSERT INTO pull_request (id, work_item_id, number, node_id, head_sha, state, created_at, title)
 VALUES (10, 24, 9011, 'node-HOME-11', 'head-11', 'open', now(), 'EMBARGOED');
INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at)
 VALUES (10, 'head-11', 9011, 'success', 'EMBARGOED', 'EMBARGOED', now());
INSERT INTO delivery_outcome (node_id, work_item_id, abandoned, arm) VALUES ('n24', 24, true, 'EMBARGOED');
INSERT INTO merge_lesson (work_item_id, head_sha, lesson) VALUES (24, 'h', 'EMBARGOED');
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch)
 VALUES (125, 125, 1, 1, 1, 'd-HOME-2-run', 'initial', 'm125', 'factory-r-homelab', 'homelab-codex', 's125', 't125', 'completed', 1);
INSERT INTO review_event (pull_request_id, github_node_id, commit_sha, author, kind, disposition, round_run_id)
 VALUES (1, 'event-HOME-2-round', 'c3', 'EMBARGOED', 'changes_requested', 'acted', 125);
INSERT INTO codex_call (id, atespace, session_id, actor_uid, started_at, delivery_attempt_id)
 VALUES (3125, 'factory-r-homelab', 's125', 'EMBARGOED', now(), 125);
INSERT INTO codex_usage (call_id, response_id, input_tokens, cached_input_tokens, output_tokens, model)
 VALUES (3125, 'r3125', 1, 1, 1, 'EMBARGOED');
-- HOME-10 is visible; its PR's title names HOME-2.
INSERT INTO work_item (id, binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id, blocked_reason)
 VALUES (23, 'homelab', 10, 'HOME-10', 'factory/HOME-10', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's23', 'visible');
INSERT INTO pull_request (id, work_item_id, number, node_id, head_sha, state, created_at, title)
 VALUES (9, 23, 9999, 'node-HOME-10', 'head-10', 'open', now(), 'EMBARGOED: follow-up to HOME-2');
INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at)
 VALUES (1, 'head-1b', 8001, 'failure', 'EMBARGOED', 'EMBARGOED: see HOME-2', now());
INSERT INTO merge_lesson (work_item_id, head_sha, lesson) VALUES (1, 'h2', 'EMBARGOED: as in HOME-2');
-- Short text that names HOME-2 on rows that are otherwise visible: a work
-- item's blocked reason (HOME-12), a HOME-1 run's stop reason, an attempt's
-- error, a verdict title, a review author, a triage title (HOME-13), Joe's
-- decision text and a proposal fingerprint (HOME-14).
INSERT INTO work_item (id, binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id, blocked_reason)
 VALUES (25, 'homelab', 12, 'HOME-12', 'factory/HOME-12', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's25', 'EMBARGOED: waits on HOME-2');
INSERT INTO run (id, agent_key, work_item_id, issue_key, trigger, prompt, system_prompt, attempt, state, stopped_reason)
 VALUES (127, 'homelab-codex', 1, 'HOME-1', 'initial', 'EMBARGOED', '', 1, 'closed', 'superseded by HOME-2');
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch, error)
 VALUES (1002, 1, 3, 1, 1, 'd-HOME-1c', 'continuation', 'm1002', 'factory-r-homelab', 'homelab-codex', 's1', 't1002', 'failed', 1, 'conflict with HOME-2');
INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at)
 VALUES (1, 'head-1c', 8001, 'failure', 'EMBARGOED: see HOME-2', 'ok', now());
INSERT INTO review_event (pull_request_id, github_node_id, commit_sha, author, kind, disposition)
 VALUES (1, 'event-author', 'c4', 'bot for HOME-2', 'changes_requested', 'acted');
INSERT INTO triage_index (issue_key, issue_id, title, status, description_sha256)
 VALUES ('HOME-13', 13, 'EMBARGOED: like HOME-2', 'Todo', 'x');
INSERT INTO joe_decision (issue_key, field, new_value, rationale, guild_id, channel_id, message_id, author_id)
 VALUES ('HOME-1', 'note', 'EMBARGOED: merge after HOME-2', 'r', '1', '2', '6', '4');
INSERT INTO planner_proposal (run_id, fingerprint, disposition, issue_key, title)
 VALUES ('p1', 'homelab:delivery:home-2:x', 'backlog', 'HOME-14', 'EMBARGOED');
-- A Codex call on HOME-1's attempt from another session.
INSERT INTO codex_call (id, atespace, session_id, actor_uid, started_at, delivery_attempt_id)
 VALUES (3003, 'factory-r-homelab', 'other-session', 'EMBARGOED', now(), 1);

`

// factoryAgentSQL adds factory_reader to factorySQL's logins and records
// embargoSeed.
func factoryAgentSQL(t *testing.T) (*FactorySQL, *sql.DB, string) {
	t.Helper()
	f, db := factorySQL(t)
	f.Factory = &FactoryDB{
		BaseURL: strings.Replace(f.Normal.BaseURL, "bosun_reader@", "factory_reader@", 1),
		Ready:   FactoryReaderReady,
	}
	factory := f.Factory
	t.Cleanup(func() { factory.Close() })
	f.FactoryAtespaces = []string{coderAtespace}
	connector := &FactoryDB{BaseURL: strings.Replace(f.Normal.BaseURL, "bosun_reader@", "factory_connector@", 1)}
	t.Cleanup(connector.Close)
	owner, err := connector.open(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(embargoSeed); err != nil {
		t.Fatal(err)
	}
	return f, owner, db
}

// readable lists every public relation the login may SELECT.
func readable(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	rows, err := conn.Query(`SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm') AND has_table_privilege(c.oid, 'SELECT') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	return out
}

// leaks counts, per relation, the rows whose JSON matches embargoed.
func leaks(t *testing.T, conn *sql.DB, relations []string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, rel := range relations {
		var n int
		q := fmt.Sprintf(`SELECT count(*) FROM public.%q AS t WHERE row_to_json(t)::text ~ $1`, rel)
		if err := conn.QueryRow(q, embargoed).Scan(&n); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if n > 0 {
			out[rel] = n
		}
	}
	return out
}

// TestFactoryReaderHidesEmbargoedSecurityWork covers HOME-1163: through no
// table or view does factory_reader read a row of an INTSEC or HUB issue or
// of the security agent's namespace, and the other logins still read them.
func TestFactoryReaderHidesEmbargoedSecurityWork(t *testing.T) {
	f, owner, db := factoryAgentSQL(t)
	factory, err := f.Factory.open(db)
	if err != nil {
		t.Fatal(err)
	}
	relations := readable(t, factory)
	if len(relations) != 18 {
		t.Fatalf("factory_reader reads %v", relations)
	}
	if got := leaks(t, factory, relations); len(got) != 0 {
		t.Errorf("factory_reader reads embargoed rows: %v", got)
	}
	// Exactly the HOME-1 rows stay readable, and HOME-10's work item, whose
	// PR's title names HOME-2: each count is of those rows (two triage
	// actions: one names GITHUB-1), so a row of HOME-2 to HOME-9, HOME-11 or
	// HOME-12, or one whose short text names HOME-2, adds one.
	for q, want := range map[string]string{
		`SELECT count(*)::text FROM repo_binding`:     "1",
		`SELECT count(*)::text FROM work_item`:        "2",
		`SELECT count(*)::text FROM run`:              "1",
		`SELECT count(*)::text FROM delivery_attempt`: "2",
		`SELECT count(*)::text FROM codex_call`:       "2",
		`SELECT count(*)::text FROM codex_usage`:      "1",
		`SELECT count(*)::text FROM pull_request`:     "1",
		`SELECT count(*)::text FROM review_verdict`:   "1",
		`SELECT count(*)::text FROM review_event`:     "1",
		`SELECT count(*)::text FROM delivery_outcome`: "1",
		`SELECT count(*)::text FROM merge_lesson`:     "1",
		`SELECT count(*)::text FROM triage_index`:     "1",
		`SELECT count(*)::text FROM triage_action`:    "2",
		`SELECT count(*)::text FROM planner_proposal`: "1",
		`SELECT count(*)::text FROM joe_decision`:     "1",
		`SELECT issue_key FROM work_item ORDER BY id`: "HOME-1,HOME-10",
	} {
		if got := strings.Join(titles(t, f, coderAtespace, db, q), ","); got != want {
			t.Errorf("factory agent %s = %s, want %s", q, got, want)
		}
	}
	// bosun_reader and the connector still read every row.
	normal, err := f.Normal.open(db)
	if err != nil {
		t.Fatal(err)
	}
	for name, conn := range map[string]*sql.DB{"bosun_reader": normal, "factory_connector": owner} {
		var n int
		if err := conn.QueryRow(`SELECT count(*) FROM task_transcript`).Scan(&n); err != nil || n != 3 {
			t.Errorf("%s reads %d transcripts: %v", name, n, err)
		}
		if err := conn.QueryRow(`SELECT count(*) FROM codex_call WHERE atespace = 'factory-intsec'`).Scan(&n); err != nil || n != 2 {
			t.Errorf("%s reads %d security agent calls: %v", name, n, err)
		}
	}
	// Relations the allowlist withholds: every view, planner text and
	// errors, grant blocks, GitHub facts, and the tables whose rows name a
	// run, an attempt, a namespace or an issue in a way no rule checks.
	for _, rel := range []string{
		"accepted_actor_call", "bosun_request_status", "pr_delivery_results", "arm_delivery_results",
		"storyboard_delivery", "triage_override", "storyboard_messages", "storyboard_tasks",
		"storyboard_task_messages", "storyboard_approved_message", "triage_run", "grant_block", "github_fact", "bosun_request", "task_transcript", "outbox",
		"alert_ticket", "deferred_fence", "triage_digest", "cancellation", "worker_fence", "human_gate_issue",
	} {
		var n int
		if err := factory.QueryRow(`SELECT count(*) FROM ` + rel).Scan(&n); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("factory_reader reads %s: %d, %v", rel, n, err)
		}
	}
	// After ANALYZE, the catalog shows factory_reader no sampled value: it
	// holds no role, so pg_statistic and pg_authid refuse it, and pg_stats
	// hides every table with row security (work_item.branch, issue keys).
	if _, err := owner.Exec(`ANALYZE`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`SELECT count(*) FROM pg_catalog.pg_statistic`, `SELECT count(*) FROM pg_catalog.pg_authid`} {
		var n int
		if err := factory.QueryRow(q).Scan(&n); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("factory_reader %s: %d, %v", q, n, err)
		}
	}
	var sampled int
	if err := factory.QueryRow(`SELECT count(*) FROM pg_catalog.pg_stats WHERE schemaname = 'public'
 AND tablename IN ('work_item', 'run', 'triage_index', 'task_transcript', 'pull_request', 'delivery_attempt')`).Scan(&sampled); err != nil || sampled != 0 {
		t.Errorf("factory_reader reads %d pg_stats rows of embargoed tables: %v", sampled, err)
	}
	// The connector still writes the tables row security now covers.
	if _, err := owner.Exec(`UPDATE work_item SET blocked_reason = 'EMBARGOED again' WHERE issue_key = 'INTSEC-7'`); err != nil {
		t.Errorf("connector update: %v", err)
	}
}

// TestReaderMadeAfterTheMigrationReadsOnlyOnceProvisioned covers the role
// order (HOME-1163): factory-db may make the reader login after the
// connector's migration ran. That login reads nothing and is not ready until
// factory_reader_provision, which the connector runs at every start, gives
// it the embargo policies and then its grants. Only the owner may run it.
func TestReaderMadeAfterTheMigrationReadsOnlyOnceProvisioned(t *testing.T) {
	f, owner, db := factoryAgentSQL(t)
	super := &FactoryDB{BaseURL: strings.Replace(f.Normal.BaseURL, "bosun_reader@", "test@", 1)}
	t.Cleanup(super.Close)
	admin, err := super.open("postgres")
	if err != nil {
		t.Fatal(err)
	}
	role := "late_reader_" + db
	if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %q LOGIN NOINHERIT`, role)); err != nil {
		t.Fatal(err)
	}
	late := &FactoryDB{BaseURL: strings.Replace(f.Normal.BaseURL, "bosun_reader@", role+"@", 1), Ready: FactoryReaderReady}
	t.Cleanup(late.Close)
	conn, err := late.open(db)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRow(`SELECT count(*) FROM work_item`).Scan(&n); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("unprovisioned login reads work_item: %d, %v", n, err)
	}
	var ready bool
	if err := conn.QueryRow(`SELECT ` + FactoryReaderReady).Scan(&ready); err != nil || ready {
		t.Errorf("unprovisioned login ready = %v, %v", ready, err)
	}
	// bosun_reader may not run the provision.
	normal, err := f.Normal.open(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := normal.Exec(`SELECT public.factory_reader_provision($1)`, role); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("bosun_reader ran the provision: %v", err)
	}
	// As migrations.ProvisionReaders does: HOME-1169's EXECUTE grant on the
	// planner set, then the 17 embargo policies and the grants. A repeat
	// makes none.
	var made int
	if err := owner.QueryRow(`SELECT public.factory_reader_provision_withheld($1)`, role).Scan(&made); err != nil || made != 1 {
		t.Fatalf("withheld provision made %d: %v", made, err)
	}
	if err := owner.QueryRow(`SELECT public.factory_reader_provision($1)`, role).Scan(&made); err != nil || made <= 17 {
		t.Fatalf("provision made %d: %v", made, err)
	}
	if err := owner.QueryRow(`SELECT public.factory_reader_provision_withheld($1) + public.factory_reader_provision($1)`, role).Scan(&made); err != nil || made != 0 {
		t.Fatalf("repeat provision made %d: %v", made, err)
	}
	if err := conn.QueryRow(`SELECT ` + FactoryReaderReady).Scan(&ready); err != nil || !ready {
		t.Errorf("provisioned login ready = %v, %v", ready, err)
	}
	relations := readable(t, conn)
	if len(relations) != 18 {
		t.Fatalf("provisioned login reads %v", relations)
	}
	if got := leaks(t, conn, relations); len(got) != 0 {
		t.Errorf("a login provisioned after the migration reads embargoed rows: %v", got)
	}
	if err := conn.QueryRow(`SELECT count(*) FROM work_item`).Scan(&n); err != nil || n != 2 {
		t.Errorf("provisioned login reads %d work items: %v", n, err)
	}
	if err := normal.QueryRow(`SELECT count(*) FROM work_item`).Scan(&n); err != nil || n != 9 {
		t.Errorf("bosun_reader reads %d work items: %v", n, err)
	}
	// A provision for a role that does not exist does nothing.
	if err := owner.QueryRow(`SELECT public.factory_reader_provision('no_such_reader')`).Scan(&made); err != nil || made != 0 {
		t.Errorf("provision of a missing role made %d: %v", made, err)
	}
}

// TestFactorySQLRefusesALoginThatSkipsRowSecurity covers the readiness
// check on the login's attributes (HOME-1163): a provisioned login with
// BYPASSRLS or SUPERUSER skips every row policy, so factory_sql refuses
// its calls until the attribute is gone.
func TestFactorySQLRefusesALoginThatSkipsRowSecurity(t *testing.T) {
	f, owner, db := factoryAgentSQL(t)
	super := &FactoryDB{BaseURL: strings.Replace(f.Normal.BaseURL, "bosun_reader@", "test@", 1)}
	t.Cleanup(super.Close)
	admin, err := super.open("postgres")
	if err != nil {
		t.Fatal(err)
	}
	role := "bypass_reader_" + db
	if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %q LOGIN NOINHERIT`, role)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(fmt.Sprintf(`ALTER ROLE %q NOSUPERUSER NOBYPASSRLS`, role)) })
	var made int
	if err := owner.QueryRow(`SELECT public.factory_reader_provision($1)`, role).Scan(&made); err != nil || made == 0 {
		t.Fatalf("provision made %d: %v", made, err)
	}
	login := *f
	login.Factory = &FactoryDB{BaseURL: strings.Replace(f.Normal.BaseURL, "bosun_reader@", role+"@", 1), Ready: FactoryReaderReady}
	t.Cleanup(login.Factory.Close)
	call := func() error {
		_, err := login.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`})
		return err
	}
	if err := call(); err != nil {
		t.Fatalf("provisioned login: %v", err)
	}
	for _, attr := range []string{"BYPASSRLS", "SUPERUSER"} {
		if _, err := admin.Exec(fmt.Sprintf(`ALTER ROLE %q %s`, role, attr)); err != nil {
			t.Fatal(err)
		}
		if err := call(); !errors.Is(err, ErrNotReady) {
			t.Errorf("login with %s: %v", attr, err)
		}
		if _, err := admin.Exec(fmt.Sprintf(`ALTER ROLE %q NO%s`, role, attr)); err != nil {
			t.Fatal(err)
		}
		if err := call(); err != nil {
			t.Errorf("login after NO%s: %v", attr, err)
		}
	}
}

// TestFactorySQLRefusesBeforeTheEmbargo covers the readiness check: a
// factory_sql call with a Ready expression that is false never runs its
// query.
func TestFactorySQLRefusesBeforeTheEmbargo(t *testing.T) {
	f, _, db := factoryAgentSQL(t)
	f.Factory.Ready = "false"
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.Is(err, ErrNotReady) {
		t.Errorf("not ready: %v", err)
	}
	if _, err := f.Schema(context.Background(), coderAtespace, SchemaArgs{Database: db}); !errors.Is(err, ErrNotReady) {
		t.Errorf("schema not ready: %v", err)
	}
}

// TestFactorySQLRefusesWithoutEveryEmbargoPolicy covers the readiness
// check on each allowed table (HOME-1163): factory_sql refuses every call
// while an embargo-policy table the login can read lacks its effective
// policy (dropped, row security off, UPDATE-only, permissive, altered, or
// shared with another role), or while the login holds a write privilege on
// an allowed table. The provision replaces the policy or revokes the
// privilege, and the login then reads only the visible run again.
func TestFactorySQLRefusesWithoutEveryEmbargoPolicy(t *testing.T) {
	f, owner, db := factoryAgentSQL(t)
	call := func() error {
		_, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`})
		return err
	}
	for _, c := range []struct{ what, change string }{
		{"a dropped policy", `DROP POLICY factory_reader_embargo ON public.run`},
		{"row security off", `ALTER TABLE public.run DISABLE ROW LEVEL SECURITY`},
		{"a write grant", `GRANT INSERT ON public.run TO factory_reader`},
		{"a column write grant", `GRANT UPDATE (state) ON public.run TO factory_reader`},
		// Policies with the right name and role that do not embargo SELECT.
		{"an UPDATE-only policy", `DROP POLICY factory_reader_embargo ON public.run;
CREATE POLICY factory_reader_embargo ON public.run AS RESTRICTIVE FOR UPDATE TO factory_reader USING (true)`},
		{"a permissive policy", `DROP POLICY factory_reader_embargo ON public.run;
CREATE POLICY factory_reader_embargo ON public.run FOR SELECT TO factory_reader USING (true)`},
		{"an altered rule", `ALTER POLICY factory_reader_embargo ON public.run USING (true)`},
		{"a policy made again in shape but not by the provision", `DROP POLICY factory_reader_embargo ON public.run;
CREATE POLICY factory_reader_embargo ON public.run AS RESTRICTIVE FOR SELECT TO factory_reader USING (true)`},
		{"a policy for another role too", `ALTER POLICY factory_reader_embargo ON public.run TO factory_reader, bosun_reader`},
	} {
		if _, err := owner.Exec(c.change); err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		if err := call(); !errors.Is(err, ErrNotReady) {
			t.Errorf("reader with %s: %v", c.what, err)
		}
		var made int
		if err := owner.QueryRow(`SELECT public.factory_reader_provision('factory_reader')`).Scan(&made); err != nil || made == 0 {
			t.Fatalf("provision after %s made %d: %v", c.what, made, err)
		}
		if err := call(); err != nil {
			t.Errorf("reader after the provision repairs %s: %v", c.what, err)
		}
		if got := strings.Join(titles(t, f, coderAtespace, db, `SELECT count(*)::text FROM run`), ","); got != "1" {
			t.Errorf("reader reads %s runs after the provision repairs %s", got, c.what)
		}
	}
}

// TestFactoryAgentsReadWithFactoryReader covers the login choice: a factory
// atespace reads with factory_reader, which never reads Discord requests,
// gloves-off ones included; without that login it gets an error, never
// another login.
func TestFactoryAgentsReadWithFactoryReader(t *testing.T) {
	f, _, db := factoryAgentSQL(t)
	got := titles(t, f, coderAtespace, db, `SELECT session_user::text`)
	if strings.Join(got, ",") != "factory_reader" {
		t.Errorf("factory agent login = %v", got)
	}
	// Discord requests are withheld: a request not filed yet names no issue.
	for _, q := range []string{`SELECT title FROM bosun_request ORDER BY id`, `SELECT title FROM bosun_request_status ORDER BY id`} {
		if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: q}); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("factory agent %s: %v", q, err)
		}
	}
	f.Factory = nil
	var pe *ParamError
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.As(err, &pe) {
		t.Errorf("no factory login: %v", err)
	}
}

// TestFactoryAgentsGetOnlyTheSQLTools covers the handler: a factory atespace
// lists and calls only factory_schema and factory_sql, and lists none
// without the factory_reader login, even with the cluster tools set.
func TestFactoryAgentsGetOnlyTheSQLTools(t *testing.T) {
	list := func(h *Handler, atespace string) []string {
		h.Verifier = atespaceVerifier{atespace}
		_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		tools, ok := out["result"].(map[string]any)["tools"].([]any)
		if !ok {
			t.Fatalf("%s: tools is not a list: %v", atespace, out)
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.(map[string]any)["name"].(string))
		}
		return names
	}
	sqlOn := &FactorySQL{Normal: &FactoryDB{}, Factory: &FactoryDB{}, FactoryAtespaces: []string{coderAtespace}}
	reader := &Reader{SQL: sqlOn, FactoryAtespaces: []string{coderAtespace}, DB: &sql.DB{}}
	h := &Handler{
		Reader: reader, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Limits: AtespaceLimits(nil, []string{coderAtespace}),
	}
	if got := strings.Join(list(h, coderAtespace), ","); got != "factory_schema,factory_sql" {
		t.Errorf("factory agent tools = %s", got)
	}
	if got := list(h, homelabAtespace); len(got) < 7 {
		t.Errorf("homelab tools = %v", got)
	}
	reader.SQL = nil
	if got := list(h, coderAtespace); len(got) != 0 {
		t.Errorf("factory agent without factory_sql = %v", got)
	}
	reader.SQL = &FactorySQL{Normal: &FactoryDB{}}
	if got := list(h, coderAtespace); len(got) != 0 {
		t.Errorf("factory agent without factory_reader = %v", got)
	}
	// A coder with ciLog also keeps ci_log.
	both := AtespaceLimits([]string{coderAtespace, "ci-only"}, []string{coderAtespace})
	if got := strings.Join(both[coderAtespace], ","); got != "ci_log,factory_schema,factory_sql" {
		t.Errorf("ciLog factory agent limit = %s", got)
	}
	if got := strings.Join(both["ci-only"], ","); got != "ci_log" {
		t.Errorf("ciLog coder limit = %s", got)
	}
	reader.SQL = sqlOn
	for _, name := range []string{"metrics", "logs", "k8s_get", "triage"} {
		got := h.call(context.Background(), actorjwt.Identity{Atespace: coderAtespace}, json.RawMessage(`{"name":"`+name+`","arguments":{}}`))
		if b, _ := json.Marshal(got); !strings.Contains(string(b), "Unknown tool: "+name) {
			t.Errorf("factory agent %s = %s", name, b)
		}
	}
}

// TestReaderRefusesWhileAnotherRoleOwnsAReadableTable covers a relation
// that the connector does not own (HOME-1163): the provision never fails on
// it, never grants it and tries to revoke a SELECT on it, and factory_sql
// answers not ready while the login can still read it.
func TestReaderRefusesWhileAnotherRoleOwnsAReadableTable(t *testing.T) {
	f, owner, db := factoryAgentSQL(t)
	super := &FactoryDB{BaseURL: strings.Replace(f.Normal.BaseURL, "bosun_reader@", "test@", 1)}
	t.Cleanup(super.Close)
	admin, err := super.open(db)
	if err != nil {
		t.Fatal(err)
	}
	other := "other_owner_" + db
	if _, err := admin.Exec(fmt.Sprintf(`CREATE ROLE %[1]q NOLOGIN;
CREATE TABLE public.foreign_issue (issue_key text);
INSERT INTO public.foreign_issue VALUES ('INTSEC-9');
ALTER TABLE public.foreign_issue OWNER TO %[1]q;
ALTER TABLE public.merge_lesson OWNER TO %[1]q;
-- The new owner becomes the grantor of the reader's SELECT; the test
-- starts from a table the reader cannot read.
REVOKE SELECT ON public.merge_lesson FROM factory_reader`, other)); err != nil {
		t.Fatal(err)
	}
	provision := func() {
		t.Helper()
		var made int
		if err := owner.QueryRow(`SELECT public.factory_reader_provision('factory_reader')`).Scan(&made); err != nil {
			t.Fatalf("provision with another role's tables: %v", err)
		}
	}
	provision()
	if unowned, err := migrations.Unowned(context.Background(), owner); err != nil || strings.Join(unowned, ",") != "foreign_issue,merge_lesson" {
		t.Errorf("unowned = %v, %v", unowned, err)
	}
	reader, err := f.Factory.open(db)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := reader.QueryRow(`SELECT count(*) FROM foreign_issue`).Scan(&n); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("factory_reader reads another role's table: %d, %v", n, err)
	}
	if got := titles(t, f, coderAtespace, db, `SELECT issue_key FROM work_item ORDER BY id`); strings.Join(got, ",") != "HOME-1,HOME-10" {
		t.Errorf("ready reader reads work_item = %v", got)
	}
	// Its owner's grant: the connector cannot revoke it, so factory_sql
	// refuses every call until it is gone.
	if _, err := admin.Exec(fmt.Sprintf(`SET ROLE %q; GRANT SELECT ON public.foreign_issue TO factory_reader; RESET ROLE`, other)); err != nil {
		t.Fatal(err)
	}
	provision()
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.Is(err, ErrNotReady) {
		t.Errorf("reader with another role's grant: %v", err)
	}
	// A column-only grant from its owner refuses calls too.
	if _, err := admin.Exec(fmt.Sprintf(`SET ROLE %q; REVOKE SELECT ON public.foreign_issue FROM factory_reader;
GRANT SELECT (issue_key) ON public.foreign_issue TO factory_reader; RESET ROLE`, other)); err != nil {
		t.Fatal(err)
	}
	provision()
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.Is(err, ErrNotReady) {
		t.Errorf("reader with another role's column grant: %v", err)
	}
	if _, err := admin.Exec(fmt.Sprintf(`SET ROLE %q; REVOKE SELECT (issue_key) ON public.foreign_issue FROM factory_reader; RESET ROLE`, other)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); err != nil {
		t.Errorf("reader after the grants are gone: %v", err)
	}
	// A grant on another role's table in another schema refuses calls too.
	if _, err := admin.Exec(fmt.Sprintf(`CREATE SCHEMA %[1]q AUTHORIZATION %[1]q;
SET ROLE %[1]q; CREATE TABLE %[1]q.foreign_private (issue_key text);
GRANT USAGE ON SCHEMA %[1]q TO factory_reader; GRANT SELECT (issue_key) ON %[1]q.foreign_private TO factory_reader;
RESET ROLE`, other)); err != nil {
		t.Fatal(err)
	}
	provision()
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.Is(err, ErrNotReady) {
		t.Errorf("reader with a grant in another schema: %v", err)
	}
	if _, err := admin.Exec(fmt.Sprintf(`SET ROLE %[1]q; REVOKE ALL ON %[1]q.foreign_private FROM factory_reader; RESET ROLE`, other)); err != nil {
		t.Fatal(err)
	}
	// A column grant on a withheld relation the connector owns refuses calls
	// until the provision revokes it.
	if _, err := owner.Exec(`GRANT SELECT (scope) ON public.grant_block TO factory_reader`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); !errors.Is(err, ErrNotReady) {
		t.Errorf("reader with a column grant on a withheld table: %v", err)
	}
	provision()
	if _, err := f.SQL(context.Background(), coderAtespace, SQLArgs{Database: db, Query: `SELECT 1`}); err != nil {
		t.Errorf("reader after the provision revokes the column grant: %v", err)
	}
}

// withheldSeed adds, after embargoSeed, what the storyboard's withheld flag
// covers (HOME-1169): HOME-50, which itsaplan labels security, with its
// run, attempt, PR, review verdict and triage row; six triage planner
// runs; and a proposal of r1 (filed as HOME-60) with two GetIssue calls,
// for HOME-1 (issue ID 1) and HOME-50 (issue ID 50). r1 and r3 triage
// HOME-1; r3's index also lists HOME-50, blocks HOME-1 on it and carries
// Joe's decision on it. r2 triages HOME-50. r4 still holds model text, and
// r5 a kagent task's error text. r6's delivery metrics list HOME-50 as an
// outlier.
const withheldSeed = `
INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id, blocked_reason)
 VALUES ('homelab', 50, 'HOME-50', 'factory/HOME-50', 'homelab-codex', 'factory-r-homelab', 'homelab-codex', 's50', 'WITHHELD');
INSERT INTO run (id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 SELECT 500, agent_key, id, 50, 'HOME-50', 'initial', 'WITHHELD', '', 1, 'closed' FROM work_item WHERE issue_key = 'HOME-50';
INSERT INTO delivery_attempt (id, run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id,
  kagent_namespace, kagent_agent, context_id, task_id, state, writer_epoch, kagent_outcome, finished_at)
 VALUES (500, 500, 1, 1, 1, 'd-HOME-50', 'initial', 'm500', 'factory-r-homelab', 'homelab-codex', 's50', 't500',
  'completed', 1, 'TASK_STATE_COMPLETED', '2026-12-01T12:00:00Z');
INSERT INTO pull_request (id, work_item_id, number, node_id, head_sha, state, created_at, title)
 SELECT 500, id, 8500, 'node-HOME-50', 'head-500', 'open', '2026-11-02T12:00:00Z', 'WITHHELD' FROM work_item WHERE issue_key = 'HOME-50';
INSERT INTO review_verdict (pull_request_id, head_sha, number, conclusion, title, summary, completed_at)
 VALUES (500, 'head-500', 8500, 'success', 'WITHHELD', 'WITHHELD', now());
INSERT INTO triage_index (issue_key, issue_id, title, summary, status, description_sha256)
 VALUES ('HOME-50', 50, 'WITHHELD', 'WITHHELD', 'Todo', 'x');
INSERT INTO planner_run (run_id, schedule, finished_at, triage_snapshot, final_message, failure, input_snapshot)
 VALUES ('r1', 'triage', '2026-12-01T10:00:00Z', '{"Index":[["HOME-1","","Todo","","",0,"visible"]],"Board":{"HOME-1":{"title":"visible"}}}', NULL, 'planner task is gone', NULL),
  ('r2', 'triage', '2026-12-01T11:00:00Z', '{"Index":[["HOME-50","","Todo","","",0,"WITHHELD"]],"Board":{"HOME-50":{"title":"WITHHELD"}}}', NULL, NULL, NULL),
  ('r3', 'triage', '2026-12-01T12:00:00Z', '{"Index":[["HOME-1","","Todo","","HOME-50",0,"visible"],["HOME-50","","Todo","","",1,"WITHHELD"]],
  "JoeDecisions":[{"id":1,"key":"HOME-50","field":"priority","value":"high","rationale":"WITHHELD","ageHours":1}],"Board":{"HOME-1":{"title":"visible"}}}', NULL, NULL, NULL),
  ('r4', 'triage', '2026-12-01T13:30:00Z', '{"Board":{"HOME-1":{"title":"visible"}}}', 'WITHHELD model text', NULL, NULL),
  ('r5', 'triage', '2026-12-01T13:00:00Z', '{"Board":{"HOME-1":{"title":"visible"}}}', NULL, 'kagent task WITHHELD error', NULL),
  ('r6', 'triage', '2026-12-01T14:00:00Z', NULL, NULL, NULL,
  '{"delivery_metrics":{"outliers":{"by_reviews":[{"issue":"HOME-50","hours":1},{"issue":"HOME-1","hours":2}]}}}');
INSERT INTO planner_proposal (run_id, fingerprint, disposition, issue_key, title)
 VALUES ('r1', 'homelab:delivery:fp1', 'backlog', 'HOME-60', 'visible');
INSERT INTO planner_tracker_attempt (run_id, fingerprint, operation, resource, writer_epoch)
 VALUES ('r1', 'homelab:delivery:fp1', 'GetIssue', '1', 1), ('r1', 'homelab:delivery:fp1', 'GetIssue', '50', 1);
`

// setWithheld records, as the connector does on a board read, the
// storyboard's publish rule for a HOME issue with these labels, and then
// redacts the stale planner snapshots.
func setWithheld(t *testing.T, owner *sql.DB, key string, issueID int, labels []string) {
	t.Helper()
	withheld, reason := publishrule.Withheld("HOME", labels)
	if _, err := owner.Exec(`INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld, reason)
 VALUES ($1, $2, $3, $4)
 ON CONFLICT (issue_key) DO UPDATE SET withheld = EXCLUDED.withheld, reason = EXCLUDED.reason`, key, issueID, withheld, reason); err != nil {
		t.Fatal(err)
	}
	redactStale(t, owner)
}

// redactStale redacts every stale planner snapshot, as the connector's
// sweep does after it records flags.
func redactStale(t *testing.T, owner *sql.DB) {
	t.Helper()
	if _, err := owner.Exec(`SELECT public.factory_reader_redact_stale(1000)`); err != nil {
		t.Fatal(err)
	}
}

// TestWithheldFlagFollowsTheStoryboard covers HOME-1169: a HOME issue
// labelled security is hidden from factory_reader, in the delivery chain,
// triage and the planner's history, until the storyboard would publish it;
// a missing flag falls back to the INTSEC and HUB rule; planner runs show
// only without model text or a task's error text; and no reader reads the
// flags or the full snapshots.
func TestWithheldFlagFollowsTheStoryboard(t *testing.T) {
	f, owner, db := factoryAgentSQL(t)
	if _, err := owner.Exec(withheldSeed); err != nil {
		t.Fatal(err)
	}
	setWithheld(t, owner, "HOME-1", 1, []string{"deferred"})
	setWithheld(t, owner, "HOME-50", 50, []string{"deferred", "security"})
	count := func(q string) int {
		t.Helper()
		got := titles(t, f, coderAtespace, db, q)
		if len(got) != 1 {
			t.Fatalf("%s = %v", q, got)
		}
		n, err := strconv.Atoi(got[0])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	queries := []string{
		`SELECT count(*) FROM work_item WHERE issue_key = 'HOME-50'`,
		`SELECT count(*) FROM delivery_attempt WHERE id = 500`,
		`SELECT count(*) FROM review_verdict WHERE number = 8500`,
		`SELECT count(*) FROM triage_index WHERE issue_key = 'HOME-50'`,
		`SELECT count(*) FROM planner_run WHERE run_id = 'r2'`,
		// r3 and r6 stay visible; they show HOME-50 only while published.
		`SELECT count(*) FROM planner_run WHERE run_id = 'r3' AND triage_snapshot::text ~ 'HOME-50'`,
		`SELECT count(*) FROM planner_run WHERE run_id = 'r6' AND input_snapshot::text ~ 'HOME-50'`,
		`SELECT count(*) FROM planner_tracker_attempt WHERE resource = '50'`,
	}
	visible := func(want int) {
		t.Helper()
		for _, q := range queries {
			if got := count(q); got != want {
				t.Errorf("%s = %d, want %d", q, got, want)
			}
		}
		// Always: r1, r3 and r6 of the six (r4 holds model text, r5 a
		// task's error text), and r1's GetIssue call for HOME-1.
		if got := titles(t, f, coderAtespace, db, `SELECT run_id FROM planner_run WHERE run_id IN ('r1', 'r3', 'r4', 'r5', 'r6') ORDER BY 1`); strings.Join(got, ",") != "r1,r3,r6" {
			t.Errorf("factory_reader reads planner runs %v", got)
		}
		if got := count(`SELECT count(*) FROM planner_tracker_attempt WHERE resource = '1'`); got != 1 {
			t.Errorf("factory_reader reads %d GetIssue calls for HOME-1", got)
		}
	}
	visible(0)
	factory, err := f.Factory.open(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"planner_run", "planner_tracker_attempt", "work_item", "triage_index", "pull_request", "review_verdict"} {
		var n int
		if err := factory.QueryRow(`SELECT count(*) FROM ` + rel + ` AS t WHERE row_to_json(t)::text ~ 'WITHHELD|HOME-50([^0-9]|$)'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("factory_reader reads %d withheld rows of %s: %v", n, rel, err)
		}
	}
	// The connector's full copy still holds HOME-50 for the agent.
	var full bool
	if err := owner.QueryRow(`SELECT triage::text ~ 'HOME-50' AND triage::text ~ 'WITHHELD' FROM factory_private.planner_snapshot WHERE run_id = 'r3'`).Scan(&full); err != nil || !full {
		t.Errorf("full r3 snapshot keeps HOME-50: %v, %v", full, err)
	}
	// No reader may read the flags or the full snapshots; Bosun keeps its
	// own grants on public (Joe's decision), not on factory_private.
	for name, login := range map[string]*FactoryDB{"factory_reader": f.Factory, "bosun_reader": f.Normal} {
		conn, err := login.open(db)
		if err != nil {
			t.Fatal(err)
		}
		for _, rel := range []string{"factory_private.issue_withheld", "factory_private.planner_snapshot"} {
			var n int
			if err := conn.QueryRow(`SELECT count(*) FROM ` + rel).Scan(&n); err == nil || !strings.Contains(err.Error(), "permission denied") {
				t.Errorf("%s reads %s: %d, %v", name, rel, n, err)
			}
		}
	}
	// Joe removes the label: the next board read records the issue as
	// published, and it becomes readable.
	setWithheld(t, owner, "HOME-50", 50, []string{"deferred"})
	visible(1)
	// With no flag, a HOME key is readable and a HUB key is not.
	if _, err := owner.Exec(`DELETE FROM factory_private.issue_withheld`); err != nil {
		t.Fatal(err)
	}
	redactStale(t, owner)
	visible(1)
	if got := count(`SELECT count(*) FROM work_item WHERE issue_key = 'HUB-3'`); got != 0 {
		t.Errorf("HUB-3 with no flag is readable")
	}
	// A published flag never unhides an INTSEC or HUB key.
	if _, err := owner.Exec(`INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld) VALUES ('HUB-3', 30, false)`); err != nil {
		t.Fatal(err)
	}
	if got := count(`SELECT count(*) FROM work_item WHERE issue_key = 'HUB-3'`); got != 0 {
		t.Errorf("HUB-3 with a published flag is readable")
	}
	// A recorded flag withholds a HOME issue whatever its key.
	setWithheld(t, owner, "HOME-50", 50, []string{"Private"})
	visible(0)
}
