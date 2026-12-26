import { useEffect, type ReactNode } from "react";
import {
  MetadataList,
  MetadataListItem,
} from "@astryxdesign/core/MetadataList";
import { Button } from "@astryxdesign/core/Button";
import { Heading } from "@astryxdesign/core/Heading";
import { Link } from "@astryxdesign/core/Link";
import type {
  Goal,
  Stat,
  State,
  Story,
} from "../../../../factory-storyboard/schema/types";
import { states } from "../../../../factory-storyboard/schema/types";
import { DashboardChart } from "../DashboardChart";
import { BurnUp } from "./Charts";
import {
  axisLabel,
  cacheSentence,
  coverage,
  duration,
  everyWeek,
  fillStats,
  firstPassSentence,
  formatCompact,
  formatDate,
  formatDay,
  formatInstant,
  formatShort,
  lookup,
  median,
  mergeSentence,
  modelSentence,
  paths,
  projectName,
  roundsSentence,
  shippedSentence,
  tallyCounts,
  tallyHours,
  tallyTokens,
  tokensSentence,
  weekOpen,
  weekSentence,
  weeksAfter,
  type Entry,
  type Snapshot,
  type Tally,
} from "./data";
import {
  Arrow,
  Floor,
  LoadNotice,
  NotAvailable,
  Progress,
  Rows,
  SectionHead,
  StateKey,
  Status,
  Trail,
  useActions,
} from "./parts";
import { stateInText, stateWord } from "./states";
import { results, tally, workHref } from "./work";

/** The columns of a weekly chart: a gap for a week without a measurement,
 * and one empty slot for the week to come. It has at least four columns, so a
 * short series does not leave half the plot empty. */
function weekly(series: readonly Tally[]) {
  const points = everyWeek(series);
  const slots = Math.max(points.length + 1, 4);
  return {
    points,
    slots,
    slotLabels: weeksAfter(points, slots - points.length),
  };
}
/** The overview shows this many rows of each list; the work browser has
 * the rest. */
const sample = 4;
/** The story's opening line when the snapshot carries no narrative. */
const standfirst =
  "A software factory: coding agents take each issue from its brief, through review, to a merged pull request.";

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
const plural = (count: number, noun: string) =>
  `${count} ${noun}${count === 1 ? "" : "s"}`;
/** The day an issue last moved, beside its row. */
const moved = (entry: Entry) => {
  const at = entry.mergedAt ?? entry.updatedAt;
  return at && <time dateTime={at}>{formatDate(at)}</time>;
};
/** One line when some issue records did not load. The counts beside it are
 * then of the records that did. */
export function UnreadNotice({ unread }: { unread: number }) {
  if (!unread) return null;
  return (
    <LoadNotice>
      {unread === 1
        ? "The details of one issue did not load, so the counts leave it out."
        : `The details of ${unread} issues did not load, so the counts leave them out.`}
    </LoadNotice>
  );
}

/** Three figures a reader can take in at once. Each names its own measure
 * and its own period. */
function Figures({ story, snapshot }: { story: Story; snapshot: Snapshot }) {
  const now = snapshot.manifest.generatedAt;
  const week = story.charts.shippedPerWeek.at(-1);
  const middle = median(story.charts.issueToMergeHours.map((p) => p.value));
  const active = snapshot.index.filter(
    ({ state }) => state && state !== "Shipped" && state !== "Stopped",
  ).length;
  const figures: [string, ReactNode][] = [];
  figures.push([plural(active, "issue"), "in progress now"]);
  if (week)
    figures.push([
      formatShort(week.value),
      weekOpen(week.label, now)
        ? "merged so far this week"
        : `merged in the week of ${axisLabel(week.label)}`,
    ]);
  if (middle !== undefined)
    figures.push([duration(middle), "median time from issue to merge"]);
  return (
    <dl className="figures">
      {figures.map(([value, label]) => (
        <div key={value}>
          <dt>{label}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}

export function StoryPage({
  story,
  snapshot,
}: {
  story: Story;
  snapshot: Snapshot;
}) {
  const manyGoals = story.goals.length > 1;
  // Every count on this page comes from the one index, so they agree.
  const { counts, unread, total } = tally(snapshot.index);
  const shipped = counts.get("Shipped") ?? 0;
  const statement = shippedSentence(shipped, total);
  const working = results(snapshot, {
    state: "Working",
    words: "",
    sort: "active",
  });
  const latest = results(snapshot, {
    state: "Shipped",
    words: "",
    sort: "active",
  });
  return (
    <>
      {/* The count is the page's title. The publisher's headline names the
       * page only when there are no issues to count. */}
      <header className="factory-lead story-lead" data-title="">
        <div className="story-words">
          <Heading level={1}>
            {statement ?? fillStats(story.headline, story.stats)}
          </Heading>
          <div className="narrative">
            {story.narrative.map((text, index) => (
              <p key={index} className={index ? undefined : "commentary"}>
                {fillStats(text, story.stats)}
              </p>
            ))}
            {!story.narrative.length && (
              <p className="commentary">{standfirst}</p>
            )}
          </div>
          <p className="story-actions">
            <Button
              label="Explore work"
              variant="primary"
              size="lg"
              href={paths.work}
              endContent={<Arrow to="right" />}
            />
            <Link href={paths.metrics} type="inherit" color="inherit">
              See the metrics
            </Link>
          </p>
          <Figures story={story} snapshot={snapshot} />
        </div>
        <Floor
          entries={snapshot.index}
          stateHref={(state) => workHref({ state })}
          unreadHref={workHref({ unread: true })}
        />
      </header>
      <UnreadNotice unread={unread} />
      <div className="story-lists">
        <section aria-labelledby="working-heading">
          <SectionHead
            id="working-heading"
            title={`${stateWord("Working")} now`}
            count={working.length}
          />
          {working.length ? (
            <Rows
              id="working-now"
              entries={working.slice(0, sample)}
              snapshot={snapshot}
              showGoal={manyGoals}
              showState={false}
              fact={moved}
            />
          ) : (
            <p>No issue has a coding agent on it now.</p>
          )}
          {working.length > sample && (
            <p className="list-more">
              <Link
                href={workHref({ state: "Working" })}
                type="inherit"
                color="inherit"
              >
                All {working.length} {stateInText("Working")} issues
                <Arrow to="right" />
              </Link>
            </p>
          )}
        </section>
        <section aria-labelledby="shipped-heading">
          <SectionHead
            id="shipped-heading"
            title={`Latest ${stateInText("Shipped")}`}
            count={latest.length}
          />
          {latest.length ? (
            <Rows
              id="latest-shipped"
              entries={latest.slice(0, sample)}
              snapshot={snapshot}
              showGoal={manyGoals}
              showState={false}
              fact={moved}
            />
          ) : (
            <p>No issue has shipped yet.</p>
          )}
          {latest.length > sample && (
            <p className="list-more">
              <Link
                href={workHref({ state: "Shipped" })}
                type="inherit"
                color="inherit"
              >
                All {latest.length} {stateInText("Shipped")} issues
                <Arrow to="right" />
              </Link>
            </p>
          )}
        </section>
      </div>
      {manyGoals && (
        <section aria-labelledby="goals-heading">
          <SectionHead
            id="goals-heading"
            title="Projects"
            count={story.goals.length}
          />
          <div className="chapters">
            {story.goals.map((goal) => {
              const own = tally(
                snapshot.index.filter((entry) => entry.goalId === goal.goalId),
              );
              return (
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
                    shipped={own.counts.get("Shipped") ?? 0}
                    total={own.total}
                  />
                  <Arrow to="right" />
                </article>
              );
            })}
          </div>
        </section>
      )}
    </>
  );
}

const countNote = (count: number, noun: string) =>
  count ? `${count} ${noun}${count === 1 ? "" : "s"} measured` : undefined;
const openNote = (label: string | undefined, now: string) =>
  weekOpen(label, now)
    ? `The week of ${axisLabel(label!)} has not ended: its column can still change.`
    : undefined;

/** How the two counts a reader meets differ, in one sentence from the
 * data: an issue's state, and the merge of a pull request. */
function definition(snapshot: Snapshot): string {
  const known = snapshot.index.filter((entry) => entry.state);
  const shipped = known.filter((entry) => entry.state === "Shipped");
  const merged = known.filter((entry) => entry.mergedAt);
  const without = shipped.filter((entry) => !entry.mergedAt).length;
  const stopped = merged.filter((entry) => entry.state !== "Shipped").length;
  const word = stateInText("Shipped");
  const parts = [
    `An issue is ${word} when its work is done: ${plural(shipped.length, "issue")} of ${known.length}.`,
    `An issue is merged when a pull request the factory opened for it has merged: ${plural(merged.length, "issue")}.`,
  ];
  if (without)
    parts.push(
      `${without === 1 ? `One ${word} issue has` : `${without} ${word} issues have`} no merged factory pull request on record.`,
    );
  if (stopped)
    parts.push(
      `${stopped === 1 ? "One merged issue is" : `${stopped} merged issues are`} not ${word}.`,
    );
  return parts.join(" ");
}

export function MetricsPage({
  story,
  snapshot,
}: {
  story: Story;
  snapshot: Snapshot;
}) {
  const now = snapshot.manifest.generatedAt;
  const mergeHours = story.charts.issueToMergeHours.map(({ value }) => value);
  const reviewRounds = story.charts.reviewRounds.map(({ value }) => value);
  const onlyGoal = story.goals.length === 1 ? story.goals[0] : undefined;
  const first = onlyGoal
    ? lookup(snapshot.goals, onlyGoal.goalId)?.burnUp[0]?.date
    : undefined;
  const { unread } = tally(snapshot.index);
  // The publisher leaves these out until its usage flag is on.
  const { tokensPerShippedIssue, weeklyCacheHitRate, tokensByModel } =
    story.charts;
  const issueTokens = (tokensPerShippedIssue ?? []).map(({ value }) => value);
  const { usageMeasuredRuns, usageUnmeasuredRuns, usageUnmeasuredIssues } =
    story.stats;
  const runsNote = coverage(
    usageMeasuredRuns?.value,
    usageUnmeasuredRuns?.value,
    "coding run",
  );
  return (
    <>
      <header className="factory-lead page-lead">
        <Heading level={1}>Metrics</Heading>
        <p className="facts">
          Delivery {first ? `since ${formatDay(first)}` : "so far"}, measured on
          the snapshot of <time dateTime={now}>{formatInstant(now)}</time>.
        </p>
        <p className="definition">{definition(snapshot)}</p>
        {tokensPerShippedIssue && (
          <p className="definition">
            A token is a short piece of text that a model reads or writes. The
            token counts cover the coding agents and leave out the review
            agents.
          </p>
        )}
        {/* Scope against delivery is a project's own chart, on its page. */}
        <p className="list-more">
          {story.goals.map((goal) => (
            <Link
              key={goal.goalId}
              href={paths.goal(goal.goalId)}
              type="inherit"
              color="inherit"
            >
              Scope and delivery of {projectName(goal.goalId, goal.title)}
              <Arrow to="right" />
            </Link>
          ))}
        </p>
      </header>
      <UnreadNotice unread={unread} />
      <MetadataList title={<h2>Delivery over the last 7 days</h2>}>
        {(
          [
            ["sevenDayMerges", "Deploy frequency"],
            ["changeFailureRate", "Change failure rate"],
            ["restoreHours", "Time to restore"],
          ] as const
        ).map(([key, label]) => {
          const stat = story.stats[key];
          return (
            <MetadataListItem key={key} label={label}>
              {!stat
                ? "no data"
                : key === "sevenDayMerges"
                  ? `${formatShort(stat.value / 7)} PRs/day`
                  : `${formatShort(stat.value)} ${stat.unit}`}
            </MetadataListItem>
          );
        })}
      </MetadataList>
      <div className="measures">
        <DashboardChart
          formatValue={formatShort}
          title="Tokens per merged issue"
          headline={tokensSentence(issueTokens)}
          note={coverage(
            issueTokens.length,
            usageUnmeasuredIssues?.value,
            "merged issue",
          )}
          category="Tokens"
          unit="issues"
          points={tallyTokens(issueTokens)}
        />
        <DashboardChart
          formatValue={(value) => `${formatShort(value)}%`}
          formatLabel={axisLabel}
          title="Weekly cache hit rate"
          headline={cacheSentence(weeklyCacheHitRate ?? [], now)}
          note={[runsNote, openNote(weeklyCacheHitRate?.at(-1)?.label, now)]
            .filter(Boolean)
            .join(". ")}
          category="Week"
          unit="%"
          {...weekly(weeklyCacheHitRate ?? [])}
        />
        <DashboardChart
          formatValue={formatCompact}
          title="Token usage by model"
          headline={modelSentence(tokensByModel ?? [])}
          note={runsNote}
          category="Model"
          unit="tokens"
          points={tokensByModel ?? []}
          rows
        />
        <DashboardChart
          formatValue={formatShort}
          formatLabel={axisLabel}
          title="Merged per week"
          headline={weekSentence(story.charts.shippedPerWeek, now)}
          note={openNote(story.charts.shippedPerWeek.at(-1)?.label, now)}
          unit="issues"
          category="Week"
          {...weekly(story.charts.shippedPerWeek)}
        />
        <DashboardChart
          formatValue={formatShort}
          title="Issue-to-merge time"
          headline={mergeSentence(mergeHours)}
          note={countNote(mergeHours.length, "merged issue")}
          unit="issues"
          category="Time from issue to merge"
          points={tallyHours(mergeHours)}
        />
        <DashboardChart
          formatValue={formatShort}
          title="Review rounds per PR"
          headline={roundsSentence(reviewRounds)}
          note={countNote(reviewRounds.length, "merged PR")}
          unit="PRs"
          category="Review rounds"
          points={tallyCounts(reviewRounds)}
        />
        <DashboardChart
          formatValue={(value) => `${formatShort(value)}%`}
          formatLabel={axisLabel}
          title="First-pass review rate"
          headline={firstPassSentence(story.charts.firstPassReviewRate, now)}
          note={openNote(story.charts.firstPassReviewRate.at(-1)?.label, now)}
          unit="%"
          category="Week"
          {...weekly(story.charts.firstPassReviewRate)}
        />
      </div>
    </>
  );
}

const stateSlugs = new Map<string, State>(
  states.map((state) => [
    `state-${state.toLowerCase().replaceAll(" ", "-")}`,
    state,
  ]),
);

export function GoalPage({
  goal,
  snapshot,
  current,
}: {
  goal: Goal;
  snapshot: Snapshot;
  /** The fragment of the address. An older link names a state with it. */
  current?: string;
}) {
  const { go } = useActions();
  const name = projectName(goal.id, goal.title);
  const entries = snapshot.index.filter((entry) => entry.goalId === goal.id);
  const { counts, unread, total } = tally(entries);
  // A link from before the work browser named a state's list on this page.
  // That list is now a filter of the browser.
  const state = current ? stateSlugs.get(current) : undefined;
  useEffect(() => {
    if (state) go(workHref({ project: goal.id, state }), { replace: true });
  }, [state, goal.id, go]);
  return (
    <>
      <Trail current={name} />
      <header className="factory-lead page-lead">
        <Heading level={1}>{name}</Heading>
        <p className="facts">
          <Status state={goal.state} />
        </p>
        {total > 0 && (
          <Progress
            title={name}
            shipped={counts.get("Shipped") ?? 0}
            total={total}
          />
        )}
        <Narrative
          paragraphs={goal.chapter}
          stats={snapshot.story?.stats ?? {}}
        />
        {!snapshot.story && <NotAvailable label="Story statistics" />}
        {total > 0 && (
          <p className="story-actions">
            <Button
              label={`Browse ${plural(total, "issue")}`}
              variant="primary"
              href={workHref({ project: goal.id })}
              endContent={<Arrow to="right" />}
            />
          </p>
        )}
      </header>
      <UnreadNotice unread={unread} />
      <div className="measures">
        <BurnUp points={goal.burnUp} />
      </div>
      <section aria-labelledby="issues-heading">
        <SectionHead
          id="issues-heading"
          title="Issues by state"
          count={total}
        />
        {!total && <p>No issues yet.</p>}
        <StateKey
          entries={entries}
          stateHref={(next) => workHref({ project: goal.id, state: next })}
          unreadHref={workHref({ project: goal.id, unread: true })}
        />
      </section>
    </>
  );
}
