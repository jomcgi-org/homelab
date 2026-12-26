import type { ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";

/** Two figures side by side on a wide page. */
export function Grid({
  children,
  ...root
}: { children: ReactNode } & RootProps) {
  return <div {...rootProps("grid two", root)}>{children}</div>;
}
