import { Fragment, useEffect, useMemo, type ReactNode } from "react";
import {
  type Action,
  Count,
  Foot,
  Hero,
  type LeadStat,
  Mark,
  Meter,
  Page,
  Row,
  Rows,
  Section,
  type Stat,
  Stats,
  UnitPlot,
} from "@homelab/design-system-react";
import type {
  Goal,
  State,
  Story,
} from "../../../../factory-storyboard/schema/types";
import { states } from "../../../../factory-storyboard/schema/types";
import {
  fillStats,
  formatDay,
  formatInstant,
  formatShort,
  knownProject,
  lookup,
  paths,
  projectName,
  type Entry,
  type Snapshot,
} from "./data";
import {
  Arrow,
  LoadNotice,
  NotAvailable,
  Status,
  Trail,
  useActions,
} from "./parts";
import { PaceFigure, ScopeFigure, WayFigure } from "./OverviewFigures";
import {
  ageOf,
  countsOf,
  inWork,
  isOpen,
  lastFact,
  outcome,
  paceOf,
  period,
  plural,
  remainder,
  scopeOf,
  shares,
  squareFacts,
  meaning,
  type Age,
  type Counts,
  type Finding,
} from "./overview-text";
import { eras, spansTransition } from "./pace-events";
import { kitStates, stateInText, stateWord } from "./states";
import { useThread } from "./thread";
import { wayCandidates, wayOf } from "./way";
import { results, tally, workHref } from "./work";
import "./overview.css";

/** The overview shows this many rows of each list; the work browser has
 * the rest. */
const sample = 5;
/** The comment under the title when the snapshot carries no narrative. */
const standfirst =
  "A software factory: coding agents take an issue from its brief, through review, to a merged pull request.";
const plotHint =
  "One square is one issue, the oldest first. Touch one to read it.";
/** The states in the order of a key: the end of the work, then the way to it. */
const keyStates: State[] = [
  "Shipped",
  "Stopped",
  "In review",
  "In merge queue",
  "Working",
];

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

const Day = ({ at }: { at: string }) => (
  <time dateTime={at}>{formatDay(at)}</time>
);
/** The paragraphs of the publisher, with their numbers, as one comment. */
const told = (paragraphs: readonly string[], story: Story | null) =>
  paragraphs.map((text) => fillStats(text, story?.stats ?? {})).join(" ");
/** The claim of a hero: both counts stand on the marker, and roll once. */
const Shipped = ({ counts }: { counts: Counts }) => (
  <>
    <Mark>
      <Count>{formatShort(counts.shipped)}</Count> of{" "}
      <Count>{formatShort(counts.total)}</Count>
    </Mark>{" "}
    issues shipped
  </>
);
/** The count of each state, as the way to its list in Work. */
function StateLists({ entries }: { entries: readonly Entry[] }) {
  const { counts, unread } = tally(entries);
  return (
    <nav className="overview-lists" aria-label="Lists in Work">
      <span>Lists in Work</span>
      <ul>
        {keyStates
          .filter((state) => counts.get(state))
          .map((state) => (
            <li key={state}>
              <a href={workHref({ state })}>
                {formatShort(counts.get(state)!)} {stateInText(state)}
              </a>
            </li>
          ))}
        {unread > 0 && (
          <li>
            <a href={workHref({ unread: true })}>
              {formatShort(unread)} did not load
            </a>
          </li>
        )}
      </ul>
    </nav>
  );
}
const WayOn = ({ href, children }: { href: string; children: ReactNode }) => (
  <p className="overview-more">
    <a href={href}>
      <span>
        {children}
        <Arrow to="right" />
      </span>
    </a>
  </p>
);
/** The first rows of a list of issues. */
const IssueRows = ({
  label,
  entries,
}: {
  label: string;
  entries: readonly Entry[];
}) => (
  <Rows label={label}>
    {entries.slice(0, sample).map((entry) => (
      <Row
        key={entry.issueKey}
        href={paths.issue(entry.issueKey)}
        state={kitStates[entry.state!]}
        id={entry.issueKey}
        title={entry.title}
        facts={lastFact(entry)}
      />
    ))}
  </Rows>
);

const issueNoun = { one: "issue", many: "issues" };
/** One square for each issue with a known state. A held issue shows a line to
 * the nearest 12 of the published issues that it names. */
function IssuePlot({
  index,
  share,
}: {
  index: readonly Entry[];
  share: Finding;
}) {
  const { links, onHold } = useThread(index);
  // The links of a hold change no square.
  const { items, states } = useMemo(() => {
    const known = index.filter((entry) => entry.state);
    return {
      items: known.map((entry) => ({
        id: entry.issueKey,
        state: kitStates[entry.state!],
        title: entry.title ?? "",
        href: paths.issue(entry.issueKey),
        facts: squareFacts(entry),
      })),
      states: keyStates
        .filter((state) => known.some((entry) => entry.state === state))
        .map((state) => ({ state: kitStates[state], name: stateWord(state) })),
    };
  }, [index]);
  return (
    <UnitPlot
      claim={
        <>
          <b>{share.lead}</b>
          {share.rest}
        </>
      }
      source={meaning(index)}
      hint={plotHint}
      noun={issueNoun}
      {...{ items, states, links, onHold }}
    />
  );
}

/** The two ways on from the first screen. */
const waysOn: readonly [Action, Action] = [
  { name: "Explore the work", href: paths.work },
  { name: "See the metrics", href: paths.metrics },
];
/** The page of the overview before its data. It has the frame, the words and
 * the room of the page with data, so the reader does not see a jump. */
export function OverviewPending({ children }: { children?: ReactNode }) {
  return (
    <div className="overview-room">
      <Page className="overview overview-pending" sheet="F">
        <Hero
          kicker={{ name: "Factory", note: "Overview" }}
          title="Factory"
          lede={standfirst}
          facts={[
            { name: "Project", value: "Loading" },
            { name: "Data", value: "Loading" },
          ]}
          actions={waysOn}
        />
        {children}
      </Page>
    </div>
  );
}

export function StoryPage({
  story,
  snapshot,
}: {
  story: Story;
  snapshot: Snapshot;
}) {
  const { index } = snapshot;
  const age = ageOf(snapshot);
  // Every count on this page comes from the one index, so they agree.
  const counts = countsOf(index);
  const newest = results(snapshot, { words: "", sort: "active" });
  const open = newest.filter(isOpen);
  const latest = newest.filter((entry) => entry.state === "Shipped");
  const days = period(age);
  const only = story.goals.length === 1 ? story.goals[0] : undefined;
  const share = outcome(counts, age);
  const way = newestWay(snapshot);
  const pace = paceOf(story.charts.shippedPerWeek, age);
  const transition = spansTransition(story.charts.shippedPerWeek, age.end);
  return (
    // The count is the title of the page, and the tab reads "Factory".
    <div className="overview-room" data-title="">
      <Page className="overview" sheet="F" motion="plotted">
        <Hero
          kicker={{ name: "Factory", note: "Overview" }}
          title={
            counts.total ? (
              <Shipped counts={counts} />
            ) : (
              fillStats(story.headline, story.stats) || "Factory"
            )
          }
          lede={
            told(story.narrative, story) ||
            (transition
              ? "I retired Factory v1 on 15 Dec. It ran coding agents autonomously. I work with agents in T3 while I build Factory v2."
              : standfirst)
          }
          facts={[
            ...(only
              ? [
                  {
                    name: "Project",
                    value: (
                      <a href={paths.goal(only.goalId)}>
                        {projectName(only.goalId, only.title)}
                      </a>
                    ),
                  },
                ]
              : []),
            { name: "Data", value: days ?? "No issues yet" },
            ...(transition ? eras : []),
          ]}
          actions={waysOn}
        />
        <UnreadNotice unread={counts.unread} />
        {counts.total > 0 && (
          <div className="overview-proof">
            <IssuePlot index={index} share={share} />
            <StateLists entries={index} />
          </div>
        )}
        {open.length > 0 && (
          <Section
            id="in-work"
            title={inWork(age)}
            fact={plural(open.length, "issue")}
          >
            <IssueRows label={inWork(age)} entries={open} />
            {open.length > sample && (
              <WayOn href={paths.work}>All work, newest activity first</WayOn>
            )}
          </Section>
        )}
        {way && (
          <Section
            id="way"
            title="The way of one issue"
            fact={
              <>
                {way.key}, merged <Day at={way.to} />
              </>
            }
          >
            <p className="overview-issue">
              <a href={paths.issue(way.key)}>{way.title}</a>
            </p>
            <WayFigure way={way} />
          </Section>
        )}
        {pace && (
          <Section id="pace" title="The pace" fact={pace.fact}>
            <PaceFigure pace={pace} />
          </Section>
        )}
        {latest.length > 0 && (
          <Section
            id="latest"
            title={`Latest ${stateInText("Shipped")}`}
            fact={plural(latest.length, "issue")}
          >
            <IssueRows
              label={`Latest ${stateInText("Shipped")}`}
              entries={latest}
            />
            {latest.length > sample && (
              <WayOn href={workHref({ state: "Shipped" })}>
                All {formatShort(latest.length)} {stateInText("Shipped")} issues
              </WayOn>
            )}
          </Section>
        )}
        {story.goals.length > 1 && (
          <Section
            id="projects"
            title="Projects"
            fact={plural(story.goals.length, "project")}
          >
            <Rows label="Projects">
              {story.goals.map((goal) => {
                const own = countsOf(
                  index.filter((entry) => entry.goalId === goal.goalId),
                );
                return (
                  <Row
                    key={goal.goalId}
                    href={paths.goal(goal.goalId)}
                    state={kitStates[goal.state]}
                    id=""
                    title={projectName(goal.goalId, goal.title)}
                    facts={
                      own.total
                        ? `${formatShort(own.shipped)} of ${formatShort(own.total)} shipped`
                        : "no issues yet"
                    }
                  />
                );
              })}
            </Rows>
          </Section>
        )}
        <SnapshotFoot snapshot={snapshot} age={age} />
      </Page>
    </div>
  );
}

/** Where the numbers come from, and to which day they go. */
const SnapshotFoot = ({ snapshot, age }: { snapshot: Snapshot; age: Age }) => (
  <Foot
    facts={[
      {
        name: "Source",
        value: <a href="/data/factory/manifest.json">Public snapshot</a>,
      },
      { name: "Data to", value: age.end ? <Day at={age.end} /> : "no data" },
      {
        name: "Published",
        value: (
          <time dateTime={snapshot.manifest.generatedAt}>
            {formatInstant(snapshot.manifest.generatedAt)}
          </time>
        ),
      },
    ]}
  />
);

/** The newest shipped issue whose history is long enough to follow. */
function newestWay({ index, issues }: Snapshot) {
  for (const { issueKey } of wayCandidates(index)) {
    const issue = lookup(issues, issueKey);
    const way = issue && wayOf(issue);
    if (way) return way;
  }
  return undefined;
}

/** What became of the issues of a project, with the way to each list in Work. The
 * links are in one line of each number, so a finger has room between them. */
function States({
  entries,
  project,
}: {
  entries: readonly Entry[];
  project: string;
}) {
  const { counts, unread } = tally(entries);
  const { shipped, stopped, open } = countsOf(entries);
  const [done, halted] = shares([shipped, stopped, open]);
  const list = (query: Parameters<typeof workHref>[0], name: string) => (
    <a href={workHref({ project, ...query })}>{name}</a>
  );
  const moving = keyStates.filter(
    (state) =>
      state !== "Shipped" && state !== "Stopped" && counts.get(state)! > 0,
  );
  const first: LeadStat = {
    lead: true,
    name: stateWord("Shipped"),
    value: formatShort(shipped),
    delta: (
      <>
        {done}, {list({ state: "Shipped" }, `all ${stateInText("Shipped")}`)}
      </>
    ),
  };
  const others: Stat[] = [];
  if (open)
    others.push({
      name: "In work",
      value: formatShort(open),
      delta: moving.map((state, i) => (
        <Fragment key={state}>
          {i > 0 && ", "}
          {list(
            { state },
            `${formatShort(counts.get(state)!)} ${stateInText(state)}`,
          )}
        </Fragment>
      )),
    });
  if (stopped)
    others.push({
      name: stateWord("Stopped"),
      value: formatShort(stopped),
      delta: (
        <>
          {halted},{" "}
          {list({ state: "Stopped" }, `all ${stateInText("Stopped")}`)}
        </>
      ),
    });
  if (unread)
    others.push({
      name: "Did not load",
      value: formatShort(unread),
      delta: list({ unread: true }, "see which"),
    });
  const [second, third, last] = others;
  return <Stats numbers={[first, second, third, last]} />;
}

const stateSlugs = new Map<string, State>(
  states.map((state) => [
    `state-${state.toLowerCase().replaceAll(" ", "-")}`,
    state,
  ]),
);

/** A project before its data, with its name when this page knows it. */
export function GoalPending({
  id,
  children,
}: {
  id: string;
  children?: ReactNode;
}) {
  const known = knownProject(id);
  const name = known ?? "Project";
  return (
    <div data-title={name}>
      <Trail current={name} />
      <div className="overview-room">
        <Page className="overview overview-pending" sheet="P">
          <Hero
            kicker={{ name: known ?? "Factory", note: "Project" }}
            title={name}
            lede={null}
            facts={[{ name: "Data", value: "Loading" }]}
          />
          {children}
        </Page>
      </div>
    </div>
  );
}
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
  const counts = countsOf(entries);
  const age = ageOf({ ...snapshot, index: entries });
  const scope = scopeOf(goal.burnUp, age);
  // A link from before the work browser named a state's list on this page.
  // That list is now a filter of the browser.
  const state = current ? stateSlugs.get(current) : undefined;
  useEffect(() => {
    if (state) go(workHref({ project: goal.id, state }), { replace: true });
  }, [state, goal.id, go]);
  // The same words as the lede and the numbers below, so no two shares differ.
  const { lead: share } = outcome(counts, age);
  return (
    <div data-title={name}>
      <Trail current={name} />
      <div className="overview-room">
        <Page className="overview" sheet="P" motion="plotted">
          <Hero
            kicker={{ name, note: "Project" }}
            title={counts.total ? <Shipped counts={counts} /> : name}
            lede={
              told(goal.chapter, snapshot.story) ||
              (counts.total ? remainder(counts, age) : "No issues yet.")
            }
            facts={[
              {
                name: age.isLate ? "Last state" : "State",
                value: <Status state={goal.state} />,
              },
              { name: "Data", value: period(age) ?? "No issues yet" },
            ]}
            actions={
              counts.total
                ? [
                    {
                      name: `Browse ${plural(entries.length, "issue")}`,
                      href: workHref({ project: goal.id }),
                    },
                  ]
                : undefined
            }
          />
          {counts.total > 0 && (
            <Meter
              className="overview-meter"
              value={counts.shipped}
              max={counts.total}
              unit="issues"
            >
              <b>{share}</b> of {plural(counts.total, "issue")} shipped
            </Meter>
          )}
          {!snapshot.story && <NotAvailable label="Story statistics" />}
          <UnreadNotice unread={counts.unread} />
          {scope && (
            <Section id="scope" title="Scope and delivery">
              <ScopeFigure
                points={goal.burnUp}
                scope={scope}
                meaning={meaning(entries)}
              />
            </Section>
          )}
          {counts.total > 0 && (
            <Section
              id="states"
              title="Issues by state"
              fact={plural(entries.length, "issue")}
            >
              <States entries={entries} project={goal.id} />
            </Section>
          )}
          <SnapshotFoot snapshot={snapshot} age={age} />
        </Page>
      </div>
    </div>
  );
}
