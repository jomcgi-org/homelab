import { useEffect, useMemo, useRef, useState } from "react";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "@astryxdesign/core/TextInput";
import { Row, Rows, Sheet } from "@homelab/design-system-react";
import {
  METRICS,
  cellState,
  fmtDate,
  hardRate,
  kfmt,
  money,
  orderedTasks,
  rank,
  secs,
  shortName,
  type Leaderboard,
  type Model,
  type Task,
} from "./leaderboard-model";
import { hardResults, summaryLine } from "./leaderboard-summary";

const source =
  "https://github.com/jomcgi/homelab/tree/hub-final/projects/model-bench";
const orders = [
  { value: "name", label: "Model name" },
  { value: "hard", label: "Pass rate" },
  { value: "cost", label: "Cost per task" },
  { value: "time", label: "Time per task" },
  { value: "rank", label: "Original rank" },
];

function price(m: Model, value: Model["cost_usd"]) {
  return money(value) + (value != null && m.cost_estimated ? " est." : "");
}

function duration(m: Model) {
  return secs(m.mean_latency_ms == null ? null : m.mean_latency_ms / 1000);
}

function Results({
  model: m,
  tasks,
  position,
}: {
  model: Model;
  tasks: Task[];
  position: number;
}) {
  const anchor = m.role === "anchor";
  const facts = [
    ["Original rank", position],
    ["Hard tasks passed", `${m.hard_pass}/${m.hard_n}`],
    ["Hard tasks graded", hardResults(m, tasks)],
    ["Floor tasks passed", `${m.floor_pass}/${m.floor_n}`],
    ["Cost per task", price(m, m.cost_usd)],
    ["Cost per solve", price(m, m.cost_per_solve_usd)],
    ["Time per task", duration(m)],
    ["Tokens per task", kfmt(anchor ? null : m.mean_tokens)],
    ["Steps per task", METRICS.turns.fmt(anchor ? null : m.mean_turns)],
    [
      "Successful tool calls",
      m.tool_use_ok == null ? "n/a" : Math.round(m.tool_use_ok * 100) + "%",
    ],
  ];
  return (
    <>
      <dl className="lb-facts">
        {facts.map(([label, value]) => (
          <div key={label}>
            <dt>{label}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
      <p>
        The original ranking put models that cleared the floor first. It then
        used hard-task pass rate, cost per solve (or per task if missing), then
        time per task.
      </p>
      {anchor && (
        <p>
          This model ran in a different harness. Token and step counts do not
          compare.
        </p>
      )}
      {m.self_hosted && (
        <p>I used the local rate for one RTX 4090 to estimate the cost.</p>
      )}
      <a className="lb-source" href={source}>
        Benchmark source
      </a>
      <h3>Task results</h3>
      <p>
        Errors do not count as failures. The totals show passes across all
        models.
      </p>
      {orderedTasks(tasks).map((t) => (
        <div key={t.id} className="lb-task">
          <strong>{t.id}</strong>
          <p>
            {
              {
                pass: "Passed",
                fail: "Failed",
                none: "Not run",
                errored: "Error",
              }[cellState(m, t.id)]
            }{" "}
            · {t.tier} · {t.real_test ? "repository test" : "behavioural check"}{" "}
            · {t.passed}/{t.n} overall
          </p>
          <p>{t.blurb}</p>
        </div>
      ))}
    </>
  );
}

function modelURL(id?: string, address = window.location.href) {
  const url = new URL(address);
  if (id) url.searchParams.set("m", id);
  else url.searchParams.delete("m");
  return url;
}

export function LeaderboardContent({ data }: { data: Leaderboard }) {
  const { models, tasks } = data;
  const summary = useMemo(() => summaryLine(data), [data]);
  const ranked = useMemo(() => rank(models), [models]);
  const [query, setQuery] = useState("");
  const [order, setOrder] = useState("name");
  const [linked, setLinked] = useState<string[]>([]);
  const list = useRef<HTMLDivElement>(null);
  const [address, setAddress] = useState<string>();
  const [origin, setOrigin] = useState<Element | null>(null);
  const current =
    linked.length === 1 ? models.find((m) => m.id === linked[0]) : undefined;

  useEffect(() => {
    function read() {
      const raw = new URLSearchParams(location.search)
        .getAll("m")
        .flatMap((v) => v.split(","));
      const ids = [
        ...new Set(
          raw
            .map((s) => s.trim())
            .filter((id) => models.some((m) => m.id === id)),
        ),
      ];
      if (ids.length === 1) {
        // Give a directly linked sheet a list entry to return to.
        if (!history.state?.modelSheet) {
          const href = location.href;
          history.replaceState(history.state, "", modelURL());
          history.pushState({ ...history.state, modelSheet: true }, "", href);
        }
        const link = [...list.current!.querySelectorAll("a")].find(
          (a) => new URL(a.href).searchParams.get("m") === ids[0],
        );
        if (!link) setQuery("");
        setOrigin(link?.parentElement ?? null);
      }
      setAddress(location.href);
      setLinked(ids);
    }
    read();
    window.addEventListener("popstate", read);
    return () => window.removeEventListener("popstate", read);
  }, [models]);

  const q = query.trim().toLowerCase();
  const rows = ranked.filter((m) =>
    `${shortName(m)} ${m.id}`.toLowerCase().includes(q),
  );
  rows.sort((a, b) => {
    if (order === "hard") return hardRate(b) - hardRate(a);
    if (order === "cost")
      return (a.cost_usd ?? Infinity) - (b.cost_usd ?? Infinity);
    if (order === "time")
      return (a.mean_latency_ms ?? Infinity) - (b.mean_latency_ms ?? Infinity);
    if (order === "rank") return 0;
    return shortName(a).localeCompare(shortName(b), "en");
  });
  return (
    <div className="lb-page">
      <h1>LLM leaderboard</h1>
      <p>
        <strong>
          Snapshot from{" "}
          <time dateTime={data.generated_at}>{fmtDate(data.generated_at)}</time>
          .
        </strong>{" "}
        I ran {tasks.length} tasks from my repositories. Repository tests graded{" "}
        {tasks.filter((t) => t.real_test).length} of them.
      </p>
      {summary && <p>{summary}</p>}
      <div className="lb-tools">
        <TextInput
          type="search"
          label="Search models"
          isLabelHidden
          placeholder="Search models"
          size="lg"
          value={query}
          onChange={setQuery}
        />
        <Selector
          label="Sort models by"
          isLabelHidden
          size="lg"
          variant="secondary"
          options={orders}
          value={order}
          onChange={setOrder}
        />
      </div>
      <div ref={list}>
        <Rows label="Models">
          {rows.map((m) => (
            <Row
              key={m.id}
              className="lb-model"
              title={shortName(m)}
              facts={`${m.hard_pass}/${m.hard_n} hard tasks passed · ${price(m, m.cost_usd)} per task · ${duration(m)}`}
              href={
                address
                  ? modelURL(m.id, address).href
                  : `?m=${encodeURIComponent(m.id)}`
              }
              aria-current={linked.includes(m.id) || undefined}
              onOpen={(row) => {
                history.pushState(
                  { ...history.state, modelSheet: true },
                  "",
                  modelURL(m.id),
                );
                setOrigin(row);
                setLinked([m.id]);
              }}
            />
          ))}
        </Rows>
        {!rows.length && <p role="status">No models match your search.</p>}
      </div>
      <a className="lb-source" href={source}>
        projects/model-bench
      </a>
      <Sheet
        open={!!current}
        origin={origin}
        title={current && shortName(current)}
        facts={current?.id}
        back="Back to models"
        onClose={() => history.back()}
      >
        {current && (
          <Results
            model={current}
            tasks={tasks}
            position={ranked.indexOf(current) + 1}
          />
        )}
      </Sheet>
    </div>
  );
}
