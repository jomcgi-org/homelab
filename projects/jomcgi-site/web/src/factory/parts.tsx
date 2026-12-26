import {
  createContext,
  useContext,
  useLayoutEffect,
  useRef,
  type ReactNode,
} from "react";
import { BreadcrumbItem, Breadcrumbs } from "@astryxdesign/core/Breadcrumbs";
import { Button } from "@astryxdesign/core/Button";
import { Heading } from "@astryxdesign/core/Heading";
import { Kbd } from "@astryxdesign/core/Kbd";
import {
  HoverCard as AstryxHoverCard,
  type HoverCardProps,
} from "@astryxdesign/core/HoverCard";
import { ProgressBar } from "@astryxdesign/core/ProgressBar";
import { State as KitState } from "@homelab/design-system-react";
import type { Issue, State } from "../../../../factory-storyboard/schema/types";
import { states } from "../../../../factory-storyboard/schema/types";
import { lookup, paths, projectName, type Entry, type Snapshot } from "./data";
import { recall } from "./memory";
import { kitStates, stateWord } from "./states";
import { tally } from "./work";

/* The pieces the factory pages share: the state mark, the arrows, the
 * breadcrumb, issue rows, the floor and the notices. */

/** What a page can ask of the shell around it. */
export type Actions = {
  /** Goes to an address of the factory. `replace` keeps the history entry;
   * `stay` keeps the scroll position and the focus. */
  go: (url: string, options?: { replace?: boolean; stay?: boolean }) => void;
  /** Opens the issue of a link in the sheet over this page. */
  open: (link: HTMLAnchorElement) => void;
  /** Reads the snapshot again, for records that did not load. */
  reload: () => void;
};
export const ActionsContext = createContext<Actions>({
  go: () => {},
  open: () => {},
  reload: () => {},
});
export const useActions = () => useContext(ActionsContext);

/* The installed HoverCard types mark its optional surface props as required
 * (a gap in Astryx 0.7.17). This is the component with the documented props. */
const HoverCard = AstryxHoverCard as unknown as (
  props: Omit<HoverCardProps, "className" | "style"> & { className?: string },
) => ReactNode;

export const withheldMessage =
  "This turn was withheld because it matched the secret scan.";

export function NotAvailable({ label }: { label: string }) {
  return (
    <p className="unavailable" role="status">
      {label} not available.
    </p>
  );
}
/** One line for records that did not load, with a way to read them again.
 * A page shows it once, however many records it stands for. */
export function LoadNotice({ children }: { children: ReactNode }) {
  const { reload } = useActions();
  return (
    <div className="unavailable load-notice" role="status">
      <p>{children}</p>
      <Button
        label="Try again"
        size="sm"
        variant="secondary"
        onClick={reload}
      />
    </div>
  );
}
export function Status({ state }: { state: State }) {
  return <KitState state={kitStates[state]} />;
}
/** Drawn marks, so they follow the text colour in both schemes. */
export function Arrow({ to }: { to: "right" | "left" | "out" | "down" }) {
  const shapes = {
    out: "M6 3.5h6.5V10M12.5 3.5 4 12",
    right: "M2.5 8h11M9 3.5 13.5 8 9 12.5",
    left: "M13.5 8h-11M7 3.5 2.5 8 7 12.5",
    down: "M8 2.5v11M3.5 9 8 13.5 12.5 9",
  };
  return (
    <svg className="arrow" viewBox="0 0 16 16" aria-hidden="true">
      <path d={shapes[to]} />
    </svg>
  );
}
/** The way back up: Factory, then the project, then the issue. */
export function Trail({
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
export function SectionHead({
  id,
  title,
  count,
}: {
  id: string;
  title: string;
  count?: number;
}) {
  return (
    <div className="factory-section-head">
      <Heading level={2} id={id}>
        {title}
      </Heading>
      {count !== undefined && <p className="count">{count}</p>}
    </div>
  );
}
/** Issue rows: the key, the title, then the state and one fact. The whole
 * row opens the issue. The row the reader last opened is marked, so a
 * return to the list shows where they were. */
export function Rows({
  id,
  entries,
  snapshot,
  showGoal = false,
  showState = true,
  fact,
}: {
  id?: string;
  entries: readonly Entry[];
  snapshot?: Snapshot;
  showGoal?: boolean;
  showState?: boolean;
  fact?: (entry: Entry) => ReactNode;
}) {
  const selected = recall().select;
  return (
    <ul className="records" id={id}>
      {entries.map((entry) => {
        const extra = fact?.(entry);
        const state = showState && entry.state;
        return (
          <li
            key={entry.issueKey}
            data-select={entry.issueKey}
            data-current={selected === entry.issueKey || undefined}
          >
            <a
              className="record"
              href={paths.issue(entry.issueKey)}
              aria-label={`${entry.issueKey}: ${entry.title ?? "details did not load"}`}
            >
              <span className="key">{entry.issueKey}</span>{" "}
              <span
                className="record-title"
                data-unread={!entry.title || undefined}
              >
                {entry.title ?? "Details did not load"}
              </span>
            </a>
            {(state || extra) && (
              <span className="record-meta">
                {state && <Status state={state} />}
                {extra}
              </span>
            )}
            {showGoal && entry.goalId && (
              <a className="record-parent" href={paths.goal(entry.goalId)}>
                Project:{" "}
                {projectName(
                  entry.goalId,
                  snapshot && lookup(snapshot.goals, entry.goalId)?.title,
                )}
              </a>
            )}
          </li>
        );
      })}
    </ul>
  );
}
/** The count of each state, each a link to the list of that state. */
export function StateKey({
  entries,
  stateHref,
  unreadHref,
}: {
  entries: readonly Entry[];
  stateHref: (state: State) => string;
  unreadHref?: string;
}) {
  const { counts, unread } = tally(entries);
  return (
    <ul className="floor-key">
      {states
        .filter((state) => counts.get(state))
        .map((state) => (
          <li key={state} data-state={state}>
            <a href={stateHref(state)}>
              <strong>{counts.get(state)}</strong> {stateWord(state)}
            </a>
          </li>
        ))}
      {unread > 0 && (
        <li data-state="unread">
          {unreadHref ? (
            <a href={unreadHref}>
              <strong>{unread}</strong> Did not load
            </a>
          ) : (
            <span>
              <strong>{unread}</strong> Did not load
            </span>
          )}
        </li>
      )}
    </ul>
  );
}
/** The floor fills top to bottom, then left to right, as a calendar does,
 * so time runs the way a reader reads and the newest work is on the right.
 * The row count is the fewest rows that keep every column on screen. */
function useColumnRows(count: number) {
  const grid = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = grid.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const fit = () => {
      // The stylesheet gives the size a square aims for, as the grid's
      // font size: the grid holds no text. The squares then share the whole
      // width, so the floor ends on its column's edge.
      const computed = getComputedStyle(element);
      const size = parseFloat(computed.fontSize) || 14;
      const gap = parseFloat(computed.columnGap) || 0;
      if (!element.clientWidth) return;
      const columns = Math.max(
        1,
        Math.floor((element.clientWidth + gap) / (size + gap)),
      );
      // Custom properties, set through the CSSOM: the site policy allows it.
      element.style.setProperty("--floor-columns", String(columns));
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
/** The floor: one square for each issue, in key order, marked by state. It
 * is a picture of the work, not the way into it: the squares are a pointer
 * shortcut outside the tab order, and a touch does not open them. Each
 * count in the key under it is a link to the list of that state, so every
 * reader reaches every issue. */
export function Floor({
  entries,
  stateHref,
  unreadHref,
}: {
  entries: readonly Entry[];
  stateHref: (state: State) => string;
  unreadHref?: string;
}) {
  const grid = useColumnRows(entries.length);
  if (!entries.length) return null;
  return (
    <div className="floor">
      <div className="floor-grid" aria-hidden="true" ref={grid}>
        {entries.map(({ issueKey, title, state }) => (
          // A card beside the square names its issue under a pointer.
          <HoverCard
            key={issueKey}
            label={issueKey}
            delay={80}
            hideDelay={60}
            focusTrigger="never"
            hasHoverIndication={false}
            content={
              <div className="floor-card">
                <span className="key">{issueKey}</span>
                <span className="floor-card-title">
                  {title ?? "Details did not load"}
                </span>
                {state && <Status state={state} />}
              </div>
            }
          >
            <a
              href={paths.issue(issueKey)}
              tabIndex={-1}
              data-key={issueKey}
              data-state={state}
            />
          </HoverCard>
        ))}
      </div>
      <p className="floor-readout">
        One square for each issue, oldest first. A count opens its list.
      </p>
      <StateKey
        entries={entries}
        stateHref={stateHref}
        unreadHref={unreadHref}
      />
    </div>
  );
}
export function Progress({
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

/** The sessions of an issue in the order they started. A page names a
 * session by its place in this order, not by its generated id. */
export function sessionOrder(issue: Issue): string[] {
  const order: string[] = [];
  for (const event of [...issue.timeline].sort(
    (a, b) => Date.parse(a.at) - Date.parse(b.at),
  ))
    if (event.kind === "session" && !order.includes(event.sessionId))
      order.push(event.sessionId);
  return order;
}
/** One link of a pager, to the issue or the session before or after. */
export function PagerLink({
  rel,
  href,
  label,
  name,
  children,
}: {
  rel: "prev" | "next";
  href?: string;
  /** "Previous issue", "Next session". */
  label: string;
  /** The words a screen reader hears after the label. */
  name?: string;
  children?: ReactNode;
}) {
  if (!href) return <span className="pager-none" />;
  return (
    <a
      href={href}
      rel={rel}
      aria-label={name ? `${label}, ${name}` : label}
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
        {label}
        {rel === "next" && (
          <Kbd className="pager-key" keys="right" aria-hidden="true" />
        )}
        {rel === "next" && <Arrow to="right" />}
      </span>
      {children && <span className="pager-title">{children}</span>}
    </a>
  );
}
