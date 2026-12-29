import type { ReactNode } from "react";

/** A part of a view that is closed at first. A link to its id opens it. */
export function Disclosure({
  id,
  title,
  open,
  children,
}: {
  id: string;
  title: string;
  open?: boolean;
  children: ReactNode;
}) {
  return (
    <details id={id} tabIndex={-1} className="part" open={open}>
      <summary>
        <h2 id={`${id}-title`}>{title}</h2>
      </summary>
      <div className="part-body">{children}</div>
    </details>
  );
}
