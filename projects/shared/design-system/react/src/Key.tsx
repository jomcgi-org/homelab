import type { ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";

/** One line of a key. */
export interface KeyRow {
  /** The number of the node in the `Flow`. */
  no: number;
  /** The part and what it does, as a sentence. */
  part: ReactNode;
}

/** The numbers of a `Flow`, each with its part. Only a screen reader gets the
 * head. */
export function Key({
  rows,
  ...root
}: { rows: readonly KeyRow[] } & RootProps) {
  return (
    <table {...rootProps("key", root)}>
      <thead>
        <tr>
          <th scope="col">Key</th>
          <th scope="col">Part</th>
        </tr>
      </thead>
      <tbody>
        {rows.map(({ no, part }) => (
          <tr key={no}>
            <th scope="row">
              <span className="node-no">{no}</span>
            </th>
            <td className="prose">{part}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
