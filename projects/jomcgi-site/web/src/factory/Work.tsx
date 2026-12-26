import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Button } from "@astryxdesign/core/Button";
import { EmptyState } from "@astryxdesign/core/EmptyState";
import { Heading } from "@astryxdesign/core/Heading";
import { Kbd } from "@astryxdesign/core/Kbd";
import { Selector } from "@astryxdesign/core/Selector";
import { Tab, TabList } from "@astryxdesign/core/TabList";
import { TextInput } from "@astryxdesign/core/TextInput";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import { Row, Rows } from "@homelab/design-system-react";
import { states } from "../../../../factory-storyboard/schema/types";
import {
  formatDate,
  lookup,
  paths,
  projectName,
  type Entry,
  type Snapshot,
} from "./data";
import { recall, useShown } from "./memory";
import { bringRow, useListKeys } from "./moves";
import { LoadNotice, useActions } from "./parts";
import { kitStates, stateInText, stateWord } from "./states";
import {
  inProgress,
  readQuery,
  results,
  sortNames,
  sorts,
  tally,
  workHref,
  type Query,
  type Sort,
} from "./work";

/** The browser shows this many rows, and adds as many on request. */
export const pageSize = 50;

const plural = (count: number, noun: string) =>
  `${count} ${noun}${count === 1 ? "" : "s"}`;

/** What the list holds, in words: the count, the state, the search. */
function summary(query: Query, count: number, project?: string): string {
  const kind = query.unread
    ? `${plural(count, "issue")} did not load`
    : query.state === "In review"
      ? `${plural(count, "issue")} in review`
      : `${plural(count, query.state ? `${stateInText(query.state)} issue` : "issue")}`;
  const where = project ? ` in ${project}` : "";
  const match = query.words.trim()
    ? ` ${count === 1 ? "matches" : "match"} “${query.words.trim()}”`
    : "";
  return `${kind}${where}${match}`;
}
/** An issue as a row of the house kit. Its fact is the day of its merge or of
 * its last event. A list of two projects names the project too: after the title
 * where there is room, and under it on a phone. */
function WorkRow({
  entry,
  project,
  current,
}: {
  entry: Entry;
  project?: string;
  /** The issue that the reader opened last. */
  current: boolean;
}) {
  const { open } = useActions();
  const { issueKey, title, state } = entry;
  const href = paths.issue(issueKey);
  const at = entry.mergedAt ?? entry.updatedAt;
  // The kit has no mark for an issue without a state.
  if (!state)
    return (
      <li className="work-row work-unread" aria-current={current || undefined}>
        <a href={href} aria-label={`${issueKey}: details did not load`}>
          <span className="issue-key">{issueKey}</span> Details did not load
        </a>
      </li>
    );
  return (
    <Row
      className="work-row"
      aria-current={current || undefined}
      href={href}
      state={kitStates[state]}
      id={issueKey}
      title={
        <>
          {title}
          {project && (
            <>
              {" "}
              <span className="work-beside">{project}</span>
            </>
          )}
        </>
      }
      facts={
        <>
          {at && (
            <time dateTime={at}>
              {entry.mergedAt ? "Merged " : ""}
              {formatDate(at)}
            </time>
          )}
          {project && (
            <>
              {" "}
              <span className="work-under">{project}</span>
            </>
          )}
        </>
      }
      onOpen={(row) => open(row.querySelector("a")!)}
    />
  );
}

/** The head of Work. Its number comes with the data. */
export const WorkHead = ({ active }: { active?: number }) => (
  <header className="factory-lead page-lead work-lead" data-title="Work">
    <Heading level={1}>
      Work in progress
      {active !== undefined && (
        <>
          {" "}
          <span className="work-active">{active}</span>
        </>
      )}
    </Heading>
  </header>
);

/** The work browser: one list of issues at a time, chosen by state, words,
 * project and order. The address holds the choice, so a link, a reload and
 * the Back button all return to the same list. */
export function WorkPage({
  snapshot,
  search,
}: {
  snapshot: Snapshot;
  /** The query part of the address. */
  search: string;
}) {
  const { go } = useActions();
  const query = readQuery(search);
  const goals = Object.keys(snapshot.goals);
  const project =
    query.project && lookup(snapshot.goals, query.project) !== undefined
      ? query.project
      : undefined;
  const projectLabel = project
    ? projectName(project, lookup(snapshot.goals, project)?.title)
    : undefined;
  // The counts beside each state answer the same words and project.
  const { counts, unread, total } = tally(
    results(snapshot, { words: query.words, project, sort: "oldest" }),
  );
  const active = snapshot.index.filter(
    (entry) => inProgress(entry) && (!project || entry.goalId === project),
  ).length;
  const found = results(snapshot, { ...query, project });

  // The words the reader types show at once. The address, and with it the
  // list, follows a moment later, in the same history entry.
  const [words, setWords] = useState(query.words);
  const sent = useRef(query.words);
  useEffect(() => {
    // Back or Forward changed the address: the field follows it.
    // The address holds the words without the spaces at their ends.
    if (query.words !== sent.current.trim()) {
      sent.current = query.words;
      setWords(query.words);
    }
  }, [query.words]);
  useEffect(() => {
    if (words === sent.current) return;
    const timer = window.setTimeout(() => {
      // The reader has gone to another page: the words stay unsent.
      if (!/^\/factory\/work\/?$/.test(window.location.pathname)) return;
      sent.current = words;
      go(workHref({ ...query, project, words }), { replace: true, stay: true });
    }, 180);
    return () => window.clearTimeout(timer);
  });

  // One count of rows for each question, kept with the history entry.
  const listId = `work:${workHref({ ...query, project })}`;
  // A return from an issue shows the rows down to that issue's row.
  const selectedKey = recall().select;
  const selected = found.findIndex((entry) => entry.issueKey === selectedKey);
  const [shown, setShown] = useShown(
    listId,
    Math.max(1, Math.ceil((selected + 1) / pageSize)) * pageSize,
  );
  useEffect(() => {
    // The issue in the sheet can go down the list and up again. The rows that
    // are there stay, or the page under the sheet would jump.
    if (shown > (recall().more?.[listId] ?? pageSize)) setShown(shown);
  });
  const list = useRef<HTMLDivElement>(null);
  const tools = useRef<HTMLDivElement>(null);
  const links = () => [
    ...(list.current?.querySelectorAll<HTMLElement>(".work-row > a") ?? []),
  ];
  const [added, setAdded] = useState<{ from: number; count: number }>();
  useEffect(() => {
    if (!added) return;
    // The first new row takes focus, so a keyboard reader goes on from it.
    const row = links()[added.from];
    if (row) bringRow(row, tools.current);
  }, [added]);
  const visible = found.slice(0, shown);
  const showMore = () => {
    const next = Math.min(found.length, shown + pageSize);
    if (next === visible.length) return;
    setAdded({ from: visible.length, count: next - visible.length });
    setShown(next);
  };
  useListKeys({
    search: () => tools.current?.querySelector("input"),
    list: links,
    tools: () => tools.current,
    more: showMore,
  });
  // Another list starts at its first row, under the tools. Back comes after
  // this and gives the scroll place of that list (factory-page.tsx).
  const last = useRef(listId);
  useLayoutEffect(() => {
    if (last.current === listId) return;
    last.current = listId;
    list.current!.dataset.kept = "";
    const { top } = list.current!.getBoundingClientRect();
    const gap = top - tools.current!.getBoundingClientRect().bottom;
    if (gap < 0) window.scrollBy(0, gap);
  }, [listId]);
  const value = query.unread ? "unread" : (query.state ?? "all");
  return (
    <>
      <WorkHead active={active} />
      {unread > 0 && !query.unread && (
        <LoadNotice>
          {unread === 1
            ? "The details of one issue did not load. Its row shows its key only."
            : `The details of ${unread} issues did not load. Their rows show the key only.`}
        </LoadNotice>
      )}
      <div className="work-tools" ref={tools}>
        {/* Each state is a link, so its list has an address. */}
        <TabList
          value={value}
          onChange={() => {}}
          aria-label="Issue state"
          overflow="scroll"
        >
          <Tab
            value="all"
            label="All"
            href={workHref({
              ...query,
              project,
              state: undefined,
              unread: false,
            })}
            endContent={<span className="tab-count">{total}</span>}
            data-stay=""
          />
          {states.map((state) => (
            <Tab
              key={state}
              value={state}
              label={stateWord(state)}
              href={workHref({ ...query, project, state, unread: false })}
              endContent={
                <span className="tab-count">{counts.get(state) ?? 0}</span>
              }
              data-stay=""
            />
          ))}
          {unread > 0 && (
            <Tab
              value="unread"
              label="Did not load"
              href={workHref({
                ...query,
                project,
                state: undefined,
                unread: true,
              })}
              endContent={<span className="tab-count">{unread}</span>}
              data-stay=""
            />
          )}
        </TabList>
        <div className="work-fields">
          <div className="work-search">
            <TextInput
              type="search"
              label="Search issues"
              isLabelHidden
              placeholder="Search by key or title"
              size="lg"
              hasClear
              value={words}
              onChange={setWords}
            />
            {!words && <Kbd className="work-key" keys="/" aria-hidden="true" />}
          </div>
          {goals.length > 1 && (
            <Selector
              label="Project"
              isLabelHidden
              size="lg"
              variant="secondary"
              value={project ?? ""}
              options={[
                { value: "", label: "All projects" },
                ...goals.map((id) => ({
                  value: id,
                  label: projectName(id, lookup(snapshot.goals, id)?.title),
                })),
              ]}
              onChange={(next) =>
                go(workHref({ ...query, project: next || undefined }))
              }
            />
          )}
          <Selector
            label="Order"
            isLabelHidden
            size="lg"
            variant="secondary"
            value={query.sort}
            options={sorts.map((sort) => ({
              value: sort,
              label: sortNames[sort],
            }))}
            onChange={(next) =>
              go(workHref({ ...query, project, sort: next as Sort }), {
                stay: true,
              })
            }
          />
        </div>
        <p className="work-count" role="status">
          {summary(query, found.length, projectLabel)}
          {found.length > 1 && `, ${sortNames[query.sort].toLowerCase()} first`}
          .
        </p>
      </div>
      <div
        className="work-results"
        data-motion="quiet"
        ref={list}
        id="work-results"
      >
        {query.unread && unread > 0 && (
          <LoadNotice>
            The host did not answer for these records. Their rows show the key
            only.
          </LoadNotice>
        )}
        {found.length ? (
          <Rows label="Issues">
            {visible.map((entry) => (
              <WorkRow
                key={entry.issueKey}
                entry={entry}
                current={entry.issueKey === selectedKey}
                project={
                  goals.length > 1 && !project && entry.goalId
                    ? projectName(
                        entry.goalId,
                        lookup(snapshot.goals, entry.goalId)?.title,
                      )
                    : undefined
                }
              />
            ))}
          </Rows>
        ) : (
          <EmptyState
            headingLevel={2}
            title="No issue matches"
            description={
              query.words.trim()
                ? `No ${query.state ? `${stateInText(query.state)} ` : ""}issue has “${query.words.trim()}” in its key or title.`
                : "This list is empty in the published snapshot."
            }
            actions={
              <Button
                label="Show all issues"
                href={workHref({ project, sort: query.sort })}
              />
            }
          />
        )}
        {found.length > visible.length && (
          <div className="records-more">
            <Button
              label={`Show ${Math.min(pageSize, found.length - visible.length)} more`}
              variant="secondary"
              onClick={showMore}
            />
            <p>
              {visible.length} of {found.length} shown
            </p>
          </div>
        )}
        {/* Says what a press of the button did, for a screen reader. */}
        <VisuallyHidden as="p" role="status">
          {added ? `${added.count} more issues shown.` : ""}
        </VisuallyHidden>
      </div>
    </>
  );
}
