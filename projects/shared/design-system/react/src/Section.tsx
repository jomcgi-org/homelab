import type { ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";

/** A chapter with its head line. A link to its `id` goes to it. */
export function Section({
  title,
  fact,
  children,
  ...root
}: {
  title: ReactNode;
  /** The note at the end of the head line. */
  fact?: ReactNode;
  children?: ReactNode;
} & RootProps) {
  return (
    <section {...rootProps("section", root)}>
      <div className="section-head">
        <h2>{title}</h2>
        {fact !== undefined && <span className="head-fact">{fact}</span>}
      </div>
      <div className="section-body">{children}</div>
    </section>
  );
}
