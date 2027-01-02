import { useMemo, type ReactNode } from "react";
import { Heading } from "@astryxdesign/core/Heading";
import { Link } from "@astryxdesign/core/Link";
import { ProseLinksProvider } from "../components/Prose";
import {
  factoryRoute,
  keyIn,
  lookup,
  paths,
  projectName,
  type Snapshot,
} from "./data";
import {
  ExperimentsPage,
  ExperimentsPending,
  NoRun,
  RunPage,
  RunPending,
} from "./Experiments";
import { IssuePage, IssuePending, IssueUnread, NoRecord } from "./Issue";
import { factoryLinks, type IssueLink } from "./links";
import { MetricsPage, MetricsPending } from "./Metrics";
import { GoalPage, GoalPending, OverviewPending, StoryPage } from "./Overview";
import { LoadNotice, NotAvailable, Trail } from "./parts";
import { SessionPage } from "./Session";
import { WorkHead, WorkPage } from "./Work";

export { NotAvailable, withheldMessage } from "./parts";
export { issueSentence } from "./Issue";
export { TranscriptTurn, SessionPage } from "./Session";

/** Makes links of the records that the text of a page names. An issue key in
 * running text opens that issue when the snapshot publishes it. The page's own
 * key stays text. */
export function RecordLinks({
  snapshot,
  path,
  children,
}: {
  snapshot: Snapshot;
  path: string;
  children: ReactNode;
}) {
  const links = useMemo(() => {
    const published = new Set(snapshot.index.map(({ issueKey }) => issueKey));
    const issueLink: IssueLink = (key) =>
      published.has(key) && paths.issue(key) !== path
        ? paths.issue(key)
        : undefined;
    return factoryLinks(issueLink);
  }, [snapshot, path]);
  return <ProseLinksProvider value={links}>{children}</ProseLinksProvider>;
}
export function Pages({
  snapshot,
  path,
  search = "",
  hash,
}: {
  snapshot: Snapshot;
  path: string;
  /** The query of the address, which holds the work browser's choice. */
  search?: string;
  /** The fragment of the address, which names a turn or a review. */
  hash?: string;
}) {
  return (
    <RecordLinks snapshot={snapshot} path={path}>
      <Page snapshot={snapshot} path={path} search={search} hash={hash} />
    </RecordLinks>
  );
}
/** A page before its data. It has the frame of its own address, so the head
 * stands still when the data comes. Any text can stand in an address, so only
 * the key of an issue and the name of a known project show. */
export function PagePending({
  path,
  shell,
  children,
}: {
  path: string;
  /** The kind of the page while its address is not known yet. */
  shell?: string;
  /** The part that waits. A load that failed has none. */
  children?: ReactNode;
}) {
  const { kind = path ? undefined : shell, id } = factoryRoute(path);
  if (kind === "work")
    return (
      <>
        <WorkHead />
        {children}
      </>
    );
  if (kind === "metrics") return <MetricsPending>{children}</MetricsPending>;
  if (kind === "experiments")
    return <ExperimentsPending>{children}</ExperimentsPending>;
  if (kind === "runs") return <RunPending id={id}>{children}</RunPending>;
  if (kind === "goals") return <GoalPending id={id}>{children}</GoalPending>;
  if (kind === "issues")
    return <IssuePending title={keyIn(id) ?? "Issue"}>{children}</IssuePending>;
  if (kind === "sessions") return <SessionFrame>{children}</SessionFrame>;
  return <OverviewPending>{children}</OverviewPending>;
}
/** A session that is known by its address only, in the frame of its page. */
const SessionFrame = ({ children }: { children?: ReactNode }) => (
  <div className="record-page">
    <Trail />
    <header className="factory-lead record-lead">
      <Heading level={1}>Session</Heading>
    </header>
    {children}
  </div>
);
function Page({
  snapshot,
  path,
  search,
  hash,
}: {
  snapshot: Snapshot;
  path: string;
  search: string;
  hash?: string;
}) {
  const { kind, id } = factoryRoute(path);
  if (kind === "work") return <WorkPage snapshot={snapshot} search={search} />;
  if (kind === "experiments")
    return <ExperimentsPage snapshot={snapshot} search={search} />;
  if (kind === "runs") {
    const run = snapshot.experiments?.runs.find((run) => run.id === id);
    return run ? (
      <RunPage run={run} snapshot={snapshot} hash={hash} />
    ) : (
      <NoRun id={id} snapshot={snapshot} />
    );
  }
  if (/^\/factory\/?$/.test(path) || kind === "metrics") {
    if (snapshot.story)
      return kind === "metrics" ? (
        <MetricsPage story={snapshot.story} snapshot={snapshot} />
      ) : (
        <StoryPage story={snapshot.story} snapshot={snapshot} />
      );
    // Without its story the snapshot still lists its projects and issues.
    return (
      <>
        <header className="factory-lead page-lead">
          <Heading level={1}>Factory</Heading>
          <NotAvailable label="Story" />
        </header>
        <section aria-labelledby="goals-heading">
          <Heading level={2} id="goals-heading">
            Projects
          </Heading>
          {Object.entries(snapshot.goals).map(([goal, record]) => (
            <article className="chapter" key={goal}>
              <h3>
                <Link
                  href={paths.goal(goal)}
                  type="inherit"
                  color="inherit"
                  hasUnderline
                >
                  {projectName(goal, record?.title)}
                </Link>
              </h3>
              {!record && <NotAvailable label={`Project ${goal}`} />}
            </article>
          ))}
        </section>
      </>
    );
  }
  if (kind === "goals") {
    const goal = lookup(snapshot.goals, id);
    if (goal)
      return <GoalPage goal={goal} snapshot={snapshot} current={hash} />;
    return <NoRecord path={path} what="project" />;
  }
  if (kind === "issues") {
    const issue = lookup(snapshot.issues, id);
    if (issue)
      return <IssuePage issue={issue} snapshot={snapshot} current={hash} />;
    // The snapshot publishes the issue, and its record did not load.
    const entry = snapshot.index.find(({ issueKey }) => issueKey === id);
    if (entry) return <IssueUnread entry={entry} snapshot={snapshot} />;
    return <NoRecord path={path} what="issue" />;
  }
  if (kind === "sessions") {
    const session = lookup(snapshot.sessions, id);
    if (session)
      return (
        <SessionPage session={session} snapshot={snapshot} current={hash} />
      );
    // The snapshot publishes the session, and its record did not load.
    if (Object.hasOwn(snapshot.manifest.sessions, id))
      return (
        <SessionFrame>
          <LoadNotice>
            This transcript did not load. The snapshot publishes it; the host
            did not answer for its record.
          </LoadNotice>
        </SessionFrame>
      );
    return <NoRecord path={path} what="session" />;
  }
  return <NoRecord path={path} what="page" />;
}
