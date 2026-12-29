import type { ReactNode } from "react";

const SHAPES = {
  good: "M2 8a6 6 0 1 0 12 0A6 6 0 1 0 2 8M5 8.2l2.1 2.1L11 6.2",
  warn: "M8 1.8 15 14H1ZM8 6v4M8 11.4v1",
  bad: "M5.2 1.5h5.6l3.7 3.7v5.6l-3.7 3.7H5.2l-3.7-3.7V5.2ZM8 4.4v4.4M8 10.4v1.2",
};

/** A state: a shape, a word and a colour. The colour is never alone. */
export function Status({
  kind,
  children,
}: {
  kind: keyof typeof SHAPES;
  children: ReactNode;
}) {
  return (
    <span className={`status status-${kind}`}>
      <svg viewBox="0 0 16 16" aria-hidden="true">
        <path d={SHAPES[kind]} />
      </svg>
      <span>{children}</span>
    </span>
  );
}
