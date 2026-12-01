import type {
  AnchorHTMLAttributes,
  ComponentType,
  ReactNode,
  Ref,
  SVGProps,
} from "react";
import { Icon } from "@astryxdesign/core/Icon";
import { Item } from "@astryxdesign/core/Item";
import "./link-row.css";

/** Item's root as a plain anchor, so the whole row, its mark and its arrow
 * included, is one link. */
function Anchor({
  ref,
  ...props
}: AnchorHTMLAttributes<HTMLAnchorElement> & { ref?: Ref<HTMLAnchorElement> }) {
  return <a ref={ref} {...props} />;
}

/* A record somewhere else, such as a pull request, as one quiet row: a mark,
 * a name, a line of facts, and an arrow that says the link leaves the site.
 * The whole row is the link, and its name ends with "opens in a new tab". */
export function LinkRow({
  href,
  icon,
  label,
  description,
}: {
  href: string;
  /** A glyph that says what kind of record this is. */
  icon: ComponentType<SVGProps<SVGSVGElement>>;
  label: ReactNode;
  description?: ReactNode;
}) {
  return (
    <li className="link-row">
      <Item
        as={Anchor}
        href={href}
        target="_blank"
        rel="noopener noreferrer"
        density="compact"
        align="first-line"
        startContent={<Icon icon={icon} size="sm" color="secondary" />}
        label={label}
        description={description}
        endContent={
          <Icon
            icon="externalLink"
            size="sm"
            color="secondary"
            label="Opens in a new tab"
          />
        }
      />
    </li>
  );
}

/** Rows of LinkRow, under a name for assistive technology. */
export function LinkRows({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <ul className="link-rows" aria-label={label}>
      {children}
    </ul>
  );
}

/** A pull request: two commits on two lines that join. */
export function PullRequestGlyph(props: SVGProps<SVGSVGElement>) {
  return (
    <svg
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
      {...props}
    >
      <circle cx="4" cy="3.5" r="1.75" />
      <circle cx="4" cy="12.5" r="1.75" />
      <circle cx="12" cy="12.5" r="1.75" />
      <path d="M4 5.25v5.5M12 10.75V7a2.5 2.5 0 0 0-2.5-2.5H7.5" />
      <path d="M9 3 7.5 4.5 9 6" />
    </svg>
  );
}
