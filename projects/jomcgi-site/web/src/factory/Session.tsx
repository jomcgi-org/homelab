import { Heading } from "@astryxdesign/core/Heading";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import { useLayoutEffect, useRef } from "react";
import type {
  Session,
  Turn,
} from "../../../../factory-storyboard/schema/types";
import { Prose } from "../components/Prose";
import {
  formatClock,
  formatDay,
  lookup,
  paths,
  sessionLabel,
  type Snapshot,
} from "./data";
import {
  Arrow,
  PagerLink,
  sessionOrder,
  Status,
  Trail,
  withheldMessage,
} from "./parts";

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

/** One session on its own page: a reading column of turns, with the way
 * back to its issue, the sessions before and after, and a jump to each
 * turn kept beside it. */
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
  const row = useRef<HTMLOListElement>(null);
  // On a narrow page the turns are one row that moves sideways. The number of
  // the current turn comes to the middle when it is not in view. Only the row
  // moves: the way to the turn itself belongs to the page.
  useLayoutEffect(() => {
    const list = row.current;
    const number = list?.querySelector("[aria-current]");
    if (!list || !number) return;
    const view = list.getBoundingClientRect();
    const { left, right, width } = number.getBoundingClientRect();
    if (left < view.left || right > view.right)
      list.scrollLeft += left + width / 2 - view.left - view.width / 2;
  }, [current]);
  const tools = turns.some((turn) => !turn.withheld && turn.toolCalls.length);
  // The session's place among its issue's sessions names it. Its generated
  // id is a detail.
  const issue = snapshot && lookup(snapshot.issues, session.issueKey);
  const order = issue ? sessionOrder(issue) : [];
  const at = order.indexOf(session.id);
  const name =
    at >= 0 ? `Session ${at + 1}` : `Session ${sessionLabel(session.id)}`;
  const other = (index: number, rel: "prev" | "next") => (
    <PagerLink
      rel={rel}
      href={order[index] && paths.session(order[index])}
      label={rel === "prev" ? "Previous session" : "Next session"}
      name={`Session ${index + 1} of ${session.issueKey}`}
    >
      Session {index + 1}
    </PagerLink>
  );
  const last = turns.at(-1);
  return (
    <div className="record-page">
      <Trail
        snapshot={snapshot}
        goalId={session.goalId}
        issueKey={session.issueKey}
        current={name}
      />
      <header
        className="factory-lead record-lead"
        data-title={`${name} · ${session.issueKey}`}
      >
        <Heading level={1}>
          {name}: {session.title}
        </Heading>
        <p className="facts">
          <Status state={session.state} />{" "}
          <span>
            {turns.length === 1 ? "One turn" : `${turns.length} turns`}
            {turns[0] && ` on ${formatDay(turns[0].at)}`}.
            {tools && " Tool calls open on request."}
          </span>
        </p>
      </header>
      <nav
        className="context pager"
        aria-label={`Sessions of ${session.issueKey}`}
      >
        <p className="context-back">
          {/* The issue opens at this session's row (factory-page.tsx). */}
          <a
            href={paths.issue(session.issueKey)}
            data-return={`session-${session.id}`}
          >
            <Arrow to="left" />
            {session.issueKey}
          </a>
          {at >= 0 && order.length > 1 && (
            <span className="context-place">
              {at + 1} of {order.length} sessions
            </span>
          )}
        </p>
        {at >= 0 && order.length > 1 && (
          <div className="context-moves">
            {other(at - 1, "prev")}
            {other(at + 1, "next")}
          </div>
        )}
        {turns.length > 1 && (
          <div className="turn-index">
            <ol className="turns" aria-label="Turns" ref={row}>
              {turns.map(({ number }) => (
                <li key={number}>
                  <a
                    href={`#turn-${number}`}
                    aria-current={
                      current === `turn-${number}` ? "location" : undefined
                    }
                  >
                    <VisuallyHidden>Turn </VisuallyHidden>
                    {number}
                  </a>
                </li>
              ))}
            </ol>
            {last && turns.length > 3 && (
              <a className="turn-latest" href={`#turn-${last.number}`}>
                Last turn
                <Arrow to="down" />
              </a>
            )}
          </div>
        )}
      </nav>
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
    </div>
  );
}
