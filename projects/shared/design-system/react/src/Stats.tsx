import type { ReactNode } from "react";
import { useCount } from "./count.ts";
import { type RootProps, rootProps } from "./root.ts";

/** A key number: its name, its value and how it changed. */
export interface Stat {
  name: ReactNode;
  /** At most nine characters, or seven for the lead. It never breaks. */
  value: string;
  delta?: ReactNode;
}

/** The first number can be the lead of the claim. */
export type LeadStat = Stat & { lead?: boolean };

/** A number of the row. At Plotted its digits roll once. */
function Value({ place, children }: { place: number; children: string }) {
  return (
    <dd className="value" ref={useCount<HTMLElement>(place)}>
      {children}
    </dd>
  );
}

/** Two to four key numbers. */
export function Stats({
  numbers,
  ...root
}: {
  numbers: readonly [first: LeadStat, second: Stat, third?: Stat, last?: Stat];
} & RootProps) {
  const all: readonly (LeadStat | undefined)[] = numbers;
  return (
    <dl {...rootProps("stats", root)}>
      {all.map(
        (stat, i) =>
          stat && (
            <div key={i} className={stat.lead ? "stat lead" : "stat"}>
              <dt>{stat.name}</dt>
              <Value place={i}>{stat.value}</Value>
              {stat.delta !== undefined && (
                <dd className="delta">{stat.delta}</dd>
              )}
            </div>
          ),
      )}
    </dl>
  );
}
