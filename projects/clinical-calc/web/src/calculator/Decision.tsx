import { useEffect, useRef, type ReactNode } from "react";

/**
 * One question about work that a step removes, in the place of that step. The
 * focus starts on the answer that keeps the work.
 */
export function Decision({
  title,
  children,
  keep,
  confirm,
  onKeep,
  onConfirm,
}: {
  title: string;
  children: ReactNode;
  keep: string;
  confirm: string;
  onKeep: () => void;
  onConfirm: () => void;
}) {
  const first = useRef<HTMLButtonElement>(null);
  useEffect(() => first.current?.focus(), []);
  return (
    <div
      className="decision"
      role="group"
      aria-labelledby="decision-title"
      aria-describedby="decision-text"
      onKeyDown={(event) => {
        if (event.key === "Escape") onKeep();
      }}
    >
      <p id="decision-title" className="decision-title">
        {title}
      </p>
      <p id="decision-text">{children}</p>
      <div className="actions">
        <button ref={first} id="decision-keep" type="button" onClick={onKeep}>
          {keep}
        </button>
        <button type="button" className="destructive" onClick={onConfirm}>
          {confirm}
        </button>
      </div>
    </div>
  );
}
