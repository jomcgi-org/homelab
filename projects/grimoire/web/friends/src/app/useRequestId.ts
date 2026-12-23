import { useRef } from "react";

/**
 * Request ids for writes that must happen once. A change keeps its id until
 * `settle`, so the backend applies a retry after a lost answer only once. The
 * ids live as long as the component.
 */
export function useRequestId() {
  const unsettled = useRef(new Map<string, string>());
  return {
    idFor: (change: unknown): string => {
      const key = JSON.stringify(change);
      const id = unsettled.current.get(key) ?? crypto.randomUUID();
      unsettled.current.set(key, id);
      return id;
    },
    /** The change was answered: the same one is new when it comes again. */
    settle: (change: unknown) => {
      unsettled.current.delete(JSON.stringify(change));
    },
  };
}
