import { Fragment } from "react";

/** One line of rustdoc: `code`, [`links to code`] and [links](address). */
export function Inline({ text }: { text: string }) {
  const parts = text.split(/(\[?`[^`]+`\]?|\[[^\]]+\]\(https?:[^)]+\))/);
  return parts.map((part, index) => {
    const code = /^\[?`([^`]+)`\]?$/.exec(part);
    if (code) return <code key={index}>{code[1]}</code>;
    const link = /^\[([^\]]+)\]\((.+)\)$/.exec(part);
    if (link)
      return (
        <a key={index} href={link[2]}>
          {link[1]}
        </a>
      );
    return <Fragment key={index}>{part}</Fragment>;
  });
}

/** The paragraphs and headings of a rustdoc comment. */
export function Prose({ text }: { text: string }) {
  return text.split(/\n\s*\n/).map((block, index) => {
    const heading = /^#+ (.+)$/.exec(block);
    return (
      <p key={index}>
        {heading ? <strong>{heading[1]}</strong> : <Inline text={block} />}
      </p>
    );
  });
}
