import { useCallback, useEffect, useState } from "react";
import { api, type CalendarToken, type Task } from "../api";
import { TaskList } from "../components/TaskRow";
import { SnoozeButtons } from "../components/ui";
import { count, dayName, dayOf } from "../format";
import { useData } from "../store";

export function RemindersView() {
  const { reminders } = useData();
  const now = reminders.overdue.length + reminders.today.length;
  const sections: [string, Task[], string][] = [
    ["Overdue", reminders.overdue, "No task is past its due date."],
    ["Today", reminders.today, "Nothing is due today."],
    ["This week", reminders.thisWeek, "Nothing else is due in 7 days."],
    ["Upcoming", reminders.upcoming, "Nothing is planned after that."],
    [
      "Urgent, with no date",
      reminders.unscheduledUrgent,
      "Each high or urgent task has a date.",
    ],
  ];
  return (
    <>
      <h1>
        {now === 0
          ? "No reminders for today"
          : `${count(now, "reminder")} for today`}
      </h1>
      {sections.map(([name, tasks, empty]) => (
        <section key={name}>
          <h2>
            {name}{" "}
            {tasks.length > 0 && <span className="note">{tasks.length}</span>}
          </h2>
          <TaskList
            tasks={tasks}
            label={name}
            empty={empty}
            actions={(task) => <SnoozeButtons task={task} />}
          />
        </section>
      ))}
      <CalendarSync />
    </>
  );
}

function CalendarSync() {
  const [tokens, setTokens] = useState<CalendarToken[] | null>(null);
  const [label, setLabel] = useState("");
  const [made, setMade] = useState<{ id: string; url: string } | null>(null);
  const [copied, setCopied] = useState(false);
  const [problem, setProblem] = useState("");

  const attempt = useCallback(async (work: () => Promise<void>) => {
    setProblem("");
    try {
      await work();
    } catch (error) {
      setProblem(error instanceof Error ? error.message : String(error));
    }
  }, []);
  const load = useCallback(
    () => attempt(async () => setTokens(await api.calendarTokens())),
    [attempt],
  );
  useEffect(() => void load(), [load]);

  return (
    <section className="calendar">
      <h2>Calendar</h2>
      <p>
        A calendar link shows each due date, target date and reminder in your
        phone’s calendar. Anyone with the link can read them, so make one link
        for each device and revoke it when you lose the device.
      </p>
      <form
        className="add-area"
        onSubmit={(event) => {
          event.preventDefault();
          void attempt(async () => {
            const { token, url } = await api.mintCalendarToken(label);
            setMade({ id: token.id, url });
            setCopied(false);
            setLabel("");
            setTokens(await api.calendarTokens());
          });
        }}
      >
        <label htmlFor="calendar-label">Name of the device</label>
        <input
          id="calendar-label"
          type="text"
          maxLength={60}
          value={label}
          onChange={(event) => setLabel(event.target.value)}
        />
        <button type="submit">Make a link</button>
        <a className="button" href="/api/calendar.ics" download="home.ics">
          Download .ics
        </a>
      </form>
      {made && (
        <div className="made-link">
          <label htmlFor="calendar-url">
            Copy this link now. The page shows it once.
          </label>
          <input
            id="calendar-url"
            type="text"
            readOnly
            value={made.url}
            onFocus={(event) => event.target.select()}
          />
          <button
            type="button"
            className="primary"
            onClick={() =>
              void attempt(async () => {
                await navigator.clipboard.writeText(made.url);
                setCopied(true);
              })
            }
          >
            {copied ? "Copied" : "Copy"}
          </button>
        </div>
      )}
      {problem && (
        <p className="state bad" role="alert">
          <span aria-hidden="true">■</span> {problem}
        </p>
      )}
      {tokens?.length === 0 && <p className="empty">No link is active.</p>}
      {tokens && tokens.length > 0 && (
        <ul className="areas" aria-label="Active calendar links">
          {tokens.map((token) => (
            <li key={token.id}>
              <p>
                {token.label}{" "}
                <span className="note">
                  made {dayName(dayOf(new Date(token.createdAt)))}
                </span>
              </p>
              <button
                type="button"
                aria-label={`Revoke ${token.label}`}
                onClick={() =>
                  void attempt(async () => {
                    await api.revokeCalendarToken(token.id);
                    if (made?.id === token.id) setMade(null);
                    setTokens(await api.calendarTokens());
                  })
                }
              >
                Revoke
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
