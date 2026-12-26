// A list of work as an app writes it. The address says which item is open, and
// the app has a small router of its own: two entries and `popstate`.
import {
  Figure,
  Row,
  Rows,
  Sheet,
  type SheetProps,
  type Strokes,
  useDraw,
} from "@homelab/design-system-react";
import { useEffect, useState } from "react";

type Item = Required<Pick<SheetProps, "id" | "state">> & {
  title: string;
  facts: string;
};

const TITLES = [
  "Healer: retry a dead session",
  "Cache: drop the entries that nobody read for a week, and say how many went",
  "Queue: show why a change left",
  "Planner: read the calendar of the night crew",
];
const STATES = ["running", "review", "queued", "blocked"] as const;
const ITEMS: Item[] = Array.from({ length: 40 }, (_, i) => ({
  id: `JOB-${140 - i}`,
  state: STATES[i % 4]!,
  title: TITLES[i % 4]!,
  facts: `opened ${28 - (i % 28)} Nov, night crew`,
}));

const columns: Strokes = (part, { out }) =>
  [...part.querySelectorAll("rect")].map((mark, i) => ({
    mark,
    frames: { transform: ["scaleY(0)", "none"] },
    time: 420,
    delay: i * 30,
    easing: out,
  }));
/** A chart of the app, which draws once. */
const Days = () => (
  <div className="days" ref={useDraw<HTMLDivElement>(columns)}>
    <svg viewBox="0 0 200 50" role="img" aria-label="3, 5, 2 and 4 runs">
      {[3, 5, 2, 4].map((runs, i) => (
        <rect
          key={i}
          x={i * 50}
          y={50 - runs * 10}
          width={40}
          height={runs * 10}
          fill="currentColor"
        />
      ))}
    </svg>
  </div>
);

const LIST = "/work";
const addressOf = (id: string) => `${LIST}/${id}`;
/** The row of an address, when the list has it. */
const rowOf = (path: string) =>
  document.querySelector(`.row > a[href="${path}"]`)?.parentElement;

export function Work() {
  const [path, setPath] = useState(location.pathname);
  const [row, setRow] = useState<Element | null>();
  /** Shows the item of an address, from its row. */
  const show = (to: string) => {
    if (to !== LIST) setRow(rowOf(to));
    setPath(to);
  };
  useEffect(() => {
    const read = () => show(location.pathname);
    // The first address can be one of an item. Then its row is there now.
    read();
    addEventListener("popstate", read);
    return () => removeEventListener("popstate", read);
  }, []);

  const at = ITEMS.findIndex(({ id }) => addressOf(id) === path);
  /** Another item in the same entry, so Back closes the sheet from each one. */
  const turnTo = (item?: Item) =>
    item &&
    (() => {
      history.replaceState(history.state, "", addressOf(item.id));
      show(addressOf(item.id));
    });
  const close = () => {
    if (history.state?.overList) return history.back();
    // The reader came straight to this address, so no entry has the list.
    history.replaceState(null, "", LIST);
    show(LIST);
  };
  const item = ITEMS[at];
  return (
    <>
      <Rows label="Work of the night crew">
        {ITEMS.map((each) => (
          <Row
            key={each.id}
            href={addressOf(each.id)}
            {...each}
            onOpen={(element) => {
              history.pushState({ overList: true }, "", addressOf(each.id));
              setRow(element);
              setPath(addressOf(each.id));
            }}
          />
        ))}
      </Rows>
      <Sheet
        {...(item ?? ITEMS[0]!)}
        open={!!item}
        onClose={close}
        origin={row}
        back="Back to Work"
        route={[
          { name: "Queue", state: "done" },
          { name: "Working", state: "now" },
          { name: "Review", state: "next" },
          { name: "Shipped", state: "next" },
        ]}
        onPrevious={turnTo(ITEMS[at - 1])}
        onNext={turnTo(ITEMS[at + 1])}
      >
        <p>
          12 of 12 checks passed on the branch night-crew/
          {item?.id.toLowerCase()}.
        </p>
        <p>
          The session stops when its host goes away. The healer starts it again
          from the last step that it saved, and it writes the reason in the
          list.
        </p>
        <Figure
          claim="The item ran each day"
          source="Source: planted · Runs · 2026"
          chart={<Days />}
        />
        <label>
          A note <input name="note" />
        </label>
        <p>
          <a href="/runs">The runs of this item</a>
        </p>
        {Array.from({ length: 12 }, (_, i) => (
          <p key={i}>Step {i + 1} saved its place, and the next one read it.</p>
        ))}
        <div className="actions">
          <button type="button" className="btn primary">
            Stop the work
          </button>
        </div>
      </Sheet>
    </>
  );
}
