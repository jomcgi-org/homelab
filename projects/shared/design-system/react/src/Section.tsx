import type { ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";

interface Head {
  title: ReactNode;
  id?: string;
  /** The note at the end of the head line. */
  fact?: ReactNode;
}

/** The head line of a chapter. Its child stands at the end of the line. */
export const SectionHead = ({
  title,
  id,
  fact,
  children,
}: Head & { children?: ReactNode }) => (
  <div className="section-head">
    <h2 id={id} tabIndex={id === undefined ? undefined : -1}>
      {title}
    </h2>
    {fact !== undefined && <span className="head-fact">{fact}</span>}
    {children}
  </div>
);

/** A chapter with its head line. A link to its `id` goes to its name, which takes
 * the focus. */
export function Section({
  title,
  id,
  fact,
  children,
  ...root
}: Head & { children?: ReactNode } & RootProps) {
  return (
    <section {...rootProps("section", root)}>
      <SectionHead {...{ title, id, fact }} />
      <div className="section-body">{children}</div>
    </section>
  );
}
