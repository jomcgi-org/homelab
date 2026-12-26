import { useCount } from "./count.ts";
import { type RootProps, rootProps } from "./root.ts";

/** A number in text, such as one in a `Mark`. At Plotted its digits roll once. */
export function Count({
  children,
  ...root
}: {
  /** The number as the reader sees it, with no space, such as "1,367". */
  children: string;
} & RootProps) {
  return (
    <span {...rootProps("", root)} data-roll="">
      <span ref={useCount<HTMLElement>()}>{children}</span>
    </span>
  );
}
