import { type ReactNode, useEffect, useLayoutEffect, useRef } from "react";
import { type RootProps, rootProps } from "./root.ts";

/** Gives a custom property of the kit a value, or takes it away with "". A
 * content policy can refuse the attribute in the markup of the server, so only
 * a script sets one. */
function give(
  page: HTMLElement | null,
  name: "--sheet" | "--arrive",
  value: string,
) {
  const look = page?.style;
  look?.setProperty(name, value);
}

/** The page shell. The numbers of its sections start with the letter of the
 * sheet, such as A1. */
export function Page({
  as: Root = "div",
  sheet = "A",
  motion,
  children,
  ...root
}: {
  /** An app has its own `main`, so the page is a `div`. */
  as?: "div" | "main";
  /** One letter. */
  sheet?: string;
  /** The motion level of the kit. With none, nothing moves. */
  motion?: "quiet" | "plotted";
  children?: ReactNode;
} & RootProps) {
  const page = useRef<HTMLDivElement>(null);
  // The kit has the first letter.
  useLayoutEffect(() => {
    const root = page.current;
    if (sheet === "A") return;
    give(root, "--sheet", JSON.stringify(sheet));
    return () => give(root, "--sheet", "");
  }, [sheet]);
  // Arrive is the first paint only. When the blocks of the load are there, or if
  // none of them moves now, its rule goes off for each later block.
  useEffect(() => {
    const root = page.current;
    const level = root?.closest<HTMLElement>("[data-motion]")?.dataset.motion;
    if (!root || level !== "plotted") return;
    const arrivals = root
      .getAnimations({ subtree: true })
      .filter((each) => (each as CSSAnimation).animationName === "arrive");
    void Promise.allSettled(arrivals.map(({ finished }) => finished)).then(() =>
      give(root, "--arrive", "none"),
    );
  }, [motion]);
  return (
    <Root {...rootProps("page", root)} ref={page} data-motion={motion}>
      {children}
    </Root>
  );
}
