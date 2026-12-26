import type { ReactNode } from "react";

/** A note that stands out of the text. Its title is the word for its tone, such
 * as Warning, so the colour never says it alone. */
export function Callout({
  tone,
  title,
  children,
}: {
  tone: "note" | "good" | "warn" | "bad";
  title: string;
  /** The words of one paragraph. */
  children: ReactNode;
}) {
  return (
    <aside className="callout" data-tone={tone}>
      <strong className="callout-title">{title}</strong>
      <p>{children}</p>
    </aside>
  );
}
