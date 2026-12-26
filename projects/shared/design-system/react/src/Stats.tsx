import type { ReactNode } from "react";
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
              <dd className="value">{stat.value}</dd>
              {stat.delta !== undefined && (
                <dd className="delta">{stat.delta}</dd>
              )}
            </div>
          ),
      )}
    </dl>
  );
}
