import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type MouseEvent,
} from "react";
import { flushSync } from "react-dom";
import { Tab, TabList } from "@astryxdesign/core/TabList";
import { Shell } from "./Shell";
import { PagePending, Pages } from "./factory/Pages";
import {
  createLoader,
  factoryRoute,
  dataDay,
  dataTime,
  formatInstant,
  lookup,
  newestEvent,
  paths,
  projectName,
  type Snapshot,
} from "./factory/data";
import { newestRun, runName } from "./factory/experiments";
import { listOf } from "./factory/Issue";
import { IssueSheet } from "./factory/IssueSheet";
import {
  forgetSheet,
  pageAddress,
  recall,
  remember,
  sheetMemory,
  type Memory,
} from "./factory/memory";
import { useMoves } from "./factory/moves";
import { spansTransition } from "./factory/pace-events";
import { ActionsContext, type Actions } from "./factory/parts";
import { queryOfAddress, results } from "./factory/work";
import "./factory/page.css";
import "./factory/work.css";

/** How the reader came to the address, which decides where the page rests.
 * A `stay` is a change the reader made on the page itself, such as a
 * filter: the page keeps its scroll position and its focus. */
type Place = {
  url: string;
  arrival: "load" | "link" | "history" | "stay";
  /** The address of the page, when the address of the window is that of an
   * issue in a sheet over it. */
  over?: string | undefined;
  /** The sheet returns to the place in it that the reader left. */
  restore?: boolean;
};
/** The parts of an address: the path, the query and the fragment. */
function parts(url: string) {
  const [rest = "", hash] = url.split("#") as [string, string | undefined];
  const [path = "", search = ""] = rest.split("?") as [string, string?];
  return { path, search, hash };
}
/** The address of the page of a place. The sheet has the other one. */
const pageOf = ({ url, over }: Place) => over ?? url;
const pathOf = (place: Place) => parts(pageOf(place)).path;
/** The paths of the records that a place needs: the page, then the sheet. */
const routeOf = (place: Place) =>
  place.over === undefined
    ? pathOf(place)
    : `${pathOf(place)} ${parts(place.url).path}`;
/** The keys of the issues in the list around a link, in its order. */
function listAround(anchor: Element) {
  const keys = new Set<string>();
  for (const link of anchor
    .closest("ul, ol, table")
    ?.querySelectorAll("a[href]") ?? []) {
    const { kind, id } = factoryRoute(link.getAttribute("href")!);
    if (kind === "issues") keys.add(id);
  }
  // A history entry has a limit of size.
  return keys.size > 1 ? [...keys].slice(0, 200) : undefined;
}
/** The row of an issue on the page, or a link to it. */
function rowOf(key: string, link?: Element | null) {
  const inRow = (link: Element) =>
    link.closest("li.work-row, li[data-select]") ?? link;
  if (link?.isConnected && link.getAttribute("href") === paths.issue(key))
    return inRow(link);
  const content = document.getElementById("factory-content");
  const links = [...(content?.querySelectorAll("a[href]") ?? [])].filter(
    (other) => other.getAttribute("href") === paths.issue(key),
  );
  const rows = links.map(inRow);
  return rows.find((row) => row.matches("li")) ?? rows[0];
}
/** The page under the sheet, in the words of the way back. */
function nameOf(path: string, snapshot: Snapshot) {
  const { kind, id } = factoryRoute(path);
  if (kind === "goals")
    return projectName(id, lookup(snapshot.goals, id)?.title);
  if (kind === "issues") return id;
  if (kind === "runs") {
    const run = snapshot.experiments?.runs.find((run) => run.id === id);
    return run ? runName(run) : id;
  }
  return (
    { work: "Work", metrics: "Metrics", experiments: "Experiments" }[
      kind ?? ""
    ] ?? "Overview"
  );
}
/** An issue and a session keep the list the reader opened them from. */
const inList = (path: string) =>
  ["issues", "sessions"].includes(factoryRoute(path).kind ?? "");
/** The tab of the factory's bar that a kind of page belongs to. */
function sectionOf(kind = "") {
  if (kind === "metrics") return "metrics";
  if (kind === "experiments" || kind === "runs") return "experiments";
  return ["work", "issues", "sessions"].includes(kind) ? "work" : "overview";
}

/** Quiet blocks hold the page's shape while the first snapshot loads. That
 * can take more than a minute on a weak connection, so after some seconds the
 * first block says that the page still loads. */
function Pending() {
  const [slow, setSlow] = useState(false);
  useEffect(() => {
    const timer = window.setTimeout(() => setSlow(true), 5_000);
    return () => window.clearTimeout(timer);
  }, []);
  return (
    <div className="pending">
      {/* It is there from the start: a screen reader speaks its changes. */}
      <div role="status">{slow && "Still loading the latest snapshot."}</div>
      <div />
      <div />
    </div>
  );
}

/** Each kind of address has its own pre-rendered shell, and `shell` is that
 * kind. The first render equals the shell, so it knows the kind and no
 * address. The page reads the URL after that. */
function Factory({ shell }: { shell?: string }) {
  const [place, setPlace] = useState<Place>({
    url: "",
    arrival: "load",
  });
  const { path, search, hash } = parts(pageOf(place));
  const open = place.over === undefined ? undefined : parts(place.url);
  const openKey = open && factoryRoute(open.path).id;
  const [load] = useState(createLoader);
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const latest = useRef<Snapshot | null>(null);
  const [error, setError] = useState(false);
  const requested = useRef(place);
  const [request, setRequest] = useState(place);
  const requestRoute = routeOf(request);
  const visit = useCallback((next: Place) => {
    requested.current = next;
    setRequest(next);
    if (pathOf(next) === shown.current) setPlace(next);
  }, []);
  const saving = useRef(0);
  const marked = useRef<string>(undefined);
  /** Marks an issue on the page under the sheet, when the page has it. */
  const mark = useCallback((key: string) => {
    const query = queryOfAddress(pageAddress());
    const { current } = latest;
    if (
      !rowOf(key) &&
      !(
        query &&
        current &&
        results(current, query).some(({ issueKey }) => issueKey === key)
      )
    )
      return;
    marked.current = key;
    remember({ select: key });
  }, []);
  const factory = useRef<HTMLDivElement>(null);
  useMoves(factory);
  const poll = useRef<() => void>(() => {});
  const pollDue = useRef(false);
  useEffect(() => {
    const timer = window.setInterval(() => {
      pollDue.current = true;
      poll.current();
    }, 60_000);
    return () => window.clearInterval(timer);
  }, []);
  /** The path of the page on screen. */
  const shown = useRef("");
  shown.current = path;
  useEffect(() => {
    if (!requestRoute) return;
    const routes = requestRoute.split(" ");
    const controller = new AbortController();
    let pending = false;
    let uncommittedPoll = false;
    async function refresh(readManifest = false) {
      if (pending) return;
      pending = true;
      const previous = readManifest ? null : latest.current;
      try {
        const commit = (next: Snapshot) => {
          if (
            controller.signal.aborted ||
            routeOf(requested.current) !== requestRoute
          )
            return;
          latest.current = next;
          setSnapshot(next);
          setPlace(requested.current);
        };
        // The sheet is open already. Its words do not wait for the transcripts
        // that they hold.
        if (previous && routes.length > 1 && shown.current === routes[0])
          commit(await load(controller.signal, routes, previous, true));
        const next = await load(controller.signal, routes, previous);
        const finish = () => {
          commit(next);
          if (controller.signal.aborted) return;
          if (readManifest) uncommittedPoll = false;
          if (!previous) setError(false);
        };
        if (
          !controller.signal.aborted &&
          shown.current &&
          shown.current !== routes[0]
        )
          // The new page is there at once, with its scroll position. A view
          // transition would stretch a short page into a tall one.
          flushSync(finish);
        else finish();
      } catch {
        if (!controller.signal.aborted) {
          if (readManifest) uncommittedPoll = false;
          setPlace(requested.current);
          setError(true);
        }
      } finally {
        pending = false;
        if (!controller.signal.aborted && pollDue.current) poll.current();
      }
    }
    poll.current = () => {
      if (pending) {
        pollDue.current = true;
        return;
      }
      pollDue.current = false;
      uncommittedPoll = true;
      void refresh(true);
    };
    void refresh();
    return () => {
      if (uncommittedPoll) pollDue.current = true;
      controller.abort();
      poll.current = () => {};
    };
  }, [load, requestRoute]);
  useEffect(() => {
    const here = () =>
      window.location.pathname + window.location.search + window.location.hash;
    // A reload, a new tab and a link from another site give the page.
    forgetSheet();
    visit({ url: here(), arrival: "load" });
    const moved = (event: Event) => {
      // A link's own entry can raise a late hashchange for the address the
      // page already went to. That is not a move through history.
      if (event.type === "hashchange" && here() === requested.current.url)
        return;
      window.clearTimeout(saving.current);
      const before = requested.current;
      const next: Place = {
        url: here(),
        over: sheetMemory.recall().over?.url,
        arrival: "history",
        restore: true,
      };
      // A sheet that opens or closes leaves its page as it is.
      if (
        (before.over ?? next.over) !== undefined &&
        pageOf(before) === pageOf(next)
      ) {
        next.arrival = "stay";
        // The page marks the issue that was in the sheet last.
        if (next.over === undefined)
          remember({ select: marked.current, y: Math.round(window.scrollY) });
      }
      if (next.over !== undefined) mark(factoryRoute(parts(next.url).path).id);
      visit(next);
    };
    // The page restores its own scroll position: the browser would do it
    // before the page for that address is drawn.
    const restoration = window.history.scrollRestoration;
    window.history.scrollRestoration = "manual";
    const scrolled = () => {
      window.clearTimeout(saving.current);
      const here = () => parts(pageAddress()).path === shown.current;
      if (!here()) return;
      saving.current = window.setTimeout(() => {
        if (here()) remember({ y: Math.round(window.scrollY) });
      }, 150);
    };
    window.addEventListener("popstate", moved);
    window.addEventListener("hashchange", moved);
    window.addEventListener("scroll", scrolled, { passive: true });
    return () => {
      window.clearTimeout(saving.current);
      window.history.scrollRestoration = restoration;
      window.removeEventListener("popstate", moved);
      window.removeEventListener("hashchange", moved);
      window.removeEventListener("scroll", scrolled);
    };
  }, [visit, mark]);
  const ready = snapshot !== null || error;

  /** The issue in the sheet, and the list that the reader reads it in. */
  const entry = snapshot?.index.find(({ issueKey }) => issueKey === openKey);
  const sheet = useMemo(() => {
    if (!snapshot || openKey === undefined || place.over === undefined)
      return undefined;
    const goalId =
      snapshot.index.find(({ issueKey }) => issueKey === openKey)?.goalId ?? "";
    const { list } = sheetMemory.recall();
    const around = listOf(snapshot, openKey, goalId, place.over);
    const stated = new Set(
      snapshot.index
        .filter(({ state }) => state)
        .map(({ issueKey }) => issueKey),
    );
    const keys = (
      around.href !== place.over && list?.includes(openKey)
        ? list
        : around.entries.map(({ issueKey }) => issueKey)
    ).filter((key) => key === openKey || stated.has(key));
    const at = keys.indexOf(openKey);
    return {
      snapshot: load.held(snapshot, openKey),
      previous: keys[at - 1],
      next: at < 0 ? undefined : keys[at + 1],
    };
  }, [load, snapshot, openKey, place.over]);
  const { previous, next } = sheet ?? {};
  useEffect(() => {
    // The issue before and the issue after are here before the reader asks.
    const keys = [next, previous].filter((key) => key !== undefined);
    load.warm(keys, new AbortController().signal);
  }, [load, previous, next]);
  const [opened, setOpened] = useState<{
    path: string;
    origin: Element | null;
    cut: boolean;
  }>();
  const link = useRef<Element | null>(null);
  const before = useRef("");
  useLayoutEffect(() => {
    // The page is there now, so the sheet can grow from its row.
    const cut = before.current !== path;
    before.current = path;
    if (openKey === undefined) return setOpened(undefined);
    const origin = rowOf(openKey, link.current);
    setOpened((last) => ({
      path,
      origin: origin ?? last?.origin ?? null,
      cut,
    }));
  }, [openKey, path, snapshot]);
  useEffect(() => {
    if (opened?.cut) setOpened({ ...opened, cut: false });
  }, [opened]);

  useEffect(() => {
    const named = document.querySelector<HTMLElement>("[data-title]");
    // The story is the section's first page: its tab reads "Factory".
    const name =
      entry?.title ??
      named?.dataset.title ??
      document.querySelector("h1")?.textContent ??
      "Factory";
    document.title = `${name && name !== "Factory" ? `${name} · ` : ""}Factory · jomcgi.dev`;
  }, [snapshot, path, entry]);
  useEffect(() => {
    if (!ready || place.arrival === "stay") return;
    const memory = recall();
    const content = document.getElementById("factory-content");
    const target = hash ? document.getElementById(hash) : null;
    const remembered = place.arrival === "link" ? undefined : memory.y;
    // The row a link back names: the issue in its list, the session in its
    // issue's history.
    const row = memory.select
      ? ([...document.querySelectorAll<HTMLElement>("[data-select]")].find(
          (element) => element.dataset.select === memory.select,
        ) ?? (rowOf(memory.select) as HTMLElement | undefined))
      : undefined;
    if (remembered !== undefined) {
      // Back, Forward and reload return to where the reader was.
      window.scrollTo(0, remembered);
      if (place.arrival === "history") {
        // Back gives the focus to the link that the reader left by.
        const left = row?.matches("a[href]") ? row : undefined;
        (target ?? left ?? content)?.focus({ preventScroll: true });
      }
    } else if (target) {
      target.focus({ preventScroll: true });
      target.scrollIntoView?.();
    } else if (place.arrival === "link" && row) {
      // A link back to a list lands on the row the reader came from.
      row.scrollIntoView?.({ block: "center" });
      (row.querySelector<HTMLElement>(":scope > a") ?? row).focus({
        preventScroll: true,
      });
    } else if (place.arrival !== "load") {
      // A new page starts at its top, with the site header in view.
      window.scrollTo(0, 0);
      content?.focus({ preventScroll: true });
    }
    // A first visit stays where the browser put it, and takes no focus.
  }, [place, hash, ready]);

  /** Makes the history entry for an address the reader goes to from here.
   * A jump within the page keeps its open folds and list lengths. An issue
   * or a session keeps the list of results the reader opened it from. */
  const entryFor = (target: URL, back?: string): Memory => {
    const here = pageAddress();
    const { path, search } = parts(here);
    const memory = recall();
    const next: Memory = {};
    if (target.pathname === path) {
      if (memory.open) next.open = memory.open;
      if (memory.more) next.more = memory.more;
      if (memory.from) next.from = memory.from;
    }
    if (inList(target.pathname)) {
      const from =
        factoryRoute(path).kind === "work"
          ? path + (search && `?${search}`)
          : inList(path)
            ? memory.from
            : undefined;
      if (from) next.from = from;
    }
    // A run keeps the list of the runs, also through the other runs of it.
    if (factoryRoute(target.pathname).kind === "runs") {
      const { kind } = factoryRoute(path);
      const from =
        kind === "experiments"
          ? path + (search && `?${search}`)
          : kind === "runs"
            ? memory.from
            : undefined;
      if (from) next.from = from;
    }
    // Each step on the pages of a session is one more step back to the sheet.
    const { opener } = memory;
    if (opener && factoryRoute(target.pathname).kind === "sessions")
      next.opener = { ...opener, steps: opener.steps + 1 };
    if (back) next.select = back;
    return next;
  };
  const navigate = (event: MouseEvent<HTMLDivElement>) => {
    if (
      event.defaultPrevented ||
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return;
    const anchor = (event.target as Element).closest("a");
    if (!anchor || anchor.target || anchor.hasAttribute("download")) return;
    const url = new URL(anchor.href);
    if (
      url.origin !== window.location.origin ||
      !/^\/factory(?:\/|$)/.test(url.pathname)
    )
      return;
    event.preventDefault();
    follow(anchor, event.currentTarget.matches(".issue-over"));
  };
  /** Goes where a link of the page or of the sheet leads. */
  const follow = (anchor: HTMLAnchorElement, inSheet = false) => {
    const url = new URL(anchor.href);
    window.clearTimeout(saving.current);
    const target = url.pathname + url.search + url.hash;
    const push = (memory: Memory) =>
      window.history.pushState(
        Object.keys(memory).length ? { factory: memory } : null,
        "",
        target,
      );
    const within = url.pathname === window.location.pathname;
    const { over, depth = 0, opener } = sheetMemory.recall();
    if (!over && opener?.path === url.pathname) {
      // The reader came from the sheet, which is still in the history.
      window.history.go(-opener.steps);
      return;
    }
    if (inSheet && within) {
      // A jump in the sheet makes no step for Back.
      window.history.replaceState(window.history.state, "", target);
      visit({ url: target, over: over?.url, arrival: "stay" });
      return;
    }
    if (inSheet) {
      if (over && target === over.url) {
        window.history.go(-depth);
        return;
      }
      sheetMemory.remember({
        y: Math.round(anchor.closest(".sheet-view")?.scrollTop ?? 0),
        left: anchor.getAttribute("href")!,
      });
    } else if (parts(pageAddress()).path === shown.current) {
      const row = anchor.closest<HTMLElement>("[data-select]");
      remember({
        y: Math.round(window.scrollY),
        // The row the reader opens is marked when they come back.
        ...(row && !within ? { select: row.dataset.select } : {}),
      });
    }
    const { kind, id } = factoryRoute(url.pathname);
    if (
      kind === "issues" &&
      !within &&
      // The ways round a page go to pages.
      !anchor.closest(".pager, .trail, [data-return]") &&
      snapshot?.index.some(({ issueKey, state }) => issueKey === id && state)
    ) {
      const list = inSheet ? sheetMemory.recall().list : listAround(anchor);
      if (!inSheet) link.current = anchor;
      const under = pageAddress();
      mark(id);
      push({
        ...entryFor(url),
        over: { url: under, memory: recall() },
        depth: depth + 1,
        ...(list ? { list } : {}),
      });
      visit({ url: target, over: under, arrival: "stay" });
      return;
    }
    push({
      ...entryFor(url, anchor.dataset.return),
      ...(inSheet
        ? { opener: { path: window.location.pathname, steps: 1 } }
        : {}),
    });
    visit({
      url: target,
      // A change of filter keeps the reader's place and focus.
      arrival: within && anchor.closest("[data-stay]") ? "stay" : "link",
    });
  };
  const following = useRef(follow);
  useLayoutEffect(() => {
    following.current = follow;
  });
  /** Shows another issue of the list in the sheet. Back still closes it. */
  const turn = (key: string) => {
    const { over, depth, list, from } = sheetMemory.recall();
    if (!over) return;
    try {
      window.history.replaceState(
        { factory: { over, depth, list, from } },
        "",
        paths.issue(key),
      );
    } catch {
      return;
    }
    mark(key);
    visit({ url: paths.issue(key), over: over.url, arrival: "stay" });
  };

  const actions = useMemo<Actions>(
    () => ({
      go(address, { replace = false, stay = false } = {}) {
        const url = new URL(address, window.location.origin);
        const target = url.pathname + url.search + url.hash;
        if (replace)
          window.history.replaceState(window.history.state, "", target);
        else {
          if (parts(pageAddress()).path === shown.current)
            remember({ y: Math.round(window.scrollY) });
          const memory = recall();
          const within = url.pathname === window.location.pathname;
          window.history.pushState(
            within && memory.more ? { factory: { more: memory.more } } : null,
            "",
            target,
          );
        }
        visit({ url: target, arrival: stay ? "stay" : "link" });
      },
      open: (link) => following.current(link),
      reload() {
        pollDue.current = true;
        poll.current();
      },
      record: load.record,
    }),
    [load, visit],
  );

  const newest = snapshot ? newestEvent(snapshot) : undefined;
  // The runs come from a ledger with times of its own, so their pages say how
  // far that ledger goes and not how far the issues go.
  const ledger = ["experiments", "runs"].includes(factoryRoute(path).kind ?? "")
    ? newestRun(snapshot?.experiments?.runs ?? [])
    : undefined;
  const waited = pathOf(request);
  const section = sectionOf(waited ? factoryRoute(waited).kind : shell);
  const story = snapshot?.story;
  // The publisher's chart notice is for older readers. Overview and Metrics
  // explain their own coverage during the transition, with or without T3 usage.
  // Work, projects and experiments have none of the charts that the notice is about.
  const chartNotice =
    story &&
    (/^The review, speed and token charts count only the factory's own coders\. Their newest data is from \d+ [A-Za-z]+ \d{4}\.$/.test(
      story.notice,
    ) ||
      /^The review and speed charts and the tokens of each merged issue count only the factory's own coders\. Their newest data is from \d+ [A-Za-z]+ \d{4}\. The cache hit rate and the tokens by model also count T3 Code sessions on a workstation, to \d+ [A-Za-z]+ \d{4}\.$/.test(
        story.notice,
      ));
  const { kind } = factoryRoute(path);
  const showNotice =
    story?.notice &&
    !(
      chartNotice &&
      (kind === "work" ||
        kind === "goals" ||
        kind === "experiments" ||
        kind === "runs" ||
        (/^\/factory(?:\/metrics)?\/?$/.test(path) &&
          spansTransition(story.charts.shippedPerWeek, newest)))
    );
  const page = (
    <Shell current="/factory">
      <div className="factory" onClick={navigate} ref={factory}>
        <a className="skip-link" href="#factory-content">
          Skip to factory content
        </a>
        {/* The factory's own bar: its four views, on every page. */}
        <div className="factory-bar">
          <TabList value={section} onChange={() => {}} aria-label="Factory">
            <Tab value="overview" label="Overview" href="/factory" />
            <Tab value="work" label="Work" href={paths.work} />
            <Tab
              value="experiments"
              label="Experiments"
              href={paths.experiments}
            />
            <Tab value="metrics" label="Metrics" href={paths.metrics} />
          </TabList>
          {ledger ? (
            <p className="factory-bar-time">
              Runs to <time dateTime={ledger}>{dataTime(ledger)}</time>
            </p>
          ) : (
            newest && (
              <p className="factory-bar-time">
                Data to <time dateTime={newest}>{dataDay(newest)}</time>
              </p>
            )
          )}
        </div>
        <div id="factory-content" tabIndex={-1}>
          {error && (
            <p role="status" className="unavailable">
              Latest snapshot not available.
              {snapshot
                ? ` Showing the snapshot from ${formatInstant(snapshot.manifest.generatedAt)}.`
                : " Trying again."}
            </p>
          )}
          {snapshot ? (
            <ActionsContext.Provider value={actions}>
              <Pages
                key={path}
                snapshot={snapshot}
                path={path}
                search={search}
                hash={hash}
              />
            </ActionsContext.Provider>
          ) : (
            <PagePending path={waited} shell={shell}>
              {!error && <Pending />}
            </PagePending>
          )}
          {/* It comes with the data, so nothing stands under it. */}
          {showNotice && <p className="notice">{story.notice}</p>}
        </div>
      </div>
    </Shell>
  );
  return (
    <>
      {page}
      {/* Beside the page, which stays as it is under the sheet. */}
      {snapshot && (
        <ActionsContext.Provider value={actions}>
          <IssueSheet
            key={path}
            entry={sheet && opened?.path === path ? entry : undefined}
            hash={open?.hash}
            snapshot={sheet?.snapshot ?? snapshot}
            origin={opened?.origin ?? null}
            cut={opened?.cut ?? false}
            arrival={place}
            back={`Back to ${nameOf(path, snapshot)}`}
            previous={previous}
            next={next}
            onMove={turn}
            onClose={() =>
              window.history.go(-(sheetMemory.recall().depth ?? 1))
            }
            onClick={navigate}
          />
        </ActionsContext.Provider>
      )}
    </>
  );
}

/** The overview and the roots of goals, issues and sessions share this shell. */
export function FactoryPage() {
  return <Factory />;
}
export function FactoryWorkPage() {
  return <Factory shell="work" />;
}
export function FactoryMetricsPage() {
  return <Factory shell="metrics" />;
}
export function FactoryExperimentsPage() {
  return <Factory shell="experiments" />;
}
export function FactoryRunPage() {
  return <Factory shell="runs" />;
}
export function FactoryProjectPage() {
  return <Factory shell="goals" />;
}
export function FactoryIssuePage() {
  return <Factory shell="issues" />;
}
export function FactorySessionPage() {
  return <Factory shell="sessions" />;
}

/** Those pages by the kind that `factoryRoute` gives. */
export const KIND_PAGES: Record<string, () => React.JSX.Element> = {
  work: FactoryWorkPage,
  metrics: FactoryMetricsPage,
  experiments: FactoryExperimentsPage,
  runs: FactoryRunPage,
  goals: FactoryProjectPage,
  issues: FactoryIssuePage,
  sessions: FactorySessionPage,
};
