import type { ReactNode } from "react";

/** A table that scrolls in its own box, when a large text makes it wide. */
export function Scroll({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <div className="scroll" role="region" aria-label={label} tabIndex={0}>
      {children}
    </div>
  );
}
