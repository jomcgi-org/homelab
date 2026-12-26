import { useEffect, useRef } from "react";
import type { Post } from "./blog-types";

/** The page is wide enough for the open list (blog.css has the same width). */
const WIDE = "(min-width: 48rem)";

/** The list of the sections of a post. It is a fold that is closed at the start.
 * On a wide page it is open, and the sheet shows it there with no script too. */
export function Sections({ toc }: { toc: Post["toc"] }) {
  const fold = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    const wide = window.matchMedia?.(WIDE);
    if (!wide) return;
    const follow = () => {
      if (fold.current) fold.current.open = wide.matches;
    };
    // On a phone a reader can open the fold before the script comes.
    if (wide.matches) follow();
    wide.addEventListener("change", follow);
    return () => wide.removeEventListener("change", follow);
  }, []);
  return (
    <nav className="post-sections" aria-label="Sections">
      <details ref={fold} suppressHydrationWarning>
        <summary>Sections</summary>
        <ol>
          {toc.map(({ id, depth, text }) => (
            <li
              key={id}
              className={depth === 3 ? "blog-subsection" : undefined}
            >
              <a href={`#${id}`}>{text}</a>
            </li>
          ))}
        </ol>
      </details>
    </nav>
  );
}
