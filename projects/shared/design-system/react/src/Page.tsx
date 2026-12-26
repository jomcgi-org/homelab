import { type ReactNode, useLayoutEffect, useRef } from "react";
import { type RootProps, rootProps } from "./root.ts";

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
  // A content policy can refuse the attribute in the markup of the server, so
  // only a script sets the letter. The kit has the first one.
  useLayoutEffect(() => {
    const look = page.current?.style;
    if (!look || sheet === "A") return;
    look.setProperty("--sheet", JSON.stringify(sheet));
    return () => {
      look.removeProperty("--sheet");
    };
  }, [sheet]);
  return (
    <Root {...rootProps("page", root)} ref={page} data-motion={motion}>
      {children}
    </Root>
  );
}
