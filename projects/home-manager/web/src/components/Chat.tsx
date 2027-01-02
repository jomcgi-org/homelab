import { useEffect, useRef, type FormEvent } from "react";
import type { ChatMessage } from "../api";
import { useChat } from "../chat";
import { count, momentName } from "../format";
import { useData } from "../store";
import { RichText } from "./RichText";

const starters = [
  {
    name: "Brain-dump post-trip tasks",
    draft: "We just got back. Sort this list into tasks with time and cost: ",
  },
  {
    name: "What fits in 3 h and £100 this weekend?",
    send: "What fits in 3 hours and £100 this weekend? Pick from our open tasks.",
  },
  {
    name: "Break down a renovation project",
    draft: "Break this renovation into steps with time and cost: ",
  },
];

export function Chat() {
  const { me } = useData();
  const chat = useChat();
  const { state, pending, load, send } = chat;
  const end = useRef<HTMLDivElement>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  const messages = state?.messages ?? [];
  const waiting = pending !== "" || Boolean(state?.busy);

  useEffect(() => {
    void load();
  }, [load]);
  useEffect(() => {
    end.current?.scrollIntoView?.({ block: "end" });
  }, [messages.length, pending]);

  if (!me.ai.enabled)
    return (
      <p className="empty">
        The AI assistant is off. The server has no model broker.
      </p>
    );

  const submit = (event?: FormEvent) => {
    event?.preventDefault();
    const text = chat.draft.trim();
    if (text && !waiting) void send(text);
  };

  return (
    <div className="chat">
      <div className="messages" role="log" aria-label="Messages">
        {messages.length === 0 && !pending && (
          <div className="starters">
            <p>
              Claude reads and changes your tasks. You can undo all changes of
              an answer in one step.
            </p>
            {starters.map((starter) => (
              <button
                key={starter.name}
                type="button"
                disabled={waiting}
                onClick={() => {
                  if (starter.send) void send(starter.send);
                  else {
                    chat.setDraft(starter.draft ?? "");
                    field.current?.focus();
                  }
                }}
              >
                {starter.name}
              </button>
            ))}
          </div>
        )}
        {messages.map((message) => (
          <Message key={message.id} message={message} />
        ))}
        {pending && (
          <article className="message from-person">
            <p className="author">{me.user.name}</p>
            <p>{pending}</p>
          </article>
        )}
        {waiting && (
          <p className="thinking" role="status">
            {pending
              ? "Claude is working. This can take a minute."
              : `Claude is working on a message from ${state?.busy}.`}
          </p>
        )}
        <div ref={end} className="messages-end" />
      </div>
      {chat.problem && (
        <p className="state bad" role="alert">
          <span aria-hidden="true">■</span> {chat.problem}
        </p>
      )}
      <form className="composer" onSubmit={submit}>
        <label htmlFor="chat-message" className="hidden">
          Message to Claude
        </label>
        <textarea
          id="chat-message"
          ref={field}
          rows={3}
          maxLength={8000}
          placeholder="Ask for a plan, or list what is on your mind"
          value={chat.draft}
          onChange={(event) => chat.setDraft(event.target.value)}
          onKeyDown={(event) => {
            if (
              event.key === "Enter" &&
              !event.shiftKey &&
              !event.nativeEvent.isComposing
            ) {
              event.preventDefault();
              submit();
            }
          }}
        />
        <div className="buttons">
          <button
            type="submit"
            className="primary"
            disabled={waiting || !chat.draft.trim()}
          >
            Send
          </button>
          {messages.length > 0 && (
            <button
              type="button"
              className="last quiet"
              disabled={waiting}
              onClick={() => void chat.startNew()}
            >
              New chat
            </button>
          )}
        </div>
      </form>
    </div>
  );
}

function Message({ message }: { message: ChatMessage }) {
  const { undo } = useChat();
  const changes = message.toolCalls.flatMap((call) => call.changes);
  const failures = message.toolCalls.filter((call) => !call.ok);
  return (
    <article
      className={`message ${message.role === "user" ? "from-person" : "from-claude"}`}
    >
      <p className="author">
        {message.authorName} <time>{momentName(message.createdAt)}</time>
      </p>
      {message.role === "user" ? (
        <p>{message.content}</p>
      ) : (
        <RichText text={message.content} />
      )}
      {changes.length > 0 && (
        <section className="changes">
          <p className="author">{count(changes.length, "change")}</p>
          <ul>
            {changes.map((change, i) => (
              <li key={i}>{change}</li>
            ))}
          </ul>
          {message.canUndo && message.batchId ? (
            <button type="button" onClick={() => void undo(message.batchId!)}>
              Undo these changes
            </button>
          ) : (
            <p className="state">Undone</p>
          )}
        </section>
      )}
      {failures.map((call, i) => (
        <p key={i} className="state warn">
          <span aria-hidden="true">▲</span> {call.name} did not work:{" "}
          {call.error}
        </p>
      ))}
    </article>
  );
}
