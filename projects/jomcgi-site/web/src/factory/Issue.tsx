import { useEffect, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { Heading } from "@astryxdesign/core/Heading";
import { Link } from "@astryxdesign/core/Link";
import { Outline, type OutlineItem } from "@astryxdesign/core/Outline";
import type {
  Issue,
  TimelineEvent,
} from "../../../../factory-storyboard/schema/types";
import { LinkRow, LinkRows, PullRequestGlyph } from "../components/LinkRow";
import { Prose } from "../components/Prose";
import {
  elapsed,
  formatDate,
  formatDay,
  formatInstant,
  lookup,
  paths,
  projectName,
  type Entry,
  type Snapshot,
} from "./data";
import { excerpt } from "./links";
import { recall, remember, useExpanded, useFrame } from "./memory";
import {
  Arrow,
  LoadNotice,
  NotAvailable,
  PagerLink,
  sessionOrder,
  Status,
  Trail,
} from "./parts";
import { routeOf, spanText } from "./route";
import { TranscriptTurn } from "./Session";
import { queryName, queryOfAddress, results, workHref } from "./work";

type SessionEvent = Extract<TimelineEvent, { kind: "session" }>;
type ReviewEvent = Extract<TimelineEvent, { kind: "review" }>;
type TimelineRow =
  | { kind: "event"; event: Exclude<TimelineEvent, SessionEvent> }
  | { kind: "session"; sessionId: string; events: SessionEvent[] };

const byTime = (a: TimelineEvent, b: TimelineEvent) =>
  Date.parse(a.at) - Date.parse(b.at);
const lastOf = <K extends TimelineEvent["kind"]>(issue: Issue, kind: K) =>
  issue.timeline
    .filter(
      (event): event is TimelineEvent & { kind: K } => event.kind === kind,
    )
    .sort(byTime)
    .at(-1);

/** Consecutive turns of one session read as one row. */
function timelineRows(timeline: TimelineEvent[]): TimelineRow[] {
  const rows: TimelineRow[] = [];
  for (const event of [...timeline].sort(byTime)) {
    const last = rows.at(-1);
    if (event.kind !== "session") rows.push({ kind: "event", event });
    else if (last?.kind === "session" && last.sessionId === event.sessionId)
      last.events.push(event);
    else
      rows.push({
        kind: "session",
        sessionId: event.sessionId,
        events: [event],
      });
  }
  return rows;
}
/** The exporter's default text repeats the event's own heading. */
const defaultTexts = new Set([
  "Issue opened",
  "Pull request opened",
  "Pull request merged",
  "Session turn",
  "Changes requested",
  "Review approved",
  "Stopped",
]);
export const reviewId = (event: ReviewEvent) =>
  `review-${event.prNumber}-${event.round}`;

function PullRequest({ number, label }: { number: number; label: string }) {
  return (
    <Link
      href={paths.pr(number)}
      type="inherit"
      weight="semibold"
      color="inherit"
      hasUnderline
    >
      {label}
      <Arrow to="out" />
    </Link>
  );
}
function EventDetail({
  event,
}: {
  event: Exclude<TimelineEvent, SessionEvent>;
}) {
  switch (event.kind) {
    case "opened":
      return <strong>Issue opened</strong>;
    case "pullRequest":
      return (
        <PullRequest
          number={event.prNumber}
          label={`PR #${event.prNumber} opened`}
        />
      );
    case "review":
      return (
        <>
          <PullRequest
            number={event.prNumber}
            label={`PR #${event.prNumber}`}
          />
          <strong>
            Review round {event.round}: {event.outcome}
          </strong>
        </>
      );
    case "check":
      return (
        <strong>
          {event.name}: {event.result}
        </strong>
      );
    case "mergeQueue":
      return <strong>Merge queue: {event.state}</strong>;
    case "merged":
      return (
        <PullRequest
          number={event.prNumber}
          label={`PR #${event.prNumber} merged`}
        />
      );
    case "stopped":
      return <strong>Stopped</strong>;
  }
}
/** A row's place in the page, for a jump to it. A review keeps the name
 * the summary above links to. */
const rowId = (row: TimelineRow, index: number) =>
  row.kind === "session"
    ? `session-row-${index}`
    : row.event.kind === "review"
      ? reviewId(row.event)
      : `event-${index}`;
/** An event in a few words, for the list of the page's parts. */
function eventName(event: Exclude<TimelineEvent, SessionEvent>): string {
  switch (event.kind) {
    case "opened":
      return "Issue opened";
    case "pullRequest":
      return `Opened PR #${event.prNumber}`;
    case "review":
      return `Review ${event.round}: ${event.outcome.toLowerCase()}`;
    case "check":
      return `${event.name}: ${event.result.toLowerCase()}`;
    case "mergeQueue":
      return `Merge queue: ${event.state.toLowerCase()}`;
    case "merged":
      return `Merged PR #${event.prNumber}`;
    case "stopped":
      return "Stopped";
  }
}
/** A session in the issue's history, folded to one line: its name, how many
 * turns, and how it starts. Open, it holds every turn, so the reader follows
 * the whole issue in one column. The link beside its name opens the same
 * turns on a page of their own. The fold stays open on Back and Forward. */
function SessionFold({
  sessionId,
  name,
  events,
  snapshot,
}: {
  sessionId: string;
  name: string;
  events: SessionEvent[];
  snapshot: Snapshot;
}) {
  const session = lookup(snapshot.sessions, sessionId);
  // A review can fall between turns of one session, which splits it into
  // two rows. Each row holds only its own turns and opens on its own.
  const numbers = new Set(events.map(({ turn }) => turn));
  const { recall, sheet } = useFrame();
  const [open, setOpen] = useExpanded(
    `session-${sessionId}-${events[0]?.turn ?? 0}`,
    // A return from the session's own page finds its turns open.
    recall().select === `session-${sessionId}`,
  );
  const turns = (session?.turns ?? []).filter(({ number }) =>
    numbers.has(number),
  );
  // How the session starts, from its first turn that has plain words.
  const preview = turns
    .filter((turn) => !turn.withheld)
    .map((turn) => excerpt(turn.text))
    .find(Boolean);
  const count = events.length;
  return (
    <div className="event session-fold">
      <Collapsible
        isOpen={open}
        onOpenChange={setOpen}
        chevronPosition="start"
        trigger={
          <span className="fold-title">
            <strong>{name}</strong>
            <span className="fold-count">
              {count === 1 ? "one turn" : `${count} turns`}
            </span>
          </span>
        }
      >
        {open && (
          <div className="fold-body">
            {turns.map((turn, index) => (
              <TranscriptTurn
                key={turn.number}
                turn={turn}
                level={sheet ? 4 : 3}
                anchored={false}
                showTime={turn.at !== turns[index - 1]?.at}
              />
            ))}
            {!session && <NotAvailable label={name} />}
          </div>
        )}
      </Collapsible>
      {/* Folded, the session says how it starts, under its name. */}
      {!open && preview && <p className="fold-excerpt">{preview}</p>}
      <p className="fold-link">
        <Link
          href={paths.session(sessionId)}
          type="inherit"
          color="inherit"
          hasUnderline
          aria-label={`Open the transcript of ${name}`}
        >
          Open transcript
          <Arrow to="right" />
        </Link>
      </p>
    </div>
  );
}

export type Finding = {
  severity: string;
  title: string;
  /** The reviewer's own name for the finding, and the file it is about. */
  id?: string;
  body: string;
};
export type ReviewParts = {
  /** The count of findings, in the reviewer's words. */
  summary?: string;
  /** What the reviewer read: commits, files and rules. */
  basis: string[];
  sections: { title: string; body: string; findings?: Finding[] }[];
};
/** A commit's full name reads as its first ten characters. */
const shortCommits = (text: string) =>
  text.replace(/\b([a-f0-9]{10})[a-f0-9]{30}\b/g, "`$1`");
/** The findings under one heading, when each is a list item that starts
 * with its severity in bold. Any other shape stays as written. */
function findingsOf(body: string): Finding[] | undefined {
  const items = body.split(/\n(?=- )/).map((item) => item.trim());
  const findings: Finding[] = [];
  for (const item of items) {
    const match = /^- \*\*([a-z]+)\*\*\s+([\s\S]+)$/.exec(item);
    if (!match) return undefined;
    const rest = match[2]!;
    const named =
      /^(?:`[^`\n]+`[ \t]+)?(\S[^\n]{0,300}?)[ \t]\(`([^`\n]+)`\):\s*([\s\S]*)$/.exec(
        rest,
      );
    findings.push(
      named
        ? {
            severity: match[1]!,
            title: named[1]!,
            id: named[2]!,
            body: named[3]!.replace(/\n {2}/g, "\n\n").trim(),
          }
        : { severity: match[1]!, title: "", body: rest },
    );
  }
  return findings.length ? findings : undefined;
}
/** A reviewer's report in its parts. The report is agent-written text in a
 * loose Markdown shape: a count, what was read, then sections of findings.
 * The page leads with the count and the blocking findings. */
export function reviewParts(text: string): ReviewParts {
  const blocks = text
    .replace(/\r\n?/g, "\n")
    .trim()
    .split(/\n(?=###\s)/);
  const lead = blocks[0]?.startsWith("###") ? "" : (blocks.shift() ?? "");
  const [first, ...basis] = lead
    .split(/\n[ \t]*\n/)
    .map((part) => part.trim())
    .filter(Boolean);
  // A count is one short line. A longer opening is part of what was read.
  const summary = first && first.length <= 120 ? first : undefined;
  const sections = blocks.map((block) => {
    const [head = "", ...rest] = block.split("\n");
    const body = rest.join("\n").trim();
    return {
      title: head.replace(/^###\s+/, "").trim(),
      body,
      findings: findingsOf(body),
    };
  });
  // What blocks the change comes first.
  sections.sort(
    (a, b) =>
      Number(/^blocking/i.test(b.title)) - Number(/^blocking/i.test(a.title)),
  );
  return {
    summary,
    basis: (summary ? basis : [first, ...basis]).filter(
      (part): part is string => Boolean(part),
    ),
    sections,
  };
}
const capital = (word: string) => word.charAt(0).toUpperCase() + word.slice(1);

/** A review round with the reviewer's findings, folded to its outcome and
 * the count of findings. Open, the findings read as the brief does: the
 * same Markdown renderer, which never makes HTML from the text, with the
 * blocking findings first and what the reviewer read last. The fold stays
 * open on Back and Forward. */
function ReviewFold({
  event,
  findings,
  named,
}: {
  event: ReviewEvent;
  findings: string;
  /** True when the address names this round: it opens. */
  named: boolean;
}) {
  const [open, setOpen] = useExpanded(
    `review-${event.prNumber}-${event.at}`,
    named,
  );
  useEffect(() => {
    if (named) setOpen(true);
    // The address opens the fold once; the reader can close it again.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [named]);
  const parts = reviewParts(findings);
  const preview = excerpt(parts.summary ?? findings);
  return (
    <div className="event review-fold">
      <Collapsible
        isOpen={open}
        onOpenChange={setOpen}
        chevronPosition="start"
        trigger={
          <span className="fold-title">
            <strong>
              Review round {event.round}: {event.outcome}
            </strong>
            <span className="fold-count">PR #{event.prNumber}</span>
          </span>
        }
      >
        {open && (
          <div className="fold-body findings">
            {parts.summary && (
              <p className="findings-summary">{parts.summary}</p>
            )}
            {parts.sections.map(({ title, body, findings: list }, at) => (
              <section key={`${at}-${title}`} className="findings-section">
                <h4>{title}</h4>
                {list ? (
                  <ul className="finding-list">
                    {list.map((finding, index) => (
                      <li key={index} data-severity={finding.severity}>
                        <p className="finding-head">
                          <span className="severity">
                            {capital(finding.severity)}
                          </span>
                          {finding.title && <strong>{finding.title}</strong>}
                        </p>
                        <Prose text={finding.body} headingLevel={5} />
                        {finding.id && (
                          <p className="finding-ref">
                            <code>{finding.id}</code>
                          </p>
                        )}
                      </li>
                    ))}
                  </ul>
                ) : (
                  <Prose text={body} headingLevel={5} />
                )}
              </section>
            ))}
            {parts.basis.length > 0 && (
              <details className="tool">
                <summary>What the reviewer read</summary>
                <Prose
                  text={shortCommits(parts.basis.join("\n\n"))}
                  headingLevel={5}
                />
              </details>
            )}
            <p className="fold-link">
              <PullRequest
                number={event.prNumber}
                label={`Open PR #${event.prNumber} on GitHub`}
              />
            </p>
          </div>
        )}
      </Collapsible>
      {/* Folded, the review says how many findings it has. */}
      {!open && preview && <p className="fold-excerpt">{preview}</p>}
    </div>
  );
}
/** Each pull request the snapshot or the timeline names, in the order of
 * its first event, with what happened to it. */
function pullRequests(issue: Issue) {
  const found = new Map<
    number,
    { opened?: string; merged?: string; rounds: number; last?: string }
  >();
  // The snapshot's own list names a PR before it has any event, such as a
  // replacement after a recut, and gives its title.
  const titles = new Map<number, string>();
  for (const { number, title } of issue.pullRequests ?? []) {
    titles.set(number, title);
    found.set(number, { rounds: 0 });
  }
  for (const event of [...issue.timeline].sort(byTime)) {
    if (!("prNumber" in event)) continue;
    const pr = found.get(event.prNumber) ?? { rounds: 0 };
    if (event.kind === "pullRequest") pr.opened ??= event.at;
    if (event.kind === "merged") pr.merged = event.at;
    if (event.kind === "review") {
      pr.rounds = Math.max(pr.rounds, event.round);
      pr.last = event.outcome;
    }
    found.set(event.prNumber, pr);
  }
  // Order by each PR's first event; a PR with none keeps the list's order
  // after them.
  const first = new Map<number, number>();
  for (const event of issue.timeline)
    if ("prNumber" in event && !first.has(event.prNumber))
      first.set(event.prNumber, Date.parse(event.at));
  const ordered = [...found].sort(([a], [b]) => {
    const x = first.get(a);
    const y = first.get(b);
    if (x === undefined || y === undefined)
      return x === y ? 0 : x === undefined ? 1 : -1;
    return x - y;
  });
  return ordered.map(([number, pr]) => {
    const rounds =
      pr.rounds === 1 ? "one review round" : `${pr.rounds} review rounds`;
    // The snapshot records events, not a pull request's current state, so
    // the row says only what happened: the merge, the last review, or when
    // it opened. It never claims the PR is open or closed.
    const facts = pr.merged
      ? `Merged ${formatDay(pr.merged)}${pr.rounds ? `, after ${rounds}` : ""}`
      : pr.last
        ? `Round ${pr.rounds}: ${pr.last.toLowerCase()}`
        : pr.opened
          ? `Opened ${formatDay(pr.opened)}`
          : undefined;
    return { number, title: titles.get(number), facts };
  });
}
/** The facts a reader wants before the detail, as one sentence: when,
 * how long, how much work. */
export function issueSentence(issue: Issue): string {
  const turns = issue.timeline.filter(
    (event): event is SessionEvent => event.kind === "session",
  );
  return sentenceOf(
    lastOf(issue, "opened")?.at,
    lastOf(issue, "merged")?.at,
    turns,
  );
}
/** The part of that sentence that the index gives, until the record is here. */
export const entrySentence = (entry: Entry) =>
  sentenceOf(entry.openedAt, entry.mergedAt);
function sentenceOf(
  opened?: string,
  merged?: string,
  turns: SessionEvent[] = [],
): string {
  const parts: string[] = [];
  if (opened) parts.push(`Opened ${formatDay(opened)}`);
  if (merged) {
    const took = opened && elapsed(opened, merged);
    parts.push(took ? `merged ${took} later` : `merged ${formatDay(merged)}`);
  }
  const sessions = new Set(turns.map(({ sessionId }) => sessionId)).size;
  if (sessions)
    parts.push(
      `${parts.length ? "in " : ""}${sessions === 1 ? "one session" : `${sessions} sessions`} of ${turns.length === 1 ? "one turn" : `${turns.length} turns`}`,
    );
  if (!parts.length) return "";
  const sentence = parts.join(", ");
  return `${sentence[0]!.toUpperCase()}${sentence.slice(1)}.`;
}
/** Where the issue stands now, when the sentence of dates does not say:
 * the last review of work in progress, the reason work stopped, or that no
 * turn has finished: the snapshot has no record of a turn that still runs.
 * A shipped issue with a merge needs no more words. */
export function standing(
  issue: Issue,
): { text: string; review?: ReviewEvent; count?: string } | undefined {
  const merged = lastOf(issue, "merged");
  if (issue.state === "Shipped")
    return merged
      ? undefined
      : { text: "The snapshot records no merged factory pull request for it." };
  if (issue.state === "Stopped") {
    const reason = lastOf(issue, "stopped")?.text;
    return {
      text:
        reason && !defaultTexts.has(reason)
          ? `Stopped: ${reason}`
          : "The snapshot does not give the reason work stopped.",
    };
  }
  const review = lastOf(issue, "review");
  if (review) {
    const count = review.findings
      ? reviewParts(review.findings).summary
      : undefined;
    const outcome =
      review.outcome === "Approved"
        ? `approved PR #${review.prNumber}`
        : `asked for changes to PR #${review.prNumber}`;
    return {
      text: `Review round ${review.round} ${outcome} on ${formatDay(review.at)}.`,
      review,
      count,
    };
  }
  if (
    !issue.timeline.some(
      (event) => event.kind === "session" || event.kind === "pullRequest",
    )
  )
    return { text: "The snapshot has no finished session turn for it yet." };
  return undefined;
}
/** Review rounds a pull request's history skips. The page says so, and
 * does not show the rounds it has as the whole history. */
export function missingRounds(issue: Issue): string[] {
  const rounds = new Map<number, Set<number>>();
  for (const event of issue.timeline)
    if (event.kind === "review")
      rounds.set(
        event.prNumber,
        (rounds.get(event.prNumber) ?? new Set()).add(event.round),
      );
  const notes: string[] = [];
  for (const [number, seen] of rounds) {
    const gaps: number[] = [];
    // A round number is the publisher's. A very large one is not counted
    // through.
    const last = Math.min(Math.max(...seen), 100);
    for (let round = 1; round < last; round++)
      if (!seen.has(round)) gaps.push(round);
    if (!gaps.length) continue;
    const list =
      gaps.length === 1
        ? `round ${gaps[0]}`
        : `rounds ${gaps.slice(0, -1).join(", ")} and ${gaps.at(-1)}`;
    notes.push(
      `The snapshot has no verdict for review ${list} of PR #${number}.`,
    );
  }
  return notes;
}

/** The list an issue is read in: the results at an address of the work
 * browser, when the issue is one of them, and its project in key order
 * otherwise. */
export function listOf(
  snapshot: Snapshot,
  key: string,
  goalId: string,
  from?: string,
) {
  const query = queryOfAddress(from);
  if (from && query) {
    const entries = results(snapshot, query);
    if (entries.some((entry) => entry.issueKey === key))
      return { name: queryName(query), href: from, entries };
  }
  const many = Object.keys(snapshot.goals).length > 1;
  return {
    name: projectName(goalId, lookup(snapshot.goals, goalId)?.title),
    href: workHref({ project: many ? goalId : undefined, sort: "oldest" }),
    entries: snapshot.index.filter((entry) => entry.goalId === goalId),
  };
}
/** Where the reader is: the way back to the list, the issue's place in it,
 * and the issue before and after in that same list. It stays in view
 * beside the issue on a wide screen and sits above it on a narrow one. */
function Context({
  snapshot,
  issueKey,
  goalId,
  children,
}: {
  snapshot: Snapshot;
  issueKey: string;
  goalId: string;
  /** The page's own parts, under the way back and the neighbours. */
  children?: ReactNode;
}) {
  const { name, href, entries } = listOf(
    snapshot,
    issueKey,
    goalId,
    recall().from,
  );
  const at = entries.findIndex((entry) => entry.issueKey === issueKey);
  const link = (entry: Entry | undefined, rel: "prev" | "next") => (
    <PagerLink
      rel={rel}
      href={entry && paths.issue(entry.issueKey)}
      label={rel === "prev" ? "Previous issue" : "Next issue"}
      name={entry && `${entry.issueKey}: ${entry.title ?? ""}`}
    >
      {entry && (
        <>
          <span className="issue-key">{entry.issueKey}</span> {entry.title}
        </>
      )}
    </PagerLink>
  );
  return (
    <div className="context">
      <nav className="pager" aria-label={`Issues in ${name}`}>
        <p className="context-back">
          {/* The list opens at this issue's row (factory-page.tsx). */}
          <a href={href} data-return={issueKey}>
            <Arrow to="left" />
            {name}
          </a>
          {at >= 0 && (
            <span className="context-place">
              {at + 1} of {entries.length}
            </span>
          )}
        </p>
        {at >= 0 && (
          <div className="context-moves">
            {link(entries[at - 1], "prev")}
            {link(entries[at + 1], "next")}
          </div>
        )}
      </nav>
      {children}
    </div>
  );
}

/** A brief longer than this many lines opens on request, so the history
 * under it is one screen away. */
const briefLines = 28;
function Brief({ issue }: { issue: Issue }) {
  const { sheet, idOf } = useFrame();
  const long = issue.description.split("\n").length > briefLines;
  const [open, setOpen] = useExpanded(`brief-${issue.key}`);
  const heading = idOf("brief-heading");
  const text = idOf("brief-text");
  return (
    <section className="record-text" aria-labelledby={heading}>
      <Heading level={sheet ? 3 : 2} id={heading}>
        Brief
      </Heading>
      <div
        className="brief"
        id={text}
        data-folded={(long && !open) || undefined}
      >
        <Prose text={issue.description} headingLevel={sheet ? 4 : 3} />
      </div>
      {long && (
        <div className="records-more">
          <Button
            label={open ? "Show less of the brief" : "Show the whole brief"}
            size="sm"
            variant="secondary"
            aria-expanded={open}
            aria-controls={text}
            onClick={() => {
              // Closing a long brief from its end would leave the reader in
              // the history. Go to the start of the brief.
              const start = document.getElementById(heading);
              if (open && start && start.getBoundingClientRect().top < 0)
                start.scrollIntoView();
              setOpen(!open);
            }}
          />
        </div>
      )}
    </section>
  );
}

/** The way of the issue through its states, with the time in each one. The
 * step that took the most time stands out. */
function Route({ issue }: { issue: Issue }) {
  const steps = routeOf(issue);
  if (!steps.length) return null;
  const times = steps.map(({ from, to }) =>
    from && to ? Date.parse(to) - Date.parse(from) : -1,
  );
  const longest = Math.max(...times);
  const some = times.filter((time) => time >= 0).length > 1;
  const over = issue.state === "Shipped" || issue.state === "Stopped";
  return (
    <ol className="way" aria-label="Time in each state">
      {steps.map(({ name, from, to }, index) => {
        const last = index === steps.length - 1;
        return (
          <li
            key={name + index}
            data-long={(some && times[index] === longest) || undefined}
            data-open={(last && !over) || undefined}
          >
            <span className="way-name">{name}</span>{" "}
            <span className="way-time">
              {from &&
                (to
                  ? spanText(from, to)
                  : `${last ? (over ? "" : "since ") : "from "}${formatDate(from)}`)}
            </span>
          </li>
        );
      })}
    </ol>
  );
}

/** What there is to read of an issue under its title, on its page and in the
 * sheet: its way, where it stands, its pull requests, its brief and its
 * history. A part with nothing in it has no heading. */
export function IssueContent({
  issue,
  snapshot,
  current,
  jumped,
}: {
  issue: Issue;
  snapshot: Snapshot;
  /** The fragment of the address, which can name a review round. */
  current?: string;
  /** The part that the panel beside the page went to last. */
  jumped?: string;
}) {
  const { recall, sheet, idOf } = useFrame();
  const now = standing(issue);
  const prs = pullRequests(issue);
  const order = sessionOrder(issue);
  const gaps = missingRounds(issue);
  const selected = recall().select;
  const heading = idOf("timeline-heading");
  return (
    <>
      <div className="record-facts">
        <Route issue={issue} />
        {/* What the dates do not say: the last review, or why work stopped. */}
        {now && (
          <p className="standing">
            {now.text}
            {now.count && ` ${now.count.replace(/[.!?]+$/, "")}.`}
            {now.review?.findings && (
              <>
                {" "}
                <a href={`#${reviewId(now.review)}`}>Read the findings</a>
              </>
            )}
          </p>
        )}
        {/* The code that shipped lives on GitHub. Each pull request is one
         * row that opens it. */}
        {prs.length > 0 && (
          <LinkRows label="Pull requests">
            {prs.map(({ number, title, facts }) => (
              <LinkRow
                key={number}
                href={paths.pr(number)}
                icon={PullRequestGlyph}
                // The title is agent-written text: React sets it as text.
                label={
                  title ? `#${number} ${title}` : `Pull request #${number}`
                }
                description={<span className="pull-facts">{facts}</span>}
              />
            ))}
          </LinkRows>
        )}
      </div>
      <div className="record-body">
        {issue.description.trim() && <Brief issue={issue} />}
        {!issue.timeline.length && <p>No events published yet.</p>}
        <section aria-labelledby={heading} hidden={!issue.timeline.length}>
          <Heading level={sheet ? 3 : 2} id={heading}>
            History
          </Heading>
          {gaps.map((note) => (
            <p className="timeline-note commentary" key={note}>
              {note}
            </p>
          ))}
          <ol className="issue-timeline">
            {/* Rows keep their identity when a refresh adds an earlier
             * event: a session row by its session and first turn, an event
             * by its kind, time, PR and text. */}
            {timelineRows(issue.timeline).map((row, index) =>
              row.kind === "event" ? (
                <li
                  key={`${row.event.kind}-${row.event.at}-${"prNumber" in row.event ? row.event.prNumber : ""}-${"round" in row.event ? row.event.round : ""}-${row.event.text}`}
                  data-kind={row.event.kind}
                  id={idOf(rowId(row, index))}
                  tabIndex={-1}
                >
                  <time dateTime={row.event.at}>
                    {formatInstant(row.event.at)}
                  </time>
                  {row.event.kind === "review" && row.event.findings ? (
                    <ReviewFold
                      event={row.event}
                      findings={row.event.findings}
                      named={
                        current === reviewId(row.event) ||
                        jumped === reviewId(row.event)
                      }
                    />
                  ) : (
                    <div className="event">
                      <div className="event-heading">
                        <EventDetail event={row.event} />
                      </div>
                      {!defaultTexts.has(row.event.text) && (
                        <p>{row.event.text}</p>
                      )}
                    </div>
                  )}
                </li>
              ) : (
                <li
                  key={`session-${row.sessionId}-${row.events[0]!.turn}`}
                  data-kind="session"
                  id={idOf(rowId(row, index))}
                  data-select={`session-${row.sessionId}`}
                  data-current={
                    selected === `session-${row.sessionId}` || undefined
                  }
                  tabIndex={-1}
                >
                  <time dateTime={row.events[0]!.at}>
                    {formatInstant(row.events[0]!.at)}
                  </time>
                  <SessionFold
                    sessionId={row.sessionId}
                    name={`Session ${order.indexOf(row.sessionId) + 1}`}
                    events={row.events}
                    snapshot={snapshot}
                  />
                </li>
              ),
            )}
          </ol>
        </section>
      </div>
    </>
  );
}

export function IssuePage({
  issue,
  snapshot,
  current,
}: {
  issue: Issue;
  snapshot: Snapshot;
  /** The fragment of the address, which can name a review round. */
  current?: string;
}) {
  const sentence = issueSentence(issue);
  const order = sessionOrder(issue);
  // The panel beside the page lists each part and each event, so a reader
  // sees the whole course of the issue and jumps to any point of it.
  const outline: OutlineItem[] = [
    ...(issue.description.trim()
      ? [{ id: "brief-heading", label: "Brief", level: 1 }]
      : []),
    ...(issue.timeline.length
      ? [{ id: "timeline-heading", label: "History", level: 1 }]
      : []),
    ...timelineRows(issue.timeline).map((row, index) => ({
      id: rowId(row, index),
      label:
        row.kind === "session"
          ? `Session ${order.indexOf(row.sessionId) + 1}`
          : eventName(row.event),
      level: 2,
    })),
  ];
  // A jump from the panel to a review round opens that round.
  const [jumped, setJumped] = useState<string>();
  return (
    <div className="record-page">
      <Trail snapshot={snapshot} goalId={issue.goalId} current={issue.key} />
      <Context snapshot={snapshot} issueKey={issue.key} goalId={issue.goalId}>
        <Outline
          className="context-outline"
          label="On this page"
          density="compact"
          items={outline}
          offset={72}
          onNavigateStart={(id) => {
            setJumped(id);
            // Outline makes a history entry for the jump, with no state.
            // The entry keeps this page's memory: the list the reader came
            // from and the open folds.
            const memory = recall();
            queueMicrotask(() => remember(memory));
          }}
        />
      </Context>
      <header className="factory-lead record-lead">
        <Heading level={1}>{issue.title}</Heading>
        <p className="facts">
          <Status state={issue.state} />
          {sentence && (
            <>
              {" "}
              <span>{sentence}</span>
            </>
          )}
        </p>
      </header>
      <IssueContent
        issue={issue}
        snapshot={snapshot}
        current={current}
        jumped={jumped}
      />
    </div>
  );
}

/** An issue before its data, with its key or the word of its kind. */
export const IssuePending = ({
  title,
  children,
}: {
  title: string;
  children?: ReactNode;
}) => (
  <div className="record-page">
    <Trail current={title} />
    {/* The room of the way back and of the issues before and after. */}
    <div className="context">
      <div className="context-room" data-waits={children ? "" : undefined} />
    </div>
    <header className="factory-lead record-lead">
      <Heading level={1}>{title}</Heading>
    </header>
    {children}
  </div>
);

/** An issue the snapshot publishes whose record did not load. The page
 * keeps what the index knows of it, says once what happened and offers
 * another read. The way back to the list stays. */
export function IssueUnread({
  entry,
  snapshot,
}: {
  entry: Entry;
  snapshot: Snapshot;
}) {
  return (
    <div className="record-page">
      <Trail
        snapshot={snapshot}
        goalId={entry.goalId || undefined}
        current={entry.issueKey}
      />
      <Context
        snapshot={snapshot}
        issueKey={entry.issueKey}
        goalId={entry.goalId}
      />
      <header className="factory-lead record-lead">
        <Heading level={1}>{entry.title ?? entry.issueKey}</Heading>
        {entry.state && (
          <p className="facts">
            <Status state={entry.state} />
          </p>
        )}
      </header>
      <IssueNotice issueKey={entry.issueKey} />
    </div>
  );
}
export function IssueNotice({ issueKey }: { issueKey: string }) {
  return (
    <LoadNotice>
      The details of {issueKey} did not load. The snapshot publishes this issue;
      the host did not answer for its record.
    </LoadNotice>
  );
}

/** An address the snapshot has no record for. */
export function NoRecord({ path, what }: { path: string; what: string }) {
  const from = recall().from;
  const query = queryOfAddress(from);
  return (
    <>
      <Trail />
      <EmptyState
        headingLevel={1}
        title={`No published ${what}`}
        description={`The published snapshot has no ${what} at ${path}. It may be private, or the address may be wrong.`}
        actions={
          from && query ? (
            <Button label={`Back to ${queryName(query)}`} href={from} />
          ) : (
            <Button label="Browse the work" href={paths.work} />
          )
        }
      />
    </>
  );
}
