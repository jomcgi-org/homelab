import {
  useCallback,
  useSyncExternalStore,
  type MouseEvent,
  type ReactNode,
} from "react";

const changed = "home:navigate";

function subscribe(listener: () => void) {
  window.addEventListener("popstate", listener);
  window.addEventListener(changed, listener);
  return () => {
    window.removeEventListener("popstate", listener);
    window.removeEventListener(changed, listener);
  };
}

const address = () => window.location.pathname + window.location.search;

/** The path and the query of the page. */
export function useAddress(): URL {
  const at = useSyncExternalStore(subscribe, address);
  return new URL(at, window.location.origin);
}

export function navigate(to: string, { replace = false } = {}) {
  if (to !== address())
    window.history[replace ? "replaceState" : "pushState"](
      { inApp: !replace },
      "",
      to,
    );
  window.dispatchEvent(new Event(changed));
}

/** A sheet has an address, so a link opens it and Back closes it. */
export function useSheet(name: string) {
  const url = useAddress();
  const value = url.searchParams.get(name);
  const open = useCallback(
    (id: string) => {
      const to = new URL(window.location.href);
      to.searchParams.set(name, id);
      navigate(to.pathname + to.search);
    },
    [name],
  );
  const close = useCallback(() => {
    const to = new URL(window.location.href);
    if (!to.searchParams.has(name)) return;
    if ((window.history.state as { inApp?: boolean } | null)?.inApp) {
      window.history.back();
      return;
    }
    to.searchParams.delete(name);
    navigate(to.pathname + to.search, { replace: true });
  }, [name]);
  return { value, open, close };
}

export function Link({
  to,
  className,
  current,
  children,
}: {
  to: string;
  className?: string;
  current?: boolean;
  children: ReactNode;
}) {
  const onClick = (event: MouseEvent) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
      return;
    event.preventDefault();
    navigate(to);
    window.scrollTo(0, 0);
  };
  return (
    <a
      href={to}
      className={className}
      onClick={onClick}
      aria-current={current ? "page" : undefined}
    >
      {children}
    </a>
  );
}
