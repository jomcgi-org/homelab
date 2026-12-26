import type { ReactNode } from "react";
import type { Fact } from "./Foot.tsx";
import { type RootProps, rootProps } from "./root.ts";

/** A way on from the head of a story. */
export interface Action {
  name: ReactNode;
  href: string;
}

/** The head of a story: its name, its claim, a comment, its facts and the ways
 * on. */
export function Hero({
  kicker,
  title,
  lede,
  facts,
  actions,
  ...root
}: {
  kicker: { name: ReactNode; note: ReactNode };
  /** The claim, with its key numbers in a `Mark`. */
  title: ReactNode;
  lede: ReactNode;
  facts: readonly Fact[];
  /** The first one is the main button, and each other one is a link. */
  actions?: readonly [main: Action, link?: Action, last?: Action];
} & RootProps) {
  return (
    <header {...rootProps("hero", root)}>
      <p className="kicker">
        <span className="kicker-name">{kicker.name}</span>
        <span className="kicker-rev">{kicker.note}</span>
      </p>
      <h1>{title}</h1>
      <p className="lede">{lede}</p>
      <dl className="meta">
        {facts.map(({ name, value }, i) => (
          <div key={i}>
            <dt>{name}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
      {actions && (
        <div className="actions">
          {actions.map(
            (action, i) =>
              action && (
                <a
                  key={i}
                  className={i ? undefined : "btn primary"}
                  href={action.href}
                >
                  {action.name}
                </a>
              ),
          )}
        </div>
      )}
    </header>
  );
}
