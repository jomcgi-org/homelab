import {
  createContext,
  isValidElement,
  useContext,
  useMemo,
  type ReactNode,
} from "react";
import { Link } from "@astryxdesign/core/Link";
import {
  Markdown,
  type MarkdownComponents,
  type MarkdownInlinePlugin,
} from "@astryxdesign/core/Markdown";
import { markdownSoftBreaksPlugin } from "@astryxdesign/core/Markdown/plugins";

/* Text that someone else wrote, such as an issue brief or an agent's turn,
 * rendered by Astryx Markdown. The source never becomes HTML. A page sets
 * which addresses may become links; other link text stays as text. */

/** The page's link rules for prose. */
export type ProseLinks = {
  /** The address to link to, or nothing to keep the text. */
  allow: (address: string) => string | undefined;
  /** The short name of a bare address, such as "#12" for a pull request. */
  name?: (href: string) => string | undefined;
  /** A word that names a record, such as an issue key, and its page. */
  reference?: { pattern: RegExp; href: (word: string) => string | undefined };
};
const noLinks: ProseLinks = { allow: () => undefined };
const Links = createContext<ProseLinks>(noLinks);
/** Sets the link rules for all prose below it. */
export const ProseLinksProvider = Links.Provider;

/** One line that holds a JSON object: a record an agent wrote for a tool. */
const recordPattern = /^\s*\{".*\}\s*$/;
const fencePattern = /^\s*(?:```|~~~)/;

/** A record line reads as code, not as a paragraph of punctuation. */
function fenceRecords(text: string): string {
  let fenced = false;
  return text
    .replace(/\r\n?/g, "\n")
    .split("\n")
    .map((line) => {
      if (fencePattern.test(line)) fenced = !fenced;
      return !fenced && recordPattern.test(line)
        ? `\`\`\`json\n${line.trim()}\n\`\`\``
        : line;
    })
    .join("\n");
}

const plugins = [markdownSoftBreaksPlugin] as const;

/** The words of a node, without its markup. */
function textOf(node: ReactNode): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(textOf).join("");
  if (isValidElement<{ children?: ReactNode }>(node))
    return textOf(node.props.children);
  return "";
}
/** True inside a link: its words hold no other link. */
const InLink = createContext(false);
function Reference({ word, href }: { word: string; href?: string }) {
  const inLink = useContext(InLink);
  return href && !inLink ? (
    <Link href={href} type="inherit">
      {word}
    </Link>
  ) : (
    word
  );
}

export function Prose({
  text,
  headingLevel = 3,
}: {
  text: string;
  /** The level of a top-level heading in the text: one below the section. */
  headingLevel?: 2 | 3 | 4 | 5 | 6;
}) {
  const links = useContext(Links);
  const components = useMemo<MarkdownComponents>(
    () => ({
      link: ({ href, children }: { href: string; children: ReactNode }) => {
        const allowed = links.allow(href);
        if (!allowed) return <>{children}</>;
        // A bare address reads as its short name.
        const words = textOf(children);
        const bare = words === href || words === allowed;
        return (
          <Link href={allowed} type="inherit">
            <InLink.Provider value>
              {(bare && links.name?.(allowed)) || children}
            </InLink.Provider>
          </Link>
        );
      },
      // An image would load from an address the text chose: its words stay.
      image: ({ alt }: { alt: string }) => <>{alt}</>,
    }),
    [links],
  );
  const inlinePlugins = useMemo<MarkdownInlinePlugin[]>(() => {
    const reference = links.reference;
    if (!reference) return [];
    return [
      {
        pattern: reference.pattern,
        render: (match, key) => (
          <Reference
            key={key}
            word={match[0]}
            href={reference.href(match[0])}
          />
        ),
      },
    ];
  }, [links]);
  return (
    <Markdown
      className="prose-text"
      headingLevelStart={headingLevel}
      contentWidth="100%"
      autolink="gfm"
      // A line ending in the source is a line ending on the page.
      plugins={plugins}
      components={components}
      inlinePlugins={inlinePlugins}
    >
      {fenceRecords(text)}
    </Markdown>
  );
}
