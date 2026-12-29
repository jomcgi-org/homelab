import { PATHS, type View } from "../routes";

/** The links to the parts of a long view. */
export function Contents({
  view,
  parts,
}: {
  view: View;
  parts: readonly (readonly [id: string, title: string])[];
}) {
  return (
    <nav aria-label="On this page" className="contents">
      <ul>
        {parts.map(([id, title]) => (
          <li key={id}>
            <a href={`${PATHS[view]}#${id}`}>{title}</a>
          </li>
        ))}
      </ul>
    </nav>
  );
}
