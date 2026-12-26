import {
  useEffect,
  useLayoutEffect,
  useRef,
  type MouseEventHandler,
} from "react";
import { Sheet } from "@homelab/design-system-react";
import { lookup, paths, projectName, type Entry, type Snapshot } from "./data";
import {
  entrySentence,
  IssueContent,
  IssueNotice,
  issueSentence,
} from "./Issue";
import { FrameProvider, sheetFrame, sheetMemory } from "./memory";
import { onSwipe } from "./moves";
import { RecordLinks } from "./Pages";
import { kitStates } from "./states";

/** The sheet with an issue over the page of the reader. Its words are those of
 * the issue's own page (Issue.tsx). It lies beside the page and not in it, so
 * the rules of the page do not reach the parts of the sheet. */
export function IssueSheet({
  entry,
  hash,
  snapshot,
  origin,
  cut,
  arrival,
  back,
  previous,
  next,
  onMove,
  onClose,
  onClick,
}: {
  /** The issue that is open. */
  entry?: Entry;
  /** The fragment of the address, which can name a review round. */
  hash?: string;
  snapshot: Snapshot;
  /** The row or the link that the sheet grows from. */
  origin: Element | null;
  /** True when the page came with the sheet: then it opens at once. */
  cut: boolean;
  /** A new object for each visit. `restore` returns to the place in the sheet
   * that the reader left. */
  arrival: { restore?: boolean };
  back: string;
  previous?: string;
  next?: string;
  onMove: (issueKey: string) => void;
  onClose: () => void;
  onClick: MouseEventHandler;
}) {
  const host = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const moves = useRef({ previous, next, onMove });
  useLayoutEffect(() => {
    moves.current = { previous, next, onMove };
  });
  useEffect(
    () =>
      onSwipe(host.current!, (move) => {
        const { previous, next, onMove } = moves.current;
        const key = move === "next" ? next : previous;
        if (key) onMove(key);
      }),
    [],
  );

  const key = entry?.issueKey;
  const issue = key === undefined ? undefined : lookup(snapshot.issues, key);
  const words = entry && (issue ? issueSentence(issue) : entrySentence(entry));
  const { goals } = snapshot;
  const project =
    entry?.goalId &&
    Object.keys(goals).length > 1 &&
    `Project: ${projectName(entry.goalId, lookup(goals, entry.goalId)?.title)}.`;
  const placed = useRef<object>(null);
  useLayoutEffect(() => {
    if (!issue || placed.current === arrival) return;
    placed.current = arrival;
    const view = content.current?.closest(".sheet-view");
    if (!view) return;
    if (arrival.restore) {
      const { y = 0, left } = sheetMemory.recall();
      view.scrollTop = y;
      [...view.querySelectorAll("a")]
        .find((link) => link.getAttribute("href") === left)
        ?.focus({ preventScroll: true });
    } else if (hash) {
      const target = document.getElementById(sheetFrame.idOf(hash));
      target?.focus({ preventScroll: true });
      target?.scrollIntoView?.();
    }
  }, [arrival, hash, issue]);

  return (
    <div
      className="issue-over"
      data-motion={cut ? undefined : "quiet"}
      onClick={onClick}
      ref={host}
    >
      <Sheet
        open={entry !== undefined}
        onClose={onClose}
        origin={origin}
        state={entry?.state ? kitStates[entry.state] : "queued"}
        id={key ?? ""}
        title={entry?.title}
        facts={entry && [words, project].filter(Boolean).join(" ")}
        back={back}
        onPrevious={previous ? () => onMove(previous) : undefined}
        onNext={next ? () => onMove(next) : undefined}
      >
        {key !== undefined && (
          <FrameProvider value={sheetFrame}>
            <RecordLinks snapshot={snapshot} path={paths.issue(key)}>
              <div className="site-main" ref={content}>
                <div className="factory issue-sheet" key={key}>
                  {issue ? (
                    <IssueContent
                      issue={issue}
                      snapshot={snapshot}
                      current={hash}
                    />
                  ) : issue === null ? (
                    <IssueNotice issueKey={key} />
                  ) : (
                    <div className="pending" role="status" aria-label="Loading">
                      <div />
                      <div />
                    </div>
                  )}
                </div>
              </div>
            </RecordLinks>
          </FrameProvider>
        )}
      </Sheet>
    </div>
  );
}
