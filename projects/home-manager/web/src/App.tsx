import { useEffect, useState } from "react";
import { ChatProvider } from "./chat";
import { Chat } from "./components/Chat";
import { TaskEditor } from "./components/TaskEditor";
import { Sheet } from "./components/ui";
import { Link, useAddress, useSheet } from "./router";
import { StoreProvider, useStore } from "./store";
import { Budget } from "./views/Budget";
import { Home } from "./views/Home";
import { Prioritize } from "./views/Prioritize";
import { RemindersView } from "./views/Reminders";
import { Tasks } from "./views/Tasks";

const pages = [
  { path: "/", name: "Home", view: Home },
  { path: "/tasks", name: "Tasks", view: Tasks },
  { path: "/prioritize", name: "Prioritize", view: Prioritize },
  { path: "/budget", name: "Budget", view: Budget },
  { path: "/reminders", name: "Reminders", view: RemindersView },
];

export function App() {
  return (
    <StoreProvider>
      <ChatProvider>
        <Shell />
      </ChatProvider>
    </StoreProvider>
  );
}

function Shell() {
  const { data } = useStore();
  const path = useAddress().pathname.replace(/(.)\/$/, "$1");
  const task = useSheet("task");
  const assistant = useSheet("assistant");
  const page = pages.find((p) => p.path === path);
  const title = page?.name ?? (path === "/chat" ? "AI Assistant" : "Not found");
  useEffect(() => {
    document.title = path === "/" ? "Home" : `${title} · Home`;
  }, [path, title]);

  return (
    <>
      <a className="skip" href="#main">
        Skip to the content
      </a>
      <header className="top">
        <Link to="/" className="brand">
          Joe &amp; Anna’s home
        </Link>
        <nav aria-label="Pages">
          {pages.map((p) => (
            <Link key={p.path} to={p.path} current={p.path === path}>
              {p.name}
            </Link>
          ))}
        </nav>
        {path !== "/chat" && (
          <button type="button" onClick={() => assistant.open("open")}>
            AI Assistant
          </button>
        )}
      </header>
      <Problem />
      <main id="main" tabIndex={-1}>
        {!data ? (
          <Loading />
        ) : page ? (
          <page.view />
        ) : path === "/chat" ? (
          <section className="chat-page">
            <h1>AI Assistant</h1>
            <Chat />
          </section>
        ) : (
          <>
            <h1>There is no page here</h1>
            <p>
              <Link to="/">Go to the home page</Link>
            </p>
          </>
        )}
      </main>
      <ToastLine />
      {data && task.value && (
        <TaskEditor key={task.value} id={task.value} onClose={task.close} />
      )}
      {data && assistant.value && path !== "/chat" && !task.value && (
        <Sheet title="AI Assistant" onClose={assistant.close} light>
          <Chat />
        </Sheet>
      )}
    </>
  );
}

function Loading() {
  const { problem } = useStore();
  const [late, setLate] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setLate(true), 400);
    return () => clearTimeout(timer);
  }, []);
  return late && !problem ? <p role="status">Loading</p> : null;
}

function Problem() {
  const { data, problem, refresh } = useStore();
  if (!problem) return null;
  const since = data?.loadedAt.toLocaleTimeString("en-GB", {
    hour: "2-digit",
    minute: "2-digit",
  });
  return (
    <div className="problem" role="alert">
      <p>
        <span className="state warn">
          <span aria-hidden="true">▲</span>{" "}
          {since ? `Not up to date since ${since}.` : "The page did not load."}
        </span>{" "}
        {problem}
      </p>
      <button type="button" onClick={() => void refresh()}>
        Try again
      </button>
    </div>
  );
}

function ToastLine() {
  const { toast, dismiss, undo } = useStore();
  return (
    <div className="toast-place" role="status">
      {toast && (
        <div className="toast">
          <p>
            {toast.failed && (
              <span className="state bad">
                <span aria-hidden="true">■</span> Failed.{" "}
              </span>
            )}
            {toast.text}
          </p>
          {toast.activityId && (
            <button type="button" onClick={() => void undo(toast.activityId!)}>
              Undo
            </button>
          )}
          <button type="button" className="quiet" onClick={dismiss}>
            Close
          </button>
        </div>
      )}
    </div>
  );
}
