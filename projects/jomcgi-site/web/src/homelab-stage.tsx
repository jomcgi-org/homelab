import type { ReactNode } from "react";
import { STATUS_LABEL, type Status } from "./homelab-data";

const hollow = (
  <rect
    x={0.75}
    y={0.75}
    width={12.5}
    height={12.5}
    fill="none"
    stroke="currentColor"
    strokeWidth={1.5}
  />
);
/** One square for each stage of a project. A stage is no state of work, so it
 * has no mark of the kit. The shapes differ with no colour. */
const marks: Record<Status, ReactNode> = {
  live: <rect width={14} height={14} fill="currentColor" />,
  moving: (
    <>
      {hollow}
      <rect width={7} height={14} fill="currentColor" />
    </>
  ),
  "not-deployed": hollow,
  experiment: (
    <>
      {hollow}
      <circle cx={7} cy={7} r={2.5} fill="currentColor" />
    </>
  ),
  retired: (
    <>
      {hollow}
      <path d="M1 13 13 1" stroke="currentColor" strokeWidth={1.5} />
    </>
  ),
};

/** The stage of a project: its mark and its word. */
export const Stage = ({ status }: { status: Status }) => (
  <>
    <svg
      width={14}
      height={14}
      viewBox="0 0 14 14"
      data-stage={status}
      aria-hidden="true"
    >
      {marks[status]}
    </svg>
    {STATUS_LABEL[status]}
  </>
);
