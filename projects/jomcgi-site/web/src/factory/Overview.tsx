import { useEffect, type ReactNode } from "react";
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
import { BurnUp } from "./Charts";
import {
  axisLabel,
  duration,
  fillStats,
  formatDate,
  formatShort,
  median,
  paths,
  projectName,
  shippedSentence,
  weekOpen,
  type Entry,
  type Snapshot,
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
