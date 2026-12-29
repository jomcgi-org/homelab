import { useEffect, useRef, type ReactNode } from "react";
import { GROUPS, hrefFor, sectionsIn } from "./sections";
import "./astryx-layer-rules.css";
import "./astryx-highlight-styles.css";

/** A group with this many links or more folds into one menu. */
const MENU_FROM = 3;

/* The menu is a native <details>: every link is in the HTML and it opens
 * with no script. Script only adds closing on Escape or an outside press. */
function Menu({
  label,
  current,
  children,
  className = "",
}: {
  label: string;
  current: boolean;
  children: ReactNode;
  className?: string;
}) {
  const menu = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    const close = (event: Event) => {
      const details = menu.current;
      if (!details?.open) return;
      if (event instanceof KeyboardEvent) {
        if (event.key !== "Escape") return;
        // The press closes the menu and does nothing else on the page.
        event.preventDefault();
        details.querySelector("summary")?.focus();
      } else if (details.contains(event.target as Node)) return;
      details.open = false;
    };
    document.addEventListener("pointerdown", close);
    document.addEventListener("keydown", close);
    return () => {
      document.removeEventListener("pointerdown", close);
      document.removeEventListener("keydown", close);
    };
  }, []);
  return (
    <details className={`site-menu ${className}`.trim()} ref={menu}>
      <summary data-current={current || undefined}>{label}</summary>
      <ul>{children}</ul>
    </details>
  );
}

/** `current` is the section path the page belongs to (`/hikes`). Its link
 * is marked, and so is the menu that holds it. A page with no `header` has a
 * nav of its own (the home page). */
export function Shell({
  children,
  current,
  header = true,
}: {
  children: ReactNode;
  current?: string;
  header?: boolean;
}) {
  const link = (section: ReturnType<typeof sectionsIn>[number]) => (
    <li key={section.path}>
      <a
        href={hrefFor(section)}
        aria-current={section.path === current ? "page" : undefined}
      >
        {section.name}
      </a>
    </li>
  );
  const all = GROUPS.flatMap((group) => sectionsIn(group));
  return (
    <div className="site">
      {/* Astryx adds its layer and code colour rules in style elements,
       * which the site policy style-src 'self' blocks. The two files above
       * hold the same rules, and these marks tell Astryx not to add them. */}
      <span id="astryx-layer-slide-rules" hidden />
      <span data-astryx-highlight-styles="" hidden />
      {header && (
        <header className="site-header">
          <a className="site-brand" href="/">
            jomcgi.dev
          </a>
          <nav aria-label="Site">
            <ul className="site-nav">
              {GROUPS.map((group) => {
                const sections = sectionsIn(group);
                const links = sections.map(link);
                return links.length >= MENU_FROM ? (
                  <li key={group} className="site-wide">
                    <Menu
                      label={group}
                      current={sections.some(({ path }) => path === current)}
                    >
                      {links}
                    </Menu>
                  </li>
                ) : (
                  links.map((item) => (
                    <li key={item.key} className="site-wide">
                      {item.props.children}
                    </li>
                  ))
                );
              })}
              {/* A phone shows one Menu that holds every link, so the header
               * stays one row. A wide screen shows the links themselves. */}
              <li className="site-narrow">
                <Menu
                  label="Menu"
                  // It holds every page, so a mark on it would say nothing.
                  // The current link inside it is marked.
                  current={false}
                  className="site-menu-all"
                >
                  {all.map(link)}
                </Menu>
              </li>
            </ul>
          </nav>
        </header>
      )}
      <main className="site-main">{children}</main>
    </div>
  );
}
