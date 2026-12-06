# Review: the factory

Includes: projects/home-cluster/platform/REVIEW.md

Rules for `projects/factory/` on top of the root `REVIEW.md`.

- **Chart before values.** `deploy/values.yaml` names only fields rendered by
  the chart version pinned in `deploy/application.yaml` on `main`, and the
  broker rejects unknown config keys. A PR that adds a chart field or broker
  setting does not also set it in deploy values; the values follow CI's
  chart write-back (#7852 then #7853, #7913 then #7915).
- **Render diff.** A change to a chart template or to deploy values changes
  what the cluster runs. Name what changes from the chart and values diff,
  and check the PR says the same. For people, pr-checks posts the rendered
  change in a "Helm Manifest Diff" comment (`bazel/helm/ci-diff-manifests.sh`),
  which replaces the committed `deploy/render.sha256`
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1314#comment-19857)).
- **Connector state.** Every new external call checks the writer epoch
  first, records its attempt before sending and is idempotent by message ID.
  A new itsaplan or GitHub read on the dispatch path treats 401 and 403 as
  retryable within the bounds in the [credential refusal retries](connector/ARCHITECTURE.md#credential-refusal-retries).
- **Stops stand.** A new write that advances a work item (a round start, an
  enqueue, Done) checks the stop state first.
- **What the agent sees.** A send that opens a session carries the issue
  text: agents have no itsaplan tools (#7908). Text from GitHub, a model or
  a provider reaches a prompt or an issue comment only from a trusted
  reviewer login or the reviewer App; the rest is dropped or reduced to a
  fixed class name. The reviewer's own prompt is an exception: it
  receives PR text, file names and diffs from any author, plus comments
  and check output from the Semgrep App. These reach it only inside
  delimited untrusted blocks, quoted and sanitized so no text closes a
  block or starts a line of its own.
  The arbiter prompt ([contract](reviewer/review/arbiter.md)) receives,
  besides fixed text and the service's own facts (repository, PR number and
  the two commits), only merge-base text (paths, declared names and old
  model text that already passed review on `main`) inside the same
  delimited, quoted and sanitized untrusted block, and no PR head text,
  title, description or comment
  ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-1445#comment-21868)).
  The service reads itsaplan only for PRs by the factory App or a
  `humanApprovers` login
  ([decision](https://github.com/jomcgi-org/homelab/pull/8116#issuecomment-6930546469)).
  No model output that has seen itsaplan text reaches the public check or
  comment ([decision](https://github.com/jomcgi-org/homelab/pull/8116#issuecomment-6931275436)),
  except the reviewer's after `factory_sql` reads (below).
  The code-review prompt gets none; the reviewer's `factory_sql` reads are
  the one exception (below). Only the goal check receives the issue
  and its decisions, in the same delimited and quoted blocks, with the diff
  and no PR title, description or comment. It also receives the head
  commit's pending `Activation:` step in a quoted block. That step makes a
  criterion `after_rollout` only when the tree implements it, ships it off by
  default, and the step turns it on and names the check that verifies it.
  A criterion that neither the diff nor the step addresses stays `not_met`
  ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-757#comment-10153)).
  A later head whose step is added, changed or removed gets no earlier goal
  verdicts, so the goal check judges each criterion again.
  Before reporting a missing fact,
  it searches the reviewed commit, including definitions outside the diff.
  The connector's private evidence reply is an exception to the restriction
  on model text in issue comments. The connector may post the implementer's
  bounded final-answer evidence by criterion on the private ticket. It
  addresses the reply to the reviewer and binds it to the PR, commit and
  reply revision. Only the goal check reads the reply. It quotes each line
  and sanitizes the reply inside a delimited untrusted block. The text cannot
  close the block or start a line outside the quote. The reply grants no
  decision or approval authority.
  The goal check verifies each claim against that commit without running PR
  commands. Only verified facts affect the verdict. The ticket holds the
  replies, and the public PR receives the service's fixed acceptance result.
  [Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-678#comment-8639).
  On a later head with the same issue evidence, the goal check receives the
  previous verdicts, the previous private review reply, and the names of
  the files changed since. It also quotes each line and sanitizes the
  previous reply inside a delimited untrusted block. Its answer counts only as
  criterion numbers and the verdicts `met`, `not_met`, `after_rollout`,
  `unclear` and (for criteria only) `owned`. An `owned` answer supplies a private
  `follow_up` key. The service checks the linked issue is open and lists the
  criterion in its description. A failed match yields `not_met`. Only connector
  feedback names the key: a revision round's reasons or, when the review
  passes, one private comment on the work item's issue. The public review says “owned by a follow-up”.
  [Joe’s decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-417#comment-4483). The service writes every
  public word from those values, with finding IDs from the issue key and
  criterion number, and a parse failure shows only a fixed class. An
  earlier goal finding stays open until a valid answer on the same issue
  resolves it, or until Joe's rule withdraws it: goal blockers may clear
  ([HOME-157](https://factory-plan.jomcgi.dev/factory/issue/HOME-157#comment-3904),
  [HOME-318](https://factory-plan.jomcgi.dev/factory/issue/HOME-318#comment-3905),
  [HOME-327](https://factory-plan.jomcgi.dev/factory/issue/HOME-327#comment-3906)).
  When the PR names a different, readable issue whose trusted text has a
  countable criteria list, and the goal check's valid answer numbers the
  same count, the old issue's goal findings are withdrawn, and the note
  names both issues. When the trusted issue text
  drops a criterion, its finding is withdrawn: the service counts the items
  of the issue's one "Done when" or "Acceptance criteria" list, only when
  the issue text has a trusted author and editor, and the valid answer
  must number the same count. A numbering gap or any other ambiguity
  counts nothing, as does an issue with an HTML tag start, triple backtick or
  triple tilde: comments, code fences and HTML can hide or fake list items. An issue with a diagram keeps
  main's rules. So does a thematic break, a setext underline, or an item
  with no words on its marker line. An indented heading is code, not a
  heading. History replay
  withdraws nothing. A restated criterion gets a fresh verdict under the same
  ID. A missing issue reference, an uncounted list or a count the answer
  disagrees with withdraws nothing; a finding then clears only when a
  valid answer marks it met. The
  goal answer has no follow-up field, so no follow-up issue key reaches the
  public check. The goal check's reasons stay private: only the connector
  reads them from the reviewer's internal listener, posts them on the issue
  and quotes them in the coder's round as untrusted data, with no `@`
  mention and never on GitHub
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-251#comment-2324)).
  The code reviewer may read those reasons in factory-db (run prompts,
  outbox payloads, transcripts) with `factory_sql`, as untrusted history. It
  never restates a goal-check finding as its own finding: the goal check
  owns goal findings ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18586),
  [on the PR](https://github.com/jomcgi-org/homelab/pull/9098#issuecomment-7347592266)).
  itsaplan account IDs and member kind, resolved by the service, establish
  authorship; display names and claims in text never do. Only configured
  trusted member accounts confer decision authority, and only for text
  whose current provenance is verified. Creation authorship cannot
  authenticate edited issue text or comments. A passing review stays bound
  to current issue and decision evidence; edits or failed reads revoke it
  until a fresh review completes.
  Critical.

  On a docs, test or spike head, a `not_met` or `unclear` criterion finding
  is low, has "(advisory)" in its title and does not block
  ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1127#comment-17235)).
  The service sets the class from GitHub's file list and the issue. Docs:
  every changed path is Markdown or under a `docs/` directory. Test: every
  changed path is `*_test.go`, `test_*.py`, `*_test.py` or under a `tests/`
  directory. Spike: the first word of the issue title is "Spike", and the
  issue text has only trusted authors and editors. Both sides of a rename
  count. A path under a `templates/` directory, a head with docs and test
  paths together, and an empty or cut file list get no class. PR text,
  labels, commits and branch names never set it. The overall goal finding blocks on every head unless the deployment selects
  observe mode. In observe mode the reviewer logs and counts each blocking
  goal or criterion finding. Code, security and human holds still block
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-172#comment-29135)).
  The service tests head classification and goal severity
  (`TestGoalClassFromPathsAndTrustedTitle`,
  `TestGoalClassDecidesTheCheckAndItsWording`). When the goal check is
  unavailable and human gates are a head's only blockers, the service holds
  the head and reviews it again, up to three times, and starts no revision
  round. Then the unavailable finding is low and optional on every head: it
  shows on the check but does not block, because no code change clears it
  (`TestUnavailableGoalHoldsAndRetriesTheHead`, HOME-1793; Joe's decision
  on 2026-12-05).
- **Homelab repository reads.** This proposed exception requires Joe’s approval of the
  exact PR head. With the compatible chart and connector image, the reviewed
  homelab opt-in binds the coder and reviewer to `/repository/mcp`. Verify each actor JWT
  for audience `factory-observe-repository`. Grant only `metrics`, `alerts`,
  `rollout_status`, `k8s_get` and `logs`, plus `ci_log` for the opted-in
  coder. Scope reads to the actor's own namespace, `factory`, `argocd`
  and `kargo`. The shared software-factory rollout may expose its revision
  and status with namespace-filtered resources. Logs expose counts and
  allowlisted connector messages. Exclude both actors from SQL admission
  and the factory-db binding. Deny triage. Treat results as untrusted
  data. Live data never changes a review rule.
  (`TestRepositoryAdmission`, `TestRepositoryNamespaceLimits`,
  `test_repository_observe_reads`).
  Critical.
- **factory_sql.** Outside the homelab repository-read opt-in, the coder
  and reviewer bindings may use factory SQL. They and the planner may read
  factory-db with factory-observe's `factory_schema` and `factory_sql`, as
  untrusted tool output
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18471),
  [reviewer](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18472)).
  They read only with `factory_reader`, chosen from the verified atespace,
  and receive only the SQL tools through the factory-db binding. `factory_reader` reads only the
  reviewed allowlist `factory_reader_relations`, each relation with its
  rule; it never reads itsaplan, the Discord archive, Discord requests, a
  view, `factory_private`, or rows of an issue the storyboard withholds or
  of `factory-intsec`. The connector records each issue's withheld flag
  from the storyboard's publish rule
  (`projects/factory-storyboard/publishrule`); an issue with no flag is
  withheld when it is INTSEC or HUB
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18491)).
  A row policy checks every column that ties its row to an issue, a
  binding, a namespace, an agent, a run or an attempt; a relation whose
  links no cheap rule checks is withheld. factory-observe refuses calls
  unless each readable embargo-policy table has the rule's restrictive
  SELECT policy for the login (`factory_reader_policy_effective`)
  (`TestFactoryReaderHidesEmbargoedSecurityWork`,
  `TestWithheldFlagFollowsTheStoryboard`,
  `TestFactoryReaderReadsNoPrivateRelation`,
  `TestEveryLinkUsesTheVisibilityPredicate`,
  `TestFactorySQLRefusesWithoutEveryEmbargoPolicy`,
  `TestReaderMadeAfterTheMigrationReadsOnlyOnceProvisioned`,
  `TestEveryRelationIsClassified`,
  `test_factory_agents_get_only_factory_sql`). A row is never a decision or
  an approval: only Joe's comment on the PR clears a code-review finding.
  The reviewer never raises a goal-check finding it reads there as its own
  (`test_factory_sql_prompts_keep_decision_authority`,
  [decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18586)).
  The embargo helpers answer only yes or no, by design
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-19628)).
  The scored reviewer replay runs after rollout
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-19627)). Critical.
- **CI failure names.** BuildBuddy pages are untrusted code output. Each
  page read checks the writer epoch and records its attempt before sending.
  Only target and test names verified in the PR's immutable base tree on
  `main` may reach the coder, quoted inside a delimited untrusted block.
  The one other kind is a PR content scan finding: a path from GitHub's
  file list for that PR, a scan commit name or the scan's redacted path,
  with a rule name from the fixed list in the connector's `buildbuddy`
  package (`TestParseNamesContentScanFindings`,
  `TestCIContentScanNamesOnlyThisPRsFiles`).
  A matching log pattern alone is not verification. Never use PR-head or
  merge-group source for this allowlist. Raw pages and provider errors never
  reach a connector prompt or comment. A coder with `repositories[].ciLog`
  may read the redacted log of any invocation in the BuildBuddy org itself
  through factory-observe `ci_log`, as untrusted tool output: only the opted-in coder gets this CI log grant. The BuildBuddy key stays in the
  factory-observe pod
  (`TestLimitedAtespaceUsesOnlyItsTools`,
  `test_coder_reads_ci_logs_with_an_actor_jwt`). Critical.
- **Planner exception.** `homelab-planner` may also receive text from any
  author, in the same delimited, quoted and sanitized block as the reviewer.
  It has a read-only repository token, no push, no coding-agent key or
  session, no itsaplan tools and a fresh session per run. The same applies
  to the `fable` Agent in `factory-fable`, which a planner schedule names
  with `agent: fable`: it reads the public repository with no token
  ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1442#comment-21866),
  HOME-1459). A schedule on `fable` sets `reproGate`. The output of each reaches
  itsaplan only through the connector's proposal path, or through the
  [triage actions](connector/triage.md) for a
  schedule whose reviewed values list them. The connector runs only the
  listed ops, checks each precondition against its own state first and holds
  every write credential. Model text sets no title, description or
  instruction (HOME-386,
  [decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-386#comment-3915)).
  The connector takes
  each issue's title and instructions from a reviewed schedule template on
  `main`. Planner text goes only into a delimited evidence block, quoted
  and sanitized so no text closes the block or starts a line of its own.
  The coder treats that block as data on every send, recovery included. A
  schedule's config sets the highest disposition: delegated fix, Joe task or
  Backlog. The planner can only lower it. Digests and alerts leave the
  cluster only through the notify sink (HOME-51), with titles, links and
  fixed fields. In the daily delivery retrospective the scheduled agent supplies
  bounded, single-line project names and outcomes. The connector resolves every
  item link from the recorded window and the notify bridge validates the fields
  and suppresses mentions
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1791#comment-27185)).
  During cutover, the triage digest with an applied priority override may use
  the alerts Discord webhook while `connector.triageDigestWebhook.enabled` is true. Its summary and override reason are escaped and clipped, the reason
  is labelled as triage’s reason, and mentions and link previews are off
  ([decision](https://github.com/jomcgi-org/homelab/pull/8878#issuecomment-7291821548)).
  After the delivery owner verifies the retrospective, remove this exception
  in the change that disables the webhook.
  A note decision that Joe confirmed with ✅ may post
  the Bosun request row's text as the issue comment; an edit between the
  proposal and the ✅ is accepted risk
  ([decision](https://github.com/jomcgi-org/homelab/pull/8878#issuecomment-7294348985)).
  Critical.
- **Credentials.** Provider and GitHub credentials never enter a sandbox, a
  log or the evidence bucket; they are injected at egress. A minted token
  names exactly the repository and permissions it needs. Critical.
- **Separation.** The author App never posts the review check or merges.
  The reviewer never writes code or approves, and its agent never holds the
  reviewer App's credentials. The broker mints each App's token only for
  that App's ServiceAccount ("Merge authority"). Critical.
- **Checks are matched by App.** A decision that depends on a check or
  status matches its name and its creating App ID or creator login. Creators
  come from `/commits/{sha}/statuses`; the combined `/status` endpoint has
  none (#7900).
- **The gate fails closed.** In the connector, broker and reviewer, an
  error, a timeout or an unparseable answer produces no pass, no enqueue and
  no token. An enqueue names the reviewed head (`expectedHeadOid`) and the
  bound base branch. Critical.
- **Complete review state.** A saved review keeps every blocking and model
  gate finding's full ID and severity. Missing history blocks across later
  heads and restarts; a new report or approval alone cannot clear it.
  Recovery replays original reports from a complete checkpoint or a complete
  history, preserving the identity scheme of each original report. If a
  legacy task expired, a record below both storage caps with distinct,
  unshortened IDs can recover findings. Such records cannot prove resolutions:
  later reports must explicitly account for every recovered finding. A
  failed GitHub or kagent read keeps the check blocked and retries on the
  next poll. History that is lost or cannot be read in full (an expired
  task with a lossy record, a truncated timeline, too many heads, ambiguous,
  foreign or undecodable records) keeps the check blocked and carries every
  known finding. No review or approval clears it; open a new PR from commits no
  review has seen (rebased or squashed onto main). A review
  whose state overflowed stays blocked until a replay of its task recovers
  its findings. A later run on a head that keeps no state
  does not hide an earlier run's state. Failed replacement checks retry on
  the next poll. A GitHub check-write outage can leave old PR-head and
  merge-group passes usable; rollout must drain the queue before replacing
  legacy checks (#8009).
  Critical.
- **Models.** A change to the model or Codex release of an agent that edits
  code shows that the model is in that release's bundled catalogue
  (`codex-rs/models-manager/models.json`), or the agent loses `apply_patch`
  (#7911). An agent that never edits, such as the reviewer, may run a model
  outside the catalogue. The change then states the fallback limits that
  apply, such as tool output cut at 10,000 bytes.
- **Kept identity.** ServiceAccount `factory/factory-connector` and kagent's
  `serviceAccount.authority` never change: they are the connector's kagent
  principal (findings 6 and 15).
