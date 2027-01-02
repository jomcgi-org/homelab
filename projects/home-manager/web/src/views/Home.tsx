import { useState } from "react";
import { api } from "../api";
import { useChat } from "../chat";
import { TaskList } from "../components/TaskRow";
import { SnoozeButtons } from "../components/ui";
import { count, momentName, roughMoney } from "../format";
import { Link, useSheet } from "../router";
import { useData, useStore } from "../store";

export function Home() {
  const { me, summary } = useData();
  const { counts, totals } = summary;
  const attention = [...summary.overdueTasks, ...summary.dueSoonTasks];
  return (
    <>
      <div className="lead">
        <h1>
          {attention.length === 0
            ? "Nothing needs attention this week"
            : `${count(attention.length, "task needs", "tasks need")} attention this week`}
        </h1>
        <a className="away" href={me.links.homeAssistantUrl}>
          <strong>Home Assistant →</strong>
          <span>Heating, bedroom and devices</span>
        </a>
      </div>
      <QuickCapture />
      <dl className="figures">
        <div>
          <dt>Overdue</dt>
          <dd>
            {counts.overdue > 0 ? (
              <span className="state bad">
                <span aria-hidden="true">▲</span> {counts.overdue}
              </span>
            ) : (
              0
            )}
          </dd>
          <dd className="note">
            {counts.snoozed > 0
              ? `${counts.snoozed} snoozed`
              : "past the due date"}
          </dd>
        </div>
        <div>
          <dt>Due this week</dt>
          <dd>{counts.dueThisWeek}</dd>
          <dd className="note">{counts.doneThisWeek} done in 7 days</dd>
        </div>
        <div>
          <dt>Money to spend</dt>
          <dd>{roughMoney((totals.costMinPence + totals.costMaxPence) / 2)}</dd>
          <dd className="note">
            {roughMoney(totals.costMinPence)} to{" "}
            {roughMoney(totals.costMaxPence)}
          </dd>
        </div>
        <div>
          <dt>Time to spend</dt>
          <dd>{Math.round(totals.effortMinutes / 60)} h</dd>
          <dd className="note">{count(counts.open, "open task")}</dd>
        </div>
      </dl>
      <div className="columns">
        <section>
          <h2>Needs attention</h2>
          <TaskList
            tasks={attention}
            label="Needs attention"
            empty="No task is overdue or due in the next 7 days."
            actions={(task) => <SnoozeButtons task={task} />}
          />
        </section>
        <section>
          <h2>Top of the queue</h2>
          <TaskList
            tasks={summary.topPriorityTasks}
            label="Top of the queue"
            empty="There are no open tasks. Add the first one above."
          />
          <p>
            <Link to="/tasks">All tasks</Link>
          </p>
        </section>
      </div>
      <RecentActivity />
    </>
  );
}

function QuickCapture() {
  const { me } = useData();
  const { run } = useStore();
  const { send, pending } = useChat();
  const assistant = useSheet("assistant");
  const task = useSheet("task");
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const title = text.trim();

  const add = async () => {
    if (!title || busy) return;
    setBusy(true);
    const ok = await run(
      () => api.createTask({ title, status: "inbox" }),
      `Added “${title}” to the inbox`,
    );
    setBusy(false);
    if (ok) setText("");
  };
  return (
    <form
      className="capture"
      onSubmit={(event) => {
        event.preventDefault();
        void add();
      }}
    >
      <label htmlFor="capture">What needs to happen?</label>
      <input
        id="capture"
        type="text"
        autoComplete="off"
        value={text}
        onChange={(event) => setText(event.target.value)}
      />
      <div className="buttons">
        <button type="submit" className="primary" disabled={!title || busy}>
          Add task
        </button>
        {me.ai.enabled && (
          <button
            type="button"
            disabled={!title || pending !== ""}
            onClick={() => {
              void send(title);
              setText("");
              assistant.open("open");
            }}
          >
            Send to Claude
          </button>
        )}
        <button
          type="button"
          className="quiet"
          onClick={() => task.open("new")}
        >
          All fields
        </button>
      </div>
    </form>
  );
}

function RecentActivity() {
  const { summary } = useData();
  const { undo } = useStore();
  return (
    <section>
      <h2>Recent activity</h2>
      {summary.recentActivity.length === 0 ? (
        <p className="empty">There are no changes yet.</p>
      ) : (
        <ul className="activity">
          {summary.recentActivity.map((entry) => (
            <li key={entry.id}>
              <p className={entry.undoneAt ? "undone" : undefined}>
                {entry.summary}
              </p>
              <p className="note">
                {entry.actorName}, {momentName(entry.createdAt)}
                {entry.undoneAt && " · undone"}
              </p>
              {entry.canUndo && (
                <button
                  type="button"
                  aria-label={`Undo: ${entry.summary}`}
                  onClick={() => void undo(entry.id)}
                >
                  Undo
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
