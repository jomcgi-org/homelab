/** One line of links to the parts of a long view. */
export function Contents({
  parts,
}: {
  parts: readonly (readonly [href: string, title: string])[];
}) {
  return (
    <nav aria-label="On this page" className="contents">
      <span>Jump to:</span>
      <ul>
        {parts.map(([href, title]) => (
          <li key={href}>
            <a href={href}>{title}</a>
          </li>
        ))}
      </ul>
    </nav>
  );
}
