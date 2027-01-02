import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  api,
  ApiError,
  type Area,
  type Me,
  type Reminders,
  type Summary,
  type Task,
} from "./api";

export interface Data {
  me: Me;
  summary: Summary;
  tasks: Task[];
  areas: Area[];
  reminders: Reminders;
  loadedAt: Date;
}

export interface Toast {
  text: string;
  /** Set when one tap can undo the change. */
  activityId?: string;
  failed?: boolean;
}

interface Store {
  data: Data | null;
  /** Why the last load failed. The old data stays. */
  problem: string | null;
  toast: Toast | null;
  refresh: () => Promise<void>;
  dismiss: () => void;
  /**
   * Runs a change, loads the new data and tells the person. It returns false
   * when the change failed.
   */
  run: (
    change: () => Promise<{ activityId?: string } | unknown>,
    done: string,
  ) => Promise<boolean>;
  undo: (activityId: string) => Promise<boolean>;
}

const StoreContext = createContext<Store | null>(null);

export function useStore(): Store {
  const store = useContext(StoreContext);
  if (!store) throw new Error("no store");
  return store;
}

/** The store of a page that renders only when the data is there. */
export function useData(): Data {
  const { data } = useStore();
  if (!data) throw new Error("no data");
  return data;
}

const messageOf = (error: unknown) =>
  error instanceof Error ? error.message : String(error);

const refreshEvery = 60_000;
const toastFor = 8_000;

export function StoreProvider({ children }: { children: ReactNode }) {
  const [data, setData] = useState<Data | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const [toast, setToast] = useState<Toast | null>(null);
  const latest = useRef(0);

  const refresh = useCallback(async () => {
    const mine = ++latest.current;
    try {
      const [me, summary, tasks, areas, reminders] = await Promise.all([
        api.me(),
        api.summary(),
        api.tasks(),
        api.areas(),
        api.reminders(),
      ]);
      // An older load must not replace a newer one.
      if (mine !== latest.current) return;
      setData({ me, summary, tasks, areas, reminders, loadedAt: new Date() });
      setProblem(null);
    } catch (error) {
      if (mine === latest.current) setProblem(messageOf(error));
    }
  }, []);

  useEffect(() => {
    void refresh();
    // The other person also makes changes.
    const again = () => {
      if (document.visibilityState === "visible") void refresh();
    };
    const timer = setInterval(again, refreshEvery);
    document.addEventListener("visibilitychange", again);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", again);
    };
  }, [refresh]);

  useEffect(() => {
    if (!toast || toast.failed) return;
    const timer = setTimeout(() => setToast(null), toastFor);
    return () => clearTimeout(timer);
  }, [toast]);

  const run = useCallback<Store["run"]>(
    async (change, done) => {
      try {
        const result = await change();
        const activityId =
          result && typeof result === "object" && "activityId" in result
            ? String(result.activityId)
            : "";
        setToast(activityId ? { text: done, activityId } : { text: done });
        await refresh();
        return true;
      } catch (error) {
        setToast({ text: messageOf(error), failed: true });
        // The screen was out of date, so show what the server has.
        if (error instanceof ApiError && error.status >= 404) void refresh();
        return false;
      }
    },
    [refresh],
  );

  const undo = useCallback(
    (activityId: string) => run(() => api.undo(activityId), "Undone"),
    [run],
  );
  const dismiss = useCallback(() => setToast(null), []);

  const store = useMemo(
    () => ({ data, problem, toast, refresh, dismiss, run, undo }),
    [data, problem, toast, refresh, dismiss, run, undo],
  );
  return <StoreContext value={store}>{children}</StoreContext>;
}
