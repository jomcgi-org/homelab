import { useLayoutEffect, useMemo, useRef, type ReactNode } from "react";
import { BreadcrumbItem, Breadcrumbs } from "@astryxdesign/core/Breadcrumbs";
import { Kbd } from "@astryxdesign/core/Kbd";
import { Button } from "@astryxdesign/core/Button";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { Heading } from "@astryxdesign/core/Heading";
import { Link } from "@astryxdesign/core/Link";
import {
  HoverCard as AstryxHoverCard,
  type HoverCardProps,
} from "@astryxdesign/core/HoverCard";
import { ProgressBar } from "@astryxdesign/core/ProgressBar";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import type {
  Goal,
  Issue,
  IssueSummary,
  Session,
  Stat,
  State,
  Story,
  TimelineEvent,
  Turn,
} from "../../../../factory-storyboard/schema/types";
import { states } from "../../../../factory-storyboard/schema/types";
import type { Snapshot } from "./data";
import {
  axisLabel,
  elapsed,
  fillStats,
  formatClock,
  formatDay,
  formatInstant,
  formatShort,
  firstPassSentence,
  mergeSentence,
  roundsSentence,
  shippedSentence,
  weekSentence,
  weeksAfter,
  paths,
  projectName,
  sessionLabel,
  tallyCounts,
  tallyHours,
} from "./data";
import { DashboardChart } from "../DashboardChart";
import { BurnUp } from "./Charts";
import { useExpanded } from "./memory";
import { Prose, ProseLinksProvider } from "../components/Prose";
import { LinkRow, LinkRows, PullRequestGlyph } from "../components/LinkRow";
import { excerpt, factoryLinks, type IssueLink } from "./links";

/* The installed HoverCard types mark its optional surface props as required
 * (a gap in Astryx 0.7.17). This is the component with the documented props. */
const HoverCard = AstryxHoverCard as unknown as (
  props: Omit<HoverCardProps, "className" | "style"> & { className?: string },
) => ReactNode;

/** A long list shows this many rows; the rest open on request. */
const listLimit = 12;
/** A weekly chart keeps one empty slot for the week to come, and at least
 * four columns, so a short series does not leave half the plot empty. */
const weekSlots = (points: readonly unknown[]) =>
  Math.max(points.length + 1, 4);
/** A session with more turns than this shows numbers, not a line for each. */
const excerptLimit = 6;

export const withheldMessage =
  "This turn was withheld because it matched the secret scan.";
/** The story's opening line when the snapshot carries no narrative. */
const standfirst =
  "A software factory: coding agents take each issue from its brief, through review, to a merged pull request.";

export function NotAvailable({ label }: { label: string }) {
  return (
    <p className="unavailable" role="status">
      {label} not available.
    </p>
  );
}
const lookup = <T,>(records: Record<string, T>, id: string): T | undefined =>
  Object.hasOwn(records, id) ? records[id] : undefined;
function Status({ state }: { state: State }) {
  return (
    <span className="state" data-state={state}>
      {state}
    </span>
  );
}
/** Drawn marks, so they follow the text colour in both schemes. */
function Arrow({ to }: { to: "right" | "left" | "out" }) {
  return (
    <svg className="arrow" viewBox="0 0 16 16" aria-hidden="true">
      <path
        d={
          to === "out"
            ? "M6 3.5h6.5V10M12.5 3.5 4 12"
            : to === "right"
              ? "M2.5 8h11M9 3.5 13.5 8 9 12.5"
              : "M13.5 8h-11M7 3.5 2.5 8 7 12.5"
        }
      />
    </svg>
  );
}
function Narrative({
  paragraphs,
  stats,
}: {
  paragraphs: string[];
  stats: Record<string, Stat>;
}) {
  if (!paragraphs.length) return null;
  return (
    <div className="narrative">
      {paragraphs.map((text, index) => (
        <p key={index}>{fillStats(text, stats)}</p>
      ))}
    </div>
  );
}
/** The way back up: Factory, then the goal, then the issue. */
function Trail({
  snapshot,
  goalId,
  issueKey,
  current,
}: {
  snapshot?: Snapshot;
  goalId?: string;
  issueKey?: string;
  /** This page's own name, as the last item. */
  current?: string;
}) {
  return (
    <div className="trail">
      <Breadcrumbs variant="supporting">
        {/* The trail lists the pages above this one, then this page. Without
         * isCurrent set to false, Astryx marks a page above as current. */}
        <BreadcrumbItem href="/factory" isCurrent={false}>
          Factory
        </BreadcrumbItem>
        {goalId && (
          <BreadcrumbItem href={paths.goal(goalId)} isCurrent={false}>
            {projectName(
              goalId,
              snapshot && lookup(snapshot.goals, goalId)?.title,
            )}
          </BreadcrumbItem>
        )}
        {issueKey && (
          <BreadcrumbItem href={paths.issue(issueKey)} isCurrent={false}>
            {issueKey}
          </BreadcrumbItem>
        )}
        {current && <BreadcrumbItem>{current}</BreadcrumbItem>}
      </Breadcrumbs>
    </div>
  );
}
function SectionHead({
  id,
  title,
  count,
}: {
  id: string;
  title: string;
  count?: number;
}) {
  return (
    <div className="section-head">
      <Heading level={2} id={id}>
        {title}
      </Heading>
      {count !== undefined && <p className="count">{count}</p>}
    </div>
  );
}
function IssueRows({
  issues,
  snapshot,
  showGoal,
  showState,
  detail,
}: {
  issues: IssueSummary[];
  snapshot?: Snapshot;
  showGoal: boolean;
  showState: (state: State) => boolean;
  detail?: (issue: IssueSummary) => ReactNode;
}) {
  return (
    <>
      {issues.map((issue) => {
        const extra = detail?.(issue);
        const state = showState(issue.state);
        return (
          <li key={issue.issueKey}>
            <a
              className="record"
              href={paths.issue(issue.issueKey)}
              aria-label={`${issue.issueKey}: ${issue.title}`}
            >
              <span className="key">{issue.issueKey}</span>{" "}
              <span className="record-title">{issue.title}</span>
            </a>
            {(state || extra) && (
              <span className="record-meta">
                {state && <Status state={issue.state} />}
                {extra}
              </span>
            )}
            {showGoal && (
              <a className="record-parent" href={paths.goal(issue.goalId)}>
                Project:{" "}
                {projectName(
                  issue.goalId,
                  snapshot && lookup(snapshot.goals, issue.goalId)?.title,
                )}
              </a>
            )}
            {snapshot && !lookup(snapshot.issues, issue.issueKey) && (
              <NotAvailable label={`Issue ${issue.issueKey}`} />
            )}
          </li>
        );
      })}
    </>
  );
}
/** One list. A long one shows its first rows and opens in place, and the
 * same control closes it. The choice stays with the history entry. */
function IssueList({
  id,
  issues,
  snapshot,
  showGoal = true,
  showState = () => true,
  detail,
}: {
  id: string;
  issues: IssueSummary[];
  snapshot?: Snapshot;
  showGoal?: boolean;
  showState?: (state: State) => boolean;
  detail?: (issue: IssueSummary) => ReactNode;
}) {
  const [open, setOpen] = useExpanded(id);
  if (!issues.length) return <p>No issues here yet.</p>;
  const long = issues.length > listLimit;
  return (
    <>
      <ul className="records" id={id}>
        <IssueRows
          issues={open ? issues : issues.slice(0, listLimit)}
          snapshot={snapshot}
          showGoal={showGoal}
          showState={showState}
          detail={detail}
        />
      </ul>
      {long && (
        <div className="records-more">
          <Button
            label={open ? "Show fewer" : `Show all ${issues.length}`}
            size="sm"
            aria-expanded={open}
            aria-controls={id}
            onClick={() => {
              // Closing a list below the fold would leave the reader in
              // the middle of other content. Go to the start of the list.
              const list = document.getElementById(id);
              if (open && list && list.getBoundingClientRect().top < 0)
                list.scrollIntoView();
              setOpen(!open);
            }}
          />
          {!open && (
            <p>
              {listLimit} of {issues.length} shown
            </p>
          )}
        </div>
      )}
    </>
  );
}
/** Work that is moving comes before work that waits, so a reader sees what
 * the factory is doing now. The sort is stable: each group keeps its order. */
const stateRank: Partial<Record<State, number>> = {
  Working: 0,
  "In merge queue": 1,
};
export const activeFirst = (issues: IssueSummary[]): IssueSummary[] =>
  [...issues].sort(
    (a, b) => (stateRank[a.state] ?? 2) - (stateRank[b.state] ?? 2),
  );
const natural = new Intl.Collator("en", { numeric: true });
const stateId = (state: State) =>
  `state-${state.toLowerCase().replaceAll(" ", "-")}`;
/** The floor fills top to bottom, then left to right, as a calendar does,
 * so time runs the way a reader reads and the newest work is on the right.
 * The row count is the fewest rows that keep every column on screen. */
function useColumnRows(count: number) {
  const grid = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = grid.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const fit = () => {
      const square = element.querySelector<HTMLElement>("a[data-key]");
      if (!square?.offsetWidth) return;
      const gap = parseFloat(getComputedStyle(element).columnGap) || 0;
      const columns = Math.max(
        1,
        Math.floor((element.clientWidth + gap) / (square.offsetWidth + gap)),
      );
      // A custom property, set through the CSSOM: the site policy allows it.
      element.style.setProperty(
        "--floor-rows",
        String(Math.max(1, Math.ceil(count / columns))),
      );
    };
    fit();
    // Watch the width the grid gets, not the grid: setting rows changes the
    // grid's height, which would otherwise call this again.
    const observer = new ResizeObserver(fit);
    observer.observe(element.parentElement ?? element);
    return () => observer.disconnect();
  }, [count]);
  return grid;
}
/** The floor: one square for each issue, in key order, marked by state.
 * The squares are a pointer shortcut, outside the tab order. A line under
 * the grid names the square under the pointer. Each count in the key is a
 * link to the list of that state, so the keyboard reaches every issue. */
function Floor({
  issues,
  stateHref,
}: {
  issues: [string, Issue | null | undefined][];
  stateHref?: (state: State) => string;
}) {
  const sorted = useMemo(
    () => [...issues].sort(([a], [b]) => natural.compare(a, b)),
    [issues],
  );
  const grid = useColumnRows(sorted.length);
  if (!sorted.length) return null;
  const counts = states
    .map((state) => ({
      state,
      count: sorted.filter(([, issue]) => issue?.state === state).length,
    }))
    .filter(({ count }) => count > 0);
  return (
    <div className="floor">
      <div className="floor-grid" aria-hidden="true" ref={grid}>
        {sorted.map(([key, issue]) => (
          // A card beside the square names its issue under a pointer. A
          // press on a touch screen opens the issue, as the square is a link.
          <HoverCard
            key={key}
            label={key}
            delay={80}
            hideDelay={60}
            focusTrigger="never"
            hasHoverIndication={false}
            content={
              <div className="floor-card">
                <span className="key">{key}</span>
                <span className="floor-card-title">
                  {issue?.title ?? "No record"}
                </span>
                {issue && <Status state={issue.state} />}
              </div>
            }
          >
            <a
              href={paths.issue(key)}
              tabIndex={-1}
              data-key={key}
              data-state={issue?.state}
            />
          </HoverCard>
        ))}
      </div>
      <p className="floor-readout">
        One square for each issue, oldest first, newest on the right.
      </p>
      <ul className="floor-key">
        {counts.map(({ state, count }) => (
          <li key={state} data-state={state}>
            {stateHref ? (
              <a href={stateHref(state)}>
                <strong>{count}</strong> {state}
              </a>
            ) : (
              <span>
                <strong>{count}</strong> {state}
              </span>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}
function Progress({
  title,
  shipped,
  total,
}: {
  title: string;
  shipped: number;
  total: number;
}) {
  if (total <= 0) return <p>No issues yet.</p>;
  return (
    <div className="progress">
      <ProgressBar
        label={`${title}: ${shipped} shipped of ${total} issues`}
        isLabelHidden
        value={shipped}
        max={total}
      />
      <p className="progress-label">
        <strong>{Math.round((shipped / total) * 100)}%</strong> {shipped}{" "}
        shipped of {total} issues
      </p>
    </div>
  );
}
/** A goal's progress, counted from its issues' states like the floor is.
 * The goal summary counts merges, and an issue can stop after a merge. */
function progressOf(
  snapshot: Snapshot,
  goalId: string,
  summary: { shipped: number; total: number },
) {
  const keys = lookup(snapshot.goals, goalId)?.issueKeys;
  if (!keys?.length) return summary;
  const issues = keys.map((key) => lookup(snapshot.issues, key));
  if (issues.some((issue) => !issue)) return summary;
  return {
    shipped: issues.filter((issue) => issue?.state === "Shipped").length,
    total: keys.length,
  };
}
const lastOf = <K extends TimelineEvent["kind"]>(issue: Issue, kind: K) =>
  issue.timeline.filter((event) => event.kind === kind).at(-1);

export function StoryPage({
  story,
  snapshot,
}: {
  story: Story;
  snapshot: Snapshot;
}) {
  const mergeHours = story.charts.issueToMergeHours.map(({ value }) => value);
  const reviewRounds = story.charts.reviewRounds.map(({ value }) => value);
  const manyGoals = story.goals.length > 1;
  // Count the same issues the floor draws, so the two always agree.
  const floor = useMemo(() => Object.entries(snapshot.issues), [snapshot]);
  const statement = shippedSentence(
    floor.filter(([, issue]) => issue?.state === "Shipped").length,
    floor.length,
  );
  const onlyGoal = story.goals.length === 1 ? story.goals[0] : undefined;
  return (
    <>
      {/* The count is the page's title. The publisher's headline names the
       * page only when there are no issues to count. */}
      <header className="lead story-lead" data-title="">
        <Heading level={1}>
          {statement ?? fillStats(story.headline, story.stats)}
        </Heading>
        <div className="narrative">
          {story.narrative.map((text, index) => (
            <p key={index}>{fillStats(text, story.stats)}</p>
          ))}
          {/* The time of the data ends the opening text, once. */}
          <p>
            {!story.narrative.length && `${standfirst} `}
            Updated{" "}
            <time dateTime={snapshot.manifest.generatedAt}>
              {formatInstant(snapshot.manifest.generatedAt)}
            </time>
            .
          </p>
        </div>
        <Floor
          issues={floor}
          stateHref={
            onlyGoal &&
            ((state) => `${paths.goal(onlyGoal.goalId)}#${stateId(state)}`)
          }
        />
      </header>
      <section aria-labelledby="goals-heading">
        <SectionHead
          id="goals-heading"
          title={manyGoals ? "Projects" : "The project"}
          count={manyGoals ? story.goals.length : undefined}
        />
        {!story.goals.length && <p>No projects published yet.</p>}
        <div className="chapters">
          {story.goals.map((goal) => (
            <article className="chapter" key={goal.goalId}>
              <div className="section-band">
                <h3>
                  <Link
                    href={paths.goal(goal.goalId)}
                    type="inherit"
                    weight="semibold"
                    color="inherit"
                  >
                    {projectName(goal.goalId, goal.title)}
                  </Link>
                </h3>
                <Status state={goal.state} />
              </div>
              <Narrative paragraphs={goal.chapter} stats={story.stats} />
              <Progress
                title={projectName(goal.goalId, goal.title)}
                {...progressOf(snapshot, goal.goalId, goal)}
              />
              <Arrow to="right" />
              {!lookup(snapshot.goals, goal.goalId) && (
                <NotAvailable label={`Project ${goal.goalId}`} />
              )}
            </article>
          ))}
        </div>
      </section>
      <section aria-labelledby="numbers-heading">
        <SectionHead id="numbers-heading" title="The numbers" />
        <div className="measures">
          {/* Where scope and delivery stand: the one project's line over
           * time, above the weekly measures. */}
          {onlyGoal && (
            <BurnUp
              points={lookup(snapshot.goals, onlyGoal.goalId)?.burnUp ?? []}
            />
          )}
          <DashboardChart
            formatValue={formatShort}
            formatLabel={axisLabel}
            title="Merged per week"
            headline={weekSentence(story.charts.shippedPerWeek)}
            unit="issues"
            category="Week"
            points={story.charts.shippedPerWeek}
            slots={weekSlots(story.charts.shippedPerWeek)}
            slotLabels={weeksAfter(
              story.charts.shippedPerWeek,
              weekSlots(story.charts.shippedPerWeek) -
                story.charts.shippedPerWeek.length,
            )}
          />
          <DashboardChart
            formatValue={formatShort}
            title="Issue-to-merge time"
            headline={mergeSentence(mergeHours)}
            note={countNote(mergeHours.length, "issue")}
            unit="issues"
            category="Time from issue to merge"
            points={tallyHours(mergeHours)}
          />
          <DashboardChart
            formatValue={formatShort}
            title="Review rounds per PR"
            headline={roundsSentence(reviewRounds)}
            note={countNote(reviewRounds.length, "PR")}
            unit="PRs"
            category="Review rounds"
            points={tallyCounts(reviewRounds)}
          />
          <DashboardChart
            formatValue={(value) => `${formatShort(value)}%`}
            formatLabel={axisLabel}
            title="First-pass review rate"
            headline={firstPassSentence(story.charts.firstPassReviewRate)}
            unit="%"
            category="Week"
            points={story.charts.firstPassReviewRate}
            slots={weekSlots(story.charts.firstPassReviewRate)}
            slotLabels={weeksAfter(
              story.charts.firstPassReviewRate,
              weekSlots(story.charts.firstPassReviewRate) -
                story.charts.firstPassReviewRate.length,
            )}
          />
        </div>
      </section>
      <section aria-labelledby="working-heading">
        <SectionHead
          id="working-heading"
          title="Work in progress"
          count={story.workInProgress.length}
        />
        <IssueList
          id="work-in-progress"
          issues={activeFirst(story.workInProgress)}
          snapshot={snapshot}
          showGoal={manyGoals}
        />
      </section>
      <section aria-labelledby="merged-heading">
        <SectionHead
          id="merged-heading"
          title="Recently merged"
          count={story.recentlyShipped.length}
        />
        <IssueList
          id="recently-merged"
          issues={story.recentlyShipped}
          snapshot={snapshot}
          showGoal={manyGoals}
          // Each row here has a merge. Name only a state that differs.
          showState={(state) => state !== "Shipped"}
          detail={({ issueKey }) => {
            const issue = lookup(snapshot.issues, issueKey);
            const merged = issue && lastOf(issue, "merged")?.at;
            return (
              merged && (
                <time dateTime={merged}>{axisLabel(merged.slice(0, 10))}</time>
              )
            );
          }}
        />
      </section>
    </>
  );
}
const countNote = (count: number, noun: string) =>
  count ? `${count} ${noun}${count === 1 ? "" : "s"} measured` : undefined;

export function GoalPage({
  goal,
  snapshot,
  current,
}: {
  goal: Goal;
  snapshot: Snapshot;
  current?: string;
}) {
  // The lists read in the order the floor draws: oldest first.
  const issues = [...goal.issueKeys].sort(natural.compare).map((key) => ({
    key,
    issue: lookup(snapshot.issues, key),
  }));
  const groups = states
    .map((state) => ({
      state,
      members: issues.flatMap(({ issue }) =>
        issue?.state === state
          ? [
              {
                issueKey: issue.key,
                goalId: issue.goalId,
                title: issue.title,
                state: issue.state,
              },
            ]
          : [],
      ),
    }))
    .filter(({ members }) => members.length > 0);
  const floor = useMemo(
    () =>
      goal.issueKeys.map(
        (key) =>
          [key, lookup(snapshot.issues, key)] as [
            string,
            Issue | null | undefined,
          ],
      ),
    [goal, snapshot],
  );
  return (
    <>
      <Trail current={projectName(goal.id, goal.title)} />
      <header className="lead">
        <Heading level={1}>{projectName(goal.id, goal.title)}</Heading>
        <p className="facts">
          <Status state={goal.state} />
        </p>
        {issues.length > 0 && (
          <Progress
            title={projectName(goal.id, goal.title)}
            shipped={
              issues.filter(({ issue }) => issue?.state === "Shipped").length
            }
            total={issues.length}
          />
        )}
        <Narrative
          paragraphs={goal.chapter}
          stats={snapshot.story?.stats ?? {}}
        />
        {!snapshot.story && <NotAvailable label="Story statistics" />}
      </header>
      <div className="measures">
        <BurnUp points={goal.burnUp} />
      </div>
      <section aria-labelledby="issues-heading">
        <SectionHead
          id="issues-heading"
          title="Issues by state"
          count={issues.length}
        />
        {!issues.length && <p>No issues yet.</p>}
        <Floor issues={floor} stateHref={(state) => `#${stateId(state)}`} />
        {groups.map(({ state, members }) => (
          <section
            className="state-group"
            key={state}
            id={stateId(state)}
            tabIndex={-1}
            data-current={current === stateId(state) || undefined}
          >
            <div className="section-band">
              <Heading level={3}>{state}</Heading>
              <p className="count">{members.length}</p>
            </div>
            <IssueList
              id={`${stateId(state)}-issues`}
              issues={members}
              showGoal={false}
              showState={() => false}
            />
          </section>
        ))}
        {issues
          .filter(({ issue }) => !issue)
          .map(({ key }) => (
            <div key={key}>
              <Link
                href={paths.issue(key)}
                type="inherit"
                color="inherit"
                hasUnderline
              >
                {key}
              </Link>
              <NotAvailable label={`Issue ${key}`} />
            </div>
          ))}
      </section>
    </>
  );
}

type SessionEvent = Extract<TimelineEvent, { kind: "session" }>;
type ReviewEvent = Extract<TimelineEvent, { kind: "review" }>;
type TimelineRow =
  | { kind: "event"; event: Exclude<TimelineEvent, SessionEvent> }
  | { kind: "session"; sessionId: string; events: SessionEvent[] };
/** Consecutive turns of one session read as one row. */
function timelineRows(timeline: TimelineEvent[]): TimelineRow[] {
  const rows: TimelineRow[] = [];
  for (const event of [...timeline].sort(
    (a, b) => Date.parse(a.at) - Date.parse(b.at),
  )) {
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
  "Pull request merged",
  "Session turn",
  "Changes requested",
  "Review approved",
]);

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
/** A session in the issue's history, folded to one line: its name, how many
 * turns, and how it starts. Open, it holds every turn, so the reader follows
 * the whole issue in one column. The fold stays open on Back and Forward. */
function SessionFold({
  sessionId,
  events,
  snapshot,
}: {
  sessionId: string;
  events: SessionEvent[];
  snapshot: Snapshot;
}) {
  const session = lookup(snapshot.sessions, sessionId);
  // A review can fall between turns of one session, which splits it into
  // two rows. Each row holds only its own turns and opens on its own.
  const numbers = new Set(events.map(({ turn }) => turn));
  const [open, setOpen] = useExpanded(
    `session-${sessionId}-${events[0]?.turn ?? 0}`,
  );
  const name = `Session ${sessionLabel(sessionId)}`;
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
                level={3}
                anchored={false}
                showTime={turn.at !== turns[index - 1]?.at}
              />
            ))}
            {!session && <NotAvailable label={name} />}
            <p className="fold-link">
              <Link
                href={paths.session(sessionId)}
                type="inherit"
                color="inherit"
                hasUnderline
              >
                Open {name} on its own page
              </Link>
            </p>
          </div>
        )}
      </Collapsible>
      {/* Folded, the session says how it starts, under its name. */}
      {!open && preview && <p className="fold-excerpt">{preview}</p>}
    </div>
  );
}
/** A review round with the reviewer's findings, folded to its outcome and
 * how the findings start. The findings are agent-written text: they render
 * as plain text, one paragraph for each block between blank lines, and
 * never as Markdown or HTML. The fold stays open on Back and Forward. */
function ReviewFold({
  event,
  findings,
}: {
  event: ReviewEvent;
  findings: string;
}) {
  const [open, setOpen] = useExpanded(`review-${event.prNumber}-${event.at}`);
  const paragraphs = findings
    .split(/\n[ \t]*\n/)
    .map((part) => part.replace(/^\n+|\s+$/g, ""))
    .filter(Boolean);
  const preview = excerpt(findings);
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
            {paragraphs.map((text, index) => (
              <p key={index}>{text}</p>
            ))}
            <p className="fold-link">
              <PullRequest
                number={event.prNumber}
                label={`Open PR #${event.prNumber} on GitHub`}
              />
            </p>
          </div>
        )}
      </Collapsible>
      {/* Folded, the review says how its findings start. */}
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
  for (const event of [...issue.timeline].sort(
    (a, b) => Date.parse(a.at) - Date.parse(b.at),
  )) {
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
  const parts: string[] = [];
  const opened = lastOf(issue, "opened")?.at;
  const merged = lastOf(issue, "merged")?.at;
  if (opened) parts.push(`Opened ${formatDay(opened)}`);
  if (merged) {
    const took = opened && elapsed(opened, merged);
    parts.push(took ? `merged ${took} later` : `merged ${formatDay(merged)}`);
  }
  const turns = issue.timeline.filter(
    (event): event is SessionEvent => event.kind === "session",
  );
  const sessions = new Set(turns.map(({ sessionId }) => sessionId)).size;
  if (sessions)
    parts.push(
      `${parts.length ? "in " : ""}${sessions === 1 ? "one session" : `${sessions} sessions`} of ${turns.length === 1 ? "one turn" : `${turns.length} turns`}`,
    );
  if (!parts.length) return "";
  const sentence = parts.join(", ");
  return `${sentence[0]!.toUpperCase()}${sentence.slice(1)}.`;
}
/** The issue before and the issue after, in the goal's key order. */
function Neighbours({ issue, snapshot }: { issue: Issue; snapshot: Snapshot }) {
  const keys = (lookup(snapshot.goals, issue.goalId)?.issueKeys ?? [])
    .filter((key) => lookup(snapshot.issues, key))
    .sort(natural.compare);
  const at = keys.indexOf(issue.key);
  if (at < 0) return null;
  const link = (key: string | undefined, rel: "prev" | "next") => {
    const other = key && lookup(snapshot.issues, key);
    if (!other) return <span />;
    return (
      <a
        href={paths.issue(other.key)}
        rel={rel}
        aria-label={`${rel === "prev" ? "Previous" : "Next"} issue, ${other.key}: ${other.title}`}
        // moves.ts: the arrow keys and a sideways swipe follow these links.
        aria-keyshortcuts={rel === "prev" ? "ArrowLeft" : "ArrowRight"}
      >
        <span className="pager-label">
          {/* Where there is a keyboard, its key stands in for the arrow
           * (page.css). */}
          {rel === "prev" && <Arrow to="left" />}
          {rel === "prev" && (
            <Kbd className="pager-key" keys="left" aria-hidden="true" />
          )}
          {rel === "prev" ? "Previous issue" : "Next issue"}
          {rel === "next" && (
            <Kbd className="pager-key" keys="right" aria-hidden="true" />
          )}
          {rel === "next" && <Arrow to="right" />}
        </span>
        <span className="pager-title">
          <span className="key">{other.key}</span> {other.title}
        </span>
      </a>
    );
  };
  return (
    <nav className="pager" aria-label="Issues in this project">
      {link(keys[at - 1], "prev")}
      {link(keys[at + 1], "next")}
    </nav>
  );
}
export function IssuePage({
  issue,
  snapshot,
}: {
  issue: Issue;
  snapshot: Snapshot;
}) {
  const sentence = issueSentence(issue);
  const prs = pullRequests(issue);
  return (
    <>
      <Trail snapshot={snapshot} goalId={issue.goalId} current={issue.key} />
      <header className="lead record-lead">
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
                description={facts}
              />
            ))}
          </LinkRows>
        )}
      </header>
      <div className="record-body">
        <section className="record-text" aria-labelledby="brief-heading">
          <Heading level={2} id="brief-heading">
            Brief
          </Heading>
          <Prose text={issue.description} />
        </section>
        <section aria-labelledby="timeline-heading">
          <Heading level={2} id="timeline-heading">
            History
          </Heading>
          {!issue.timeline.length && <p>No events published yet.</p>}
          <ol className="timeline">
            {/* Rows keep their identity when a refresh adds an earlier
             * event: a session row by its session and first turn, an event
             * by its kind, time, PR and text. */}
            {timelineRows(issue.timeline).map((row) =>
              row.kind === "event" ? (
                <li
                  key={`${row.event.kind}-${row.event.at}-${"prNumber" in row.event ? row.event.prNumber : ""}-${"round" in row.event ? row.event.round : ""}-${row.event.text}`}
                  data-kind={row.event.kind}
                >
                  <time dateTime={row.event.at}>
                    {formatInstant(row.event.at)}
                  </time>
                  {row.event.kind === "review" && row.event.findings ? (
                    <ReviewFold
                      event={row.event}
                      findings={row.event.findings}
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
                >
                  <time dateTime={row.events[0]!.at}>
                    {formatInstant(row.events[0]!.at)}
                  </time>
                  <SessionFold
                    sessionId={row.sessionId}
                    events={row.events}
                    snapshot={snapshot}
                  />
                </li>
              ),
            )}
          </ol>
        </section>
      </div>
      <Neighbours issue={issue} snapshot={snapshot} />
    </>
  );
}

export function TranscriptTurn({
  turn,
  showTime = true,
  current = false,
  level = 2,
  anchored = true,
}: {
  turn: Turn;
  /** False when the turn has the same time as the turn before it. */
  showTime?: boolean;
  /** The turn the address names. */
  current?: boolean;
  /** The heading level of the turn: 2 on its own page, deeper in a history. */
  level?: 2 | 3 | 4;
  /** False where several sessions share a page: turn numbers repeat. */
  anchored?: boolean;
}) {
  const Title = `h${level}` as const;
  // Headings inside a turn sit one level below the turn's own.
  const Sub = `h${level + 1}` as "h3" | "h4" | "h5";
  return (
    <article
      className="turn"
      id={anchored ? `turn-${turn.number}` : undefined}
      tabIndex={anchored ? -1 : undefined}
      data-role={turn.role}
      data-current={current || undefined}
    >
      <div className="turn-head">
        <Title>
          Turn {turn.number} <span>{turn.role}</span>
        </Title>
        {showTime && <time dateTime={turn.at}>{formatClock(turn.at)}</time>}
      </div>
      <div className="turn-body">
        {turn.withheld ? (
          <p className="withheld">{withheldMessage}</p>
        ) : (
          <>
            <Prose text={turn.text} headingLevel={(level + 1) as 3 | 4 | 5} />
            {turn.toolCalls.map((tool, index) => (
              <details className="tool" key={index}>
                <summary>Tool call: {tool.name}</summary>
                <Sub>Input</Sub>
                <pre>{tool.input}</pre>
                <Sub>Output</Sub>
                <pre>{tool.output}</pre>
              </details>
            ))}
            {turn.diff !== undefined && (
              <section
                className="diff"
                aria-label={`Diff for turn ${turn.number}`}
              >
                <Sub>Diff</Sub>
                <pre>
                  {turn.diff.split("\n").map((line, index) => (
                    <span
                      key={index}
                      className={
                        line.startsWith("+")
                          ? "addition"
                          : line.startsWith("-")
                            ? "deletion"
                            : undefined
                      }
                    >
                      {line}
                      {"\n"}
                    </span>
                  ))}
                </pre>
              </section>
            )}
          </>
        )}
      </div>
    </article>
  );
}
export function SessionPage({
  session,
  snapshot,
  current,
}: {
  session: Session;
  snapshot?: Snapshot;
  current?: string;
}) {
  const turns = session.turns;
  const tools = turns.some((turn) => !turn.withheld && turn.toolCalls.length);
  return (
    <>
      <Trail
        snapshot={snapshot}
        goalId={session.goalId}
        issueKey={session.issueKey}
        current={`Session ${sessionLabel(session.id)}`}
      />
      <header
        className="lead record-lead"
        data-title={`Transcript: ${session.title}`}
      >
        <Heading level={1}>{session.title}</Heading>
        <p className="facts">
          <Status state={session.state} />{" "}
          <span>
            {turns.length === 1 ? "One turn" : `${turns.length} turns`}
            {turns[0] && ` on ${formatDay(turns[0].at)}`}.
            {tools && " Tool calls open on request."}
          </span>
        </p>
      </header>
      {turns.length > excerptLimit && (
        <nav className="turn-index" aria-label="Turns">
          <ol className="turns">
            {turns.map(({ number }) => (
              <li key={number}>
                <a href={`#turn-${number}`}>
                  <VisuallyHidden>Turn </VisuallyHidden>
                  {number}
                </a>
              </li>
            ))}
          </ol>
        </nav>
      )}
      <div id="transcript" tabIndex={-1}>
        {turns.map((turn, index) => (
          <TranscriptTurn
            key={turn.number}
            turn={turn}
            showTime={turn.at !== turns[index - 1]?.at}
            current={current === `turn-${turn.number}`}
          />
        ))}
        {!turns.length && <p>No turns published yet.</p>}
      </div>
      <p id="transcript-end" tabIndex={-1}>
        <Link
          href={paths.issue(session.issueKey)}
          type="inherit"
          color="inherit"
          hasUnderline
        >
          <Arrow to="left" />
          Back to {session.issueKey}
        </Link>
      </p>
    </>
  );
}

export function Pages({
  snapshot,
  path,
  hash,
}: {
  snapshot: Snapshot;
  path: string;
  /** The fragment of the address, which names a turn or a state. */
  hash?: string;
}) {
  // An issue key in running text opens that issue when the snapshot has it.
  // The page's own key stays text.
  const links = useMemo(() => {
    const issueLink: IssueLink = (key) =>
      lookup(snapshot.issues, key) && paths.issue(key) !== path
        ? paths.issue(key)
        : undefined;
    return factoryLinks(issueLink);
  }, [snapshot, path]);
  return (
    <ProseLinksProvider value={links}>
      <Page snapshot={snapshot} path={path} hash={hash} />
    </ProseLinksProvider>
  );
}
function Page({
  snapshot,
  path,
  hash,
}: {
  snapshot: Snapshot;
  path: string;
  hash?: string;
}) {
  if (/^\/factory\/?$/.test(path))
    return snapshot.story ? (
      <StoryPage story={snapshot.story} snapshot={snapshot} />
    ) : (
      <>
        <Heading level={1}>Factory story</Heading>
        <NotAvailable label="Story" />
        <section aria-labelledby="goals-heading">
          <Heading level={2} id="goals-heading">
            Projects
          </Heading>
          {Object.entries(snapshot.goals).map(([id, goal]) => (
            <article className="chapter" key={id}>
              <h3>
                <Link
                  href={paths.goal(id)}
                  type="inherit"
                  color="inherit"
                  hasUnderline
                >
                  {projectName(id, goal?.title)}
                </Link>
              </h3>
              {goal ? (
                <Narrative paragraphs={goal.chapter} stats={{}} />
              ) : (
                <NotAvailable label={`Project ${id}`} />
              )}
            </article>
          ))}
        </section>
      </>
    );
  const match = /^\/factory\/(goals|issues|sessions)\/([^/]+)\/?$/.exec(path);
  let id = "";
  try {
    id = decodeURIComponent(match?.[2] ?? "");
  } catch {
    /* Invalid routes show the same unavailable state. */
  }
  if (match?.[1] === "goals") {
    const goal = lookup(snapshot.goals, id);
    if (goal)
      return <GoalPage goal={goal} snapshot={snapshot} current={hash} />;
  } else if (match?.[1] === "issues") {
    const issue = lookup(snapshot.issues, id);
    if (issue) return <IssuePage issue={issue} snapshot={snapshot} />;
  } else if (match?.[1] === "sessions") {
    const session = lookup(snapshot.sessions, id);
    if (session)
      return (
        <SessionPage session={session} snapshot={snapshot} current={hash} />
      );
  }
  return (
    <>
      <Trail />
      <EmptyState
        headingLevel={1}
        title="Record not available"
        description={`The published snapshot has no record at ${path}.`}
        actions={<Button label="Go to the Factory overview" href="/factory" />}
      />
    </>
  );
}
