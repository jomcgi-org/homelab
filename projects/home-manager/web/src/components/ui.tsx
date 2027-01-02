import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { api, type Task } from "../api";
import { nextSaturday, urgencyNames } from "../format";
import { useStore } from "../store";

/** A side panel on a wide screen, and the whole screen on a phone. */
export function Sheet({
  title,
  onClose,
  light = false,
  children,
}: {
  title: string;
  onClose: () => void;
  /** A press outside closes it. Leave this off when that could lose input. */
  light?: boolean;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  useEffect(() => {
    const dialog = ref.current;
    if (dialog && !dialog.open) dialog.showModal();
    return () => dialog?.close();
  }, []);
  return (
    <dialog
      ref={ref}
      className="sheet"
      aria-labelledby={titleId}
      onCancel={(event) => {
        event.preventDefault();
        onClose();
      }}
      onClick={(event) => {
        if (light && event.target === ref.current) onClose();
      }}
    >
      <div className="sheet-body">
        <header>
          <h2 id={titleId}>{title}</h2>
          <button type="button" className="quiet" onClick={onClose}>
            Close
          </button>
        </header>
        {children}
      </div>
    </dialog>
  );
}

/** One choice from a few. */
export function Segmented<T extends string>({
  label,
  options,
  value,
  onChange,
}: {
  label: string;
  options: readonly { value: T; name: string }[];
  value: T;
  onChange: (value: T) => void;
}) {
  return (
    <div className="segmented" role="group" aria-label={label}>
      <span className="segmented-label" aria-hidden="true">
        {label}
      </span>
      <div>
        {options.map((option) => (
          <button
            key={option.value}
            type="button"
            aria-pressed={option.value === value}
            onClick={() => onChange(option.value)}
          >
            {option.name}
          </button>
        ))}
      </div>
    </div>
  );
}

/** The width of an element in px, so that a drawing keeps its text size. */
export function useWidth(fallback: number) {
  const ref = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(fallback);
  useEffect(() => {
    const element = ref.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => {
      const next = Math.floor(entries[0]?.contentRect.width ?? 0);
      if (next > 0) setWidth(next);
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return [ref, width] as const;
}

/** Four steps and a word. Only the urgent one takes the focal hue. */
export function UrgencyMark({ urgency }: { urgency: number }) {
  return (
    <span className="urgency">
      <svg
        viewBox="0 0 18 14"
        width="18"
        height="14"
        aria-hidden="true"
        className={urgency === 4 ? "urgent" : undefined}
      >
        {[1, 2, 3, 4].map((step) => (
          <rect
            key={step}
            x={(step - 1) * 4.5 + 0.5}
            y={13.5 - step * 3.2}
            width="3"
            height={step * 3.2}
            className={step <= urgency ? "on" : "off"}
          />
        ))}
      </svg>
      {urgencyNames[urgency]}
    </span>
  );
}

export function SnoozeButtons({ task }: { task: Task }) {
  const { run } = useStore();
  const snooze = (to: { days: number } | { until: string }, words: string) =>
    void run(() => api.snooze(task.id, to), `Snoozed “${task.title}” ${words}`);
  return (
    <div className="snooze" role="group" aria-label={`Snooze ${task.title}`}>
      <button
        type="button"
        aria-label="+1d, snooze for 1 day"
        onClick={() => snooze({ days: 1 }, "for 1 day")}
      >
        +1d
      </button>
      <button
        type="button"
        aria-label="+3d, snooze for 3 days"
        onClick={() => snooze({ days: 3 }, "for 3 days")}
      >
        +3d
      </button>
      <button
        type="button"
        aria-label="Next weekend, snooze"
        onClick={() => snooze({ until: nextSaturday() }, "to next weekend")}
      >
        Next weekend
      </button>
    </div>
  );
}
