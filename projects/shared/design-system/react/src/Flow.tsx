import type { ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";

/** One part of the system in a flow. */
export interface FlowNode {
  /** Its number in the `Key` under the flow. */
  no?: number;
  name: ReactNode;
  /** A few words. The note of the focal node says why it matters. */
  note?: ReactNode;
  /** The node that the claim is about, or one that is not there yet. */
  role?: "focal" | "future";
}

/** The way from one node to the next. */
export interface FlowEdge {
  /** What the first node does to the next one, such as "opens". */
  verb: string;
}

/** A boundary, such as a sandbox, with nodes and edges of its own. */
export interface FlowGroup {
  label: string;
  parts: FlowPath<FlowNode>;
}

/** The most nodes of a flow. */
type Most = 12;
/** A list that starts with a stop, and has an edge before each later one. */
type Path<
  Stop,
  List extends readonly unknown[] = readonly [Stop],
  Count extends readonly unknown[] = [Stop],
> = Count["length"] extends Most
  ? List
  : List | Path<Stop, readonly [...List, FlowEdge, Stop], [...Count, Stop]>;

/** The nodes of a flow, from the first to the last, with an edge between two of
 * them. A stop is a node or a group. */
export type FlowPath<Stop = FlowNode | FlowGroup> = Path<Stop>;

type Step = FlowNode | FlowEdge | FlowGroup;

const Steps = ({ parts }: { parts: readonly Step[] }) =>
  parts.map((part, i) => {
    if ("verb" in part)
      return (
        <li key={i} className="edge">
          <span>{part.verb}</span>
        </li>
      );
    if ("parts" in part)
      return (
        <li key={i} className="group" aria-label={part.label}>
          <ol>
            <Steps parts={part.parts} />
          </ol>
        </li>
      );
    const { no, name, note, role } = part;
    return (
      <li key={i} className="node" data-role={role}>
        {no !== undefined && <span className="node-no">{no}</span>}
        <span className="node-name">{name}</span>
        {note !== undefined && <span className="node-note">{note}</span>}
      </li>
    );
  });

/** A path through a system: its parts, and what each one does to the next. It
 * stands in a `Figure`, with its `Key` under it. */
export function Flow({ parts, ...root }: { parts: FlowPath } & RootProps) {
  return (
    <ol {...rootProps("flow", root)}>
      <Steps parts={parts} />
    </ol>
  );
}
