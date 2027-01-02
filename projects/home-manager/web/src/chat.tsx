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
import { api, ApiError, type ChatState } from "./api";
import { useStore } from "./store";

interface ChatStore {
  state: ChatState | null;
  /** The message that waits for its answer. */
  pending: string;
  draft: string;
  problem: string;
  setDraft: (text: string) => void;
  load: () => Promise<void>;
  send: (text: string) => Promise<void>;
  undo: (batchId: string) => Promise<void>;
  startNew: () => Promise<void>;
}

const ChatContext = createContext<ChatStore | null>(null);

export function useChat(): ChatStore {
  const chat = useContext(ChatContext);
  if (!chat) throw new Error("no chat");
  return chat;
}

const pollEvery = 3_000;
const messageOf = (error: unknown) =>
  error instanceof Error ? error.message : String(error);

/** The chat lives above the pages, so an answer arrives when its sheet is closed. */
export function ChatProvider({ children }: { children: ReactNode }) {
  const { refresh } = useStore();
  const [state, setState] = useState<ChatState | null>(null);
  const [pending, setPending] = useState("");
  const pendingRef = useRef("");
  const [draft, setDraft] = useState("");
  const [problem, setProblem] = useState("");

  const updatePending = useCallback((value: string) => {
    pendingRef.current = value;
    setPending(value);
  }, []);

  const attempt = useCallback(async (work: () => Promise<void>) => {
    setProblem("");
    try {
      await work();
    } catch (error) {
      setProblem(messageOf(error));
    }
  }, []);

  const load = useCallback(
    () => attempt(async () => setState(await api.chat())),
    [attempt],
  );

  const send = useCallback(
    async (text: string) => {
      updatePending(text);
      setDraft("");
      setProblem("");
      try {
        let next: ChatState;
        try {
          next = await api.sendChat(text);
        } catch (error) {
          // The edge can end a long request while the server still works on it.
          if (!(error instanceof ApiError) || error.status !== 0) throw error;
          next = await api.chat();
          const asked = next.messages.findLast((m) => m.role === "user");
          if (!next.busy && asked?.content !== text) throw error;
        }
        setState(next);
        if (next.busy) return; // the poll below goes on
        updatePending("");
        await refresh();
      } catch (error) {
        updatePending("");
        setDraft(text);
        setProblem(messageOf(error));
      }
    },
    [refresh, updatePending],
  );

  const busy = state?.busy ?? "";
  useEffect(() => {
    if (!busy) return;
    const timer = setInterval(async () => {
      try {
        const next = await api.chat();
        setState(next);
        if (!next.busy) {
          const waiting = pendingRef.current;
          updatePending("");
          if (waiting) {
            const asked = next.messages.findLast((m) => m.role === "user");
            if (asked?.content !== waiting) {
              setDraft(waiting);
              setProblem(
                "The assistant did not finish that message. Try again.",
              );
            }
          }
          void refresh();
        }
      } catch {
        // The next poll tries again.
      }
    }, pollEvery);
    return () => clearInterval(timer);
  }, [busy, refresh, updatePending]);

  const undo = useCallback(
    (batchId: string) =>
      attempt(async () => {
        await api.undoBatch(batchId);
        setState(await api.chat());
        await refresh();
      }),
    [attempt, refresh],
  );
  const startNew = useCallback(
    () => attempt(async () => setState(await api.newChat())),
    [attempt],
  );

  const chat = useMemo(
    () => ({
      state,
      pending,
      draft,
      problem,
      setDraft,
      load,
      send,
      undo,
      startNew,
    }),
    [state, pending, draft, problem, load, send, undo, startNew],
  );
  return <ChatContext value={chat}>{children}</ChatContext>;
}
