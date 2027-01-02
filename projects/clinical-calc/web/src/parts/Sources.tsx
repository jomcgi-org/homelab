import type { Calculator } from "../wasm/types";

/** The publications behind the rules of a calculator. */
export function Sources({ calculator }: { calculator: Calculator }) {
  return (
    <ul className="sources">
      {calculator.references.map(({ url, title, publisher }) => (
        <li key={url}>
          <a href={url} rel="noreferrer">
            {title}
          </a>
          , {publisher}
        </li>
      ))}
    </ul>
  );
}
