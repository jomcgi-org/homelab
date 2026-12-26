import { renderToString } from "react-dom/server";
import { neutralTheme } from "@astryxdesign/theme-neutral/built";
import { PAGES } from "./pages";
import { Root } from "./root";

/** The marker in each HTML entry that build.mjs replaces with the page. */
export const MARK = "<!--ssr-->";

/** The name of the theme. The colours of the site are rules on an element with
 * this name, and `body` is outside the page. The script writes the name on the
 * root element too late for the first paint, so build.mjs writes it there. */
export const THEME = neutralTheme.name;

/** A registered page's HTML, rendered in the same tree the browser hydrates. */
export function render(entry: string): string {
  const Page = PAGES[entry];
  if (!Page) throw new Error(`no page is registered for ${entry}`);
  return renderToString(
    <Root>
      <Page />
    </Root>,
  );
}
