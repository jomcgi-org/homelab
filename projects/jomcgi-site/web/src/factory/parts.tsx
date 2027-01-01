import { createContext, useContext, type ReactNode } from "react";
import { BreadcrumbItem, Breadcrumbs } from "@astryxdesign/core/Breadcrumbs";
import { Button } from "@astryxdesign/core/Button";
import { Kbd } from "@astryxdesign/core/Kbd";
import { State as KitState } from "@homelab/design-system-react";
import type { Issue, State } from "../../../../factory-storyboard/schema/types";
import { lookup, paths, projectName, type Snapshot } from "./data";
import { kitStates } from "./states";

/* The pieces the factory pages share: the state mark, the arrows, the
 * breadcrumb and the notices. */

/** What a page can ask of the shell around it. */
export type Actions = {
  /** Goes to an address of the factory. `replace` keeps the history entry;
   * `stay` keeps the scroll position and the focus. */
  go: (url: string, options?: { replace?: boolean; stay?: boolean }) => void;
  /** Opens the issue of a link in the sheet over this page. */
  open: (link: HTMLAnchorElement) => void;
  /** Reads the snapshot again, for records that did not load. */
  reload: () => void;
  /** Reads the record of one issue. Nothing when it does not load. */
  record: (key: string, signal: AbortSignal) => Promise<Issue | null>;
};
export const ActionsContext = createContext<Actions>({
  go: () => {},
  open: () => {},
  reload: () => {},
  record: () => Promise.resolve(null),
});
export const useActions = () => useContext(ActionsContext);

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
/** The way back up: Factory, then the project, then the issue. A run of an
 * experiment has the list of the experiments above it. */
export function Trail({
  snapshot,
  goalId,
  issueKey,
  experiments,
  current,
}: {
  snapshot?: Snapshot;
  goalId?: string;
  issueKey?: string;
  /** The page is under the list of the experiments. */
  experiments?: boolean;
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
        {experiments && (
          <BreadcrumbItem href={paths.experiments} isCurrent={false}>
            Experiments
          </BreadcrumbItem>
        )}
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
