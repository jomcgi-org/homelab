import type { ReactNode } from "react";
import { type RootProps, rootProps } from "./root.ts";

/** A key number in the title of a `Hero` or in the claim of a `Figure`. */
export function Mark({
  children,
  ...root
}: { children: ReactNode } & RootProps) {
  return <em {...rootProps("", root)}>{children}</em>;
}
