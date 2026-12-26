import type { ReactNode } from "react";
import {
  Figure,
  Foot,
  Grid,
  Hero,
  Mark,
  Page,
  Section,
  Stats,
  type Stat,
} from "@homelab/design-system-react";
import type { Story } from "../../../../factory-storyboard/schema/types";
import { PlottedChart } from "../DashboardChart";
import {
  axisLabel,
  coverage,
  everyWeek,
  formatCompact,
  formatDate,
  formatDay,
  formatInstant,
  formatShort,
  median,
  paths,
  projectName,
  tallyCounts,
  tallyHours,
  tallyTokens,
  unknownModel,
  weekOpen,
  weeksAfter,
  type Snapshot,
  type Tally,
} from "./data";
import {
  agesOf,
  claimWeek,
  failureNumbers,
  hoursClaim,
  keyNumbers,
  mergesClaim,
  modelsClaim,
  pageClaim,
  pageLede,
  period,
  rateClaim,
  roundsClaim,
  speedNumbers,
  toDay,
  tokensClaim,
  tokensComment,
  weeksComment,
  type Age,
  type Claim,
  type SideNumber,
} from "./measures";
import { UnreadNotice } from "./Overview";
import { eventNotes } from "./pace-events";
import { Arrow } from "./parts";
import { stateInText } from "./states";
import { tally } from "./work";
import "./metrics.css";

const plural = (count: number, noun: string) =>
  `${count} ${noun}${count === 1 ? "" : "s"}`;
const percent = (value: number) => `${formatShort(value)}%`;
/** The parts of a source line. */
const line = (...parts: (string | undefined | false)[]) =>
  parts.filter(Boolean).join(" · ");

/** The slots of a weekly chart: a gap for each week without a measurement, and
 * one empty slot for the week to come while the series is current. It has at
 * least four, so a short series does not leave half the plot empty. */
function weekly(series: readonly Tally[], age: Age, now: string) {
  const points = everyWeek(series);
  const slots = Math.max(points.length + (age.old ? 0 : 1), 4);
  const { label } = series[claimWeek(series, now)] ?? {};
  const last = points.length - 1;
  return {
    points,
    slots,
    slotLabels: weeksAfter(points, slots - points.length),
    formatLabel: axisLabel,
    focal: points.findIndex((point) => point.label === label),
    open: weekOpen(points[last]?.label, now) ? last : undefined,
  };
}
const openNote = (points: readonly Tally[], now: string) =>
  weekOpen(points.at(-1)?.label, now) && "hollow: a week that has not ended";

/** A distribution, with the bin of the middle value as the mark of the
 * claim. */
function middled(
  bins: (values: readonly number[]) => Tally[],
  values: readonly number[],
) {
  const middle = median(values);
  return {
    points: bins(values),
    focal:
      middle === undefined
        ? undefined
        : bins([middle, ...values]).findIndex(
            ({ value }, index) => value > (bins(values)[index]?.value ?? 0),
          ),
  };
}
const middleNote = (values: readonly number[]) =>
  values.length > 2 && "in red: the middle one";

/** A figure with its claim, and the line of comment of its chapter. A series
 * without a point has a quiet line in its place. */
function Measure({
  title,
  claim,
  comment,
  source,
  chart,
}: {
  title: string;
  claim: Claim | undefined;
  comment?: string;
  source: string;
  chart: ReactNode;
}) {
  if (!claim)
    return <p className="metrics-none">{title}: no measurements yet.</p>;
  const [before, key, after] = claim;
  return (
    <Figure
      claim={
        <>
          {before}
          <Mark>{key}</Mark>
          {after}
          {comment && (
            <>
              {" "}
              <span className="metrics-comment">{comment}</span>
            </>
          )}
        </>
      }
      source={source}
      chart={chart}
    />
  );
}

/** A chart with two numbers beside it, and one quiet line for a measure that
 * has no data. With no number, the chart has the whole width. */
function Beside({
  children,
  numbers,
  missing,
}: {
  children: ReactNode;
  numbers: readonly SideNumber[];
  missing?: string;
}) {
  const quiet = missing && <p className="metrics-none">{missing}</p>;
  const [first, second] = numbers.map(({ name, value, note }) => ({
    name,
    value,
    delta: note,
  }));
  if (!first)
    return (
      <>
        {children}
        {quiet}
      </>
    );
  return (
    <Grid>
      {children}
      <div className="metrics-side">
        {second ? (
          <Stats numbers={[first, second]} />
        ) : (
          <p>
            {first.name}: <strong>{first.value}</strong> {first.delta}.
          </p>
        )}
        {quiet}
      </div>
    </Grid>
  );
}

/** What the page counts as shipped and as merged, in words from the data: one
 * is the state of an issue, and the other is the merge of its pull request. */
function definition(snapshot: Snapshot): string {
  const known = snapshot.index.filter((entry) => entry.state);
  const shipped = known.filter((entry) => entry.state === "Shipped");
  const merged = known.filter((entry) => entry.mergedAt);
  const without = shipped.filter((entry) => !entry.mergedAt).length;
  const stopped = merged.filter((entry) => entry.state !== "Shipped").length;
  const word = stateInText("Shipped");
  return [
    `An issue is ${word} when its work is done: ${plural(shipped.length, "issue")} of ${known.length}.`,
    `An issue is merged when a pull request for it has merged: ${plural(merged.length, "issue")}.`,
    "An issue that a session delivered counts when its merged pull request says that it closes the issue.",
    without &&
      `${without === 1 ? `One ${word} issue has` : `${without} ${word} issues have`} no merged pull request on record.`,
    stopped &&
      `${stopped === 1 ? "One merged issue is" : `${stopped} merged issues are`} not ${word}.`,
  ]
    .filter(Boolean)
    .join(" ");
}

const chapters = [
  ["speed", "Speed"],
  ["cost", "Cost"],
  ["quality", "Quality"],
] as const;
/** The name of a chapter, which takes the focus after a jump to it. */
const chapter = (id: string, name: string) => (
  <span id={id} tabIndex={-1} className="metrics-chapter">
    {name}
  </span>
);

export function MetricsPage({
  story,
  snapshot,
}: {
  story: Story;
  snapshot: Snapshot;
}) {
  const now = snapshot.manifest.generatedAt;
  const { charts, stats } = story;
  const ages = agesOf(story, snapshot.index, now);
  const { merges, reviews, tokens } = ages;
  const values = (points: readonly Tally[] = []) =>
    points.map(({ value }) => value);

  const weeks = charts.shippedPerWeek;
  const hours = values(charts.issueToMergeHours);
  // The publisher leaves the token series out until its usage flag is on.
  const spent = values(charts.tokensPerShippedIssue);
  const cache = charts.weeklyCacheHitRate ?? [];
  const models = charts.tokensByModel ?? [];
  const cost = spent.length + cache.length + models.length > 0;
  const rates = charts.firstPassReviewRate;
  const rounds = values(charts.reviewRounds);

  const runs = coverage(
    stats.usageMeasuredRuns?.value,
    stats.usageUnmeasuredRuns?.value,
    "coding run",
  );
  const keys = keyNumbers(story, ages, now);
  const numbers = chapters.flatMap(([id, name]): Stat[] => {
    const key = keys[id];
    const to = key && toDay(key.age);
    return key
      ? [
          {
            name: (
              <>
                <a href={`#${id}`} className="metrics-jump">
                  {name}
                </a>
                {to && `, ${to}`}
              </>
            ),
            value: key.value,
            delta: key.note,
          },
        ]
      : [];
  });
  const [first, second, third] = numbers;
  const [before, key, after] = pageClaim(weeks, merges);
  const { unread } = tally(snapshot.index);
  const dayNote = ({ last }: Age) => last && `data to ${formatDate(last)}`;

  return (
    <div className="metrics" data-title="Metrics">
      <Page sheet="M" motion="plotted">
        <Hero
          kicker={{ name: "Factory", note: "Metrics" }}
          title={
            <>
              {before}
              {key && <Mark>{key}</Mark>}
              {after}
            </>
          }
          lede={pageLede(ages, cost)}
          facts={[
            {
              name: "Data to",
              value: merges.last ? formatDay(merges.last) : "no day yet",
            },
            { name: "Period", value: plural(weeks.length, "week") },
          ]}
        />
        {first && second && (
          <div className="metrics-keys">
            <Stats numbers={[{ ...first, lead: true }, second, third]} />
          </div>
        )}
        <UnreadNotice unread={unread} />
        <Section title={chapter("speed", "Speed")} fact={dayNote(merges)}>
          <Measure
            title="Merged per week"
            claim={mergesClaim(weeks, merges, now)}
            comment={weeksComment(weeks, now, formatShort)}
            source={line(
              "Merged issues by week",
              period(weeks[0]?.label, merges),
              openNote(weeks, now),
              ...eventNotes(weeks),
            )}
            chart={
              <PlottedChart
                title="Merged per week"
                unit="issues"
                form="columns"
                tall
                formatValue={formatShort}
                {...weekly(weeks, merges, now)}
              />
            }
          />
          <Beside {...speedNumbers(stats, hours, reviews)}>
            <Measure
              title="Issue-to-merge time"
              claim={hoursClaim(hours, reviews)}
              source={line(
                `${plural(hours.length, "merged issue")} by time from issue to merge`,
                period(undefined, reviews),
                middleNote(hours),
              )}
              chart={
                <PlottedChart
                  title="Issue-to-merge time"
                  unit="issues"
                  category="Time from issue to merge"
                  form="bins"
                  formatValue={formatShort}
                  {...middled(tallyHours, hours)}
                />
              }
            />
          </Beside>
        </Section>
        <Section
          title={chapter("cost", "Cost")}
          fact={cost ? dayNote(tokens) : undefined}
        >
          {cost ? (
            <>
              <Measure
                title="Tokens per merged issue"
                claim={tokensClaim(spent, tokens)}
                comment={tokensComment(spent)}
                source={line(
                  coverage(
                    spent.length,
                    stats.usageUnmeasuredIssues?.value,
                    "merged issue",
                  ) ?? plural(spent.length, "merged issue"),
                  "by tokens of the coding agents",
                  period(undefined, tokens),
                  middleNote(spent),
                )}
                chart={
                  <PlottedChart
                    title="Tokens per merged issue"
                    unit="issues"
                    category="Tokens"
                    form="bins"
                    tall
                    formatValue={formatShort}
                    {...middled(tallyTokens, spent)}
                  />
                }
              />
              <Grid>
                <Measure
                  title="Weekly cache hit rate"
                  claim={rateClaim(cache, tokens, now, [
                    "the input",
                    "came from the cache",
                  ])}
                  source={line(
                    "Share of input tokens by week",
                    runs,
                    period(cache[0]?.label, tokens),
                    openNote(cache, now),
                  )}
                  chart={
                    <PlottedChart
                      title="Weekly cache hit rate"
                      unit="%"
                      form="line"
                      maximum={100}
                      formatValue={percent}
                      {...weekly(cache, tokens, now)}
                    />
                  }
                />
                <Measure
                  title="Token usage by model"
                  claim={modelsClaim(models, tokens)}
                  source={line(
                    "Tokens by model",
                    runs,
                    period(undefined, tokens),
                  )}
                  chart={
                    <PlottedChart
                      title="Token usage by model"
                      unit="tokens"
                      category="Model"
                      form="rows"
                      points={models}
                      focal={models.findIndex(
                        ({ label }) => label !== unknownModel,
                      )}
                      formatValue={formatCompact}
                    />
                  }
                />
              </Grid>
            </>
          ) : (
            <p className="metrics-none">The data has no count of tokens yet.</p>
          )}
        </Section>
        <Section title={chapter("quality", "Quality")} fact={dayNote(reviews)}>
          <Measure
            title="First-pass review rate"
            claim={rateClaim(rates, reviews, now, [
              "PRs",
              "passed review the first time",
            ])}
            comment={weeksComment(rates, now, percent)}
            source={line(
              "Share of merged PRs by week",
              period(rates[0]?.label, reviews),
              openNote(rates, now),
            )}
            chart={
              <PlottedChart
                title="First-pass review rate"
                unit="%"
                form="line"
                tall
                maximum={100}
                formatValue={percent}
                {...weekly(rates, reviews, now)}
              />
            }
          />
          <Beside {...failureNumbers(stats)}>
            <Measure
              title="Review rounds per PR"
              claim={roundsClaim(rounds, reviews)}
              source={line(
                `${plural(rounds.length, "merged PR")} by review rounds`,
                period(undefined, reviews),
                middleNote(rounds),
              )}
              chart={
                <PlottedChart
                  title="Review rounds per PR"
                  unit="PRs"
                  category="Review rounds"
                  form="bins"
                  formatValue={formatShort}
                  {...middled(tallyCounts, rounds)}
                />
              }
            />
          </Beside>
        </Section>
        <Section title="How we count">
          <p>{definition(snapshot)}</p>
          <p>
            A typical issue or PR is the middle one: half of them are under it.
            A PR passes the first time when its first review asks for no change.
          </p>
          {cost && (
            <p>
              A token is a short piece of text that a model reads or writes. The
              counts cover the coding agents and leave out the review agents.
              Input from the cache is text that the model has read before.
            </p>
          )}
          {/* Scope against delivery is a project's own chart, on its page. */}
          <p className="metrics-more">
            {story.goals.map((goal) => (
              <a key={goal.goalId} href={paths.goal(goal.goalId)}>
                Scope and delivery of {projectName(goal.goalId, goal.title)}
                <Arrow to="right" />
              </a>
            ))}
          </p>
        </Section>
        <Foot
          facts={[
            { name: "Source", value: "Public snapshot of the factory" },
            {
              name: "Metric",
              value: cost ? "Merges, reviews and tokens" : "Merges and reviews",
            },
            {
              name: "Data to",
              value: merges.last ? formatDay(merges.last) : "no day yet",
            },
            {
              name: "Snapshot of",
              value: <time dateTime={now}>{formatInstant(now)}</time>,
            },
          ]}
        />
      </Page>
    </div>
  );
}
