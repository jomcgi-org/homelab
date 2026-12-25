import type { ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";

/** A name and its value: text, one link or one `time` element. */
export interface Fact {
  name: string;
  value: ReactNode;
}

/** Source, metric, as-of date and author, once for the page. */
export function Foot({
  facts,
  ...root
}: { facts: readonly Fact[] } & RootProps) {
  return (
    <footer {...rootProps("foot", root)}>
      <dl className="prov">
        {facts.map(({ name, value }, i) => (
          <div key={i}>
            <dt>{name}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
    </footer>
  );
}
