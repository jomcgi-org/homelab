import type { AriaAttributes } from "react";

/** What a caller can give to the root element of a part. */
export interface RootProps extends AriaAttributes {
  className?: string;
  id?: string;
}

/** The class of the kit, if it has one, and the attributes of the caller. Any
 * other name, such as a `data-` attribute, stays out. */
export function rootProps(kitClass: string, given: RootProps) {
  return {
    className:
      [kitClass, given.className].filter(Boolean).join(" ") || undefined,
    ...Object.fromEntries(
      Object.entries(given).filter(
        ([name]) => name === "id" || name.startsWith("aria-"),
      ),
    ),
  };
}
