import type { ReactNode } from "react";
import type { Fact } from "./Foot.tsx";
import { type RootProps, rootProps } from "./root.ts";

/** The head of a story: its name, its claim, a comment and its facts. */
export function Hero({
  kicker,
  title,
  lede,
  facts,
  ...root
}: {
  kicker: { name: ReactNode; note: ReactNode };
  /** The claim, with its key numbers in a `Mark`. */
  title: ReactNode;
  lede: ReactNode;
  facts: readonly Fact[];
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
    </header>
  );
}
