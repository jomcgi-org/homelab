import type { ReactElement, ReactNode } from "react";
import { useCount } from "./count.ts";
import { useNote } from "./note.ts";
import { type RootProps, rootProps } from "./root.ts";

/** A key number: its name, its value and how it changed. */
export interface Stat {
  name: ReactNode;
  /** At most nine characters, or seven for the lead. It never breaks. A string
   * rolls to its value, and in an element only a `Count` rolls. */
  value: string | ReactElement;
  delta?: ReactNode;
}

/** The first number can be the lead of the claim. */
export type LeadStat = Stat & { lead?: boolean };

/** A number of the row. At Plotted its digits roll once. */
const Value = ({ children }: { children: Stat["value"] }) => (
  <dd className="value" ref={useCount<HTMLElement>()}>
    {children}
  </dd>
);

/** One to four key numbers. In a `Part` whose data did not come, the message
 * stands in their place. */
export function Stats({
  numbers,
  ...root
}: {
  numbers: readonly [first: LeadStat, second?: Stat, third?: Stat, last?: Stat];
} & RootProps) {
  const note = useNote();
  const all: readonly (LeadStat | undefined)[] = numbers;
  return (
    <dl {...rootProps("stats", root)}>
      {all.map(
        (stat, i) =>
          stat && (
            <div key={i} className={stat.lead ? "stat lead" : "stat"}>
              <dt>{stat.name}</dt>
              <Value>{stat.value}</Value>
              {stat.delta !== undefined && (
                <dd className="delta">{stat.delta}</dd>
              )}
            </div>
          ),
      )}
      {note}
    </dl>
  );
}
