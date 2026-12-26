import { type ReactNode, useEffect, useState } from "react";
import { useDraw } from "./draw.ts";
import { type RootProps, rootProps } from "./root.ts";
import { useSlide } from "./slide.ts";
import { cellStrokes } from "./strokes.ts";

// The bars and the sort follow kit/src/script/table-bars.js. Change a rule or a
// word there first.

/** A cell that the table can read, for its bar or for a sort: a text, or a text
 * with the element that shows it, such as a link. */
export type TableText =
  string | { text: string; show: (text: string) => ReactNode };

/** A column of a table. The cells of the first one are the names of the rows. */
export type TableColumn = {
  head: string;
  /** The name of each cell in a record: `stack`. */
  label?: string;
} & (
  | {
      /** Its cells are sentences. */
      kind?: "prose";
      bar?: undefined;
    }
  | {
      /** Its cells are numbers, such as "1,234" or "92%". */
      kind: "number";
      /** Each number has a bar from zero, in proportion to the largest one. */
      bar?: boolean;
    }
);

export interface TableRow<Cell = TableText> {
  /** One for each column. */
  cells: readonly Cell[];
  /** The row that the claim is about. */
  focal?: boolean;
}

export interface TableOrder {
  /** The place of the column, from 0. */
  column: number;
  order: "ascending" | "descending";
}

/** With `stack` each row is a record on a narrow page, and its head is not in
 * sight. So each cell needs a label, and no head can sort. */
type Shape =
  | {
      stack: true;
      columns: readonly [
        name: TableColumn,
        ...others: (TableColumn & { label: string })[],
      ];
      sort?: undefined;
    }
  | { stack?: false; columns: readonly TableColumn[] };

/** A table with no bar and no sort reads no cell, so a cell can be anything. */
type Content =
  | {
      columns: readonly (TableColumn & { bar?: false })[];
      rows: readonly TableRow<ReactNode | TableText>[];
      sort?: undefined;
    }
  | {
      rows: readonly TableRow[];
      /** Each head is a button that sorts. When the order of the rows is a sort
       * already, this says which one. */
      sort?: true | TableOrder;
    };

export type TableProps = {
  /** The name of the box, which scrolls when the page is too narrow. */
  label: string;
  caption?: ReactNode;
} & Shape &
  Content &
  RootProps;

type Cell = ReactNode | TableText;
const isText = (cell: Cell): cell is Exclude<TableText, string> =>
  typeof cell === "object" && cell !== null && "show" in cell;

const plain = (text: string) => text.replace(/\s+/g, " ").trim();
const textOf = (cell: Cell) =>
  plain(isText(cell) ? cell.text : typeof cell === "string" ? cell : "");
/** "1,234", "92%" and a minus sign give a number. Other words give NaN. */
const numberOf = (cell: Cell) =>
  parseFloat(textOf(cell).replaceAll(",", "").replace("−", "-"));
const known = Number.isFinite;

/** The number of each row and the largest one, or nothing when the column can
 * have no bars. */
function scaleOf(rows: readonly TableRow<Cell>[], k: number) {
  const values = rows.map(({ cells }) => numberOf(cells[k]));
  const max = Math.max(...values.filter(known));
  if (!known(max) || values.some((value) => value < 0)) return undefined;
  return { values, max };
}

/** The rows in another order. Rows that are equal keep the order of the author,
 * and a row with no number is last in both orders. */
function sorted(
  rows: readonly number[],
  cellOf: (row: number) => Cell,
  isNumber: boolean,
  { order }: TableOrder,
) {
  const turn = order === "ascending" ? 1 : -1;
  const byNumber = (a: number, b: number) => {
    const [x, y] = [numberOf(cellOf(a)), numberOf(cellOf(b))];
    return known(x) && known(y)
      ? turn * (x - y)
      : Number(known(y)) - Number(known(x));
  };
  const byText = (a: number, b: number) =>
    turn *
    textOf(cellOf(a)).localeCompare(textOf(cellOf(b)), "en", { numeric: true });
  return rows.toSorted(isNumber ? byNumber : byText);
}

const Bar = ({ width, role }: { width: number; role: "focal" | "ink" }) => (
  <svg className="cell-bar" aria-hidden="true">
    <rect className="bar" width={`${width}%`} height="100%" data-role={role} />
  </svg>
);

/** Rows of numbers or of words. A column can have bars, and the table can
 * sort. */
export function Table({
  label,
  caption,
  columns,
  rows,
  stack,
  sort,
  ...root
}: TableProps) {
  const [pressed, setPressed] = useState<TableOrder>();
  const draw = useDraw<HTMLTableElement>(cellStrokes);
  const [body, leave] = useSlide(pressed);
  const heads: readonly TableColumn[] = columns;
  const all: readonly TableRow<Cell>[] = rows;

  const hasBars = heads.some(({ bar }) => bar);
  const hasFocal = all.some(({ focal }) => focal);
  const scales = heads.map(({ bar }, k) => (bar ? scaleOf(all, k) : undefined));
  const faults = heads
    .filter(({ bar }, k) => bar && !scales[k])
    .map(({ head }) => `Bars of "${head}": no number, or one under zero`)
    .join("\n");
  useEffect(() => {
    if (faults) console.error(faults);
  }, [faults]);

  const now = pressed ?? (typeof sort === "object" ? sort : undefined);
  const isNumber = (k: number) => heads[k]?.kind === "number";
  const press = (column: number) => {
    // The first press puts the largest number first, or the names from A to Z.
    const up =
      now?.column === column ? now.order !== "ascending" : !isNumber(column);
    leave();
    setPressed({ column, order: up ? "ascending" : "descending" });
  };
  const places = [...all.keys()];
  const inOrder =
    sort && pressed
      ? sorted(
          places,
          (i) => all[i]?.cells[pressed.column],
          isNumber(pressed.column),
          pressed,
        )
      : places;

  let said = "";
  if (pressed) {
    const up = pressed.order === "ascending";
    const order = isNumber(pressed.column)
      ? `${up ? "smallest" : "largest"} first`
      : up
        ? "A to Z"
        : "Z to A";
    said = `Sorted by ${plain(heads[pressed.column]?.head ?? "")}, ${order}.`;
  }

  return (
    <>
      <div
        {...rootProps("table-wrap", { ...root, "aria-label": label })}
        role="region"
        tabIndex={0}
      >
        <table
          className={stack ? "table stack" : "table"}
          data-bars={hasBars ? "" : undefined}
          data-sort={sort ? "" : undefined}
          ref={hasBars ? draw : undefined}
        >
          {caption !== undefined && <caption>{caption}</caption>}
          <thead>
            <tr>
              {heads.map(({ head, kind, bar }, k) => (
                <th
                  key={k}
                  scope="col"
                  className={kind === "number" ? "num" : undefined}
                  data-bar={bar ? "" : undefined}
                  aria-sort={sort && now?.column === k ? now.order : undefined}
                >
                  {sort ? (
                    <button
                      type="button"
                      className="sort"
                      onClick={() => press(k)}
                    >
                      {plain(head)}
                    </button>
                  ) : (
                    head
                  )}
                </th>
              ))}
            </tr>
          </thead>
          <tbody ref={body}>
            {inOrder.map((i) => {
              const { cells, focal } = all[i]!;
              return (
                <tr key={i} data-focal={focal ? "" : undefined}>
                  {heads.map(({ kind, label: name }, k) => {
                    const cell: Cell = cells[k];
                    const scale = scales[k];
                    const value = scale?.values[i];
                    const isGap = value !== undefined && !known(value);
                    const Tag = k ? "td" : "th";
                    return (
                      <Tag
                        key={k}
                        scope={k ? undefined : "row"}
                        className={
                          [kind === "number" ? "num" : kind, isGap ? "gap" : ""]
                            .filter(Boolean)
                            .join(" ") || undefined
                        }
                        data-label={stack && k ? name : undefined}
                      >
                        {isText(cell) ? cell.show(cell.text) : cell}
                        {scale && value !== undefined && !isGap && (
                          <Bar
                            width={(value / (scale.max || 1)) * 100}
                            role={!hasFocal || focal ? "focal" : "ink"}
                          />
                        )}
                      </Tag>
                    );
                  })}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {sort && (
        <p className="sort-status" role="status" aria-live="polite">
          {said}
        </p>
      )}
    </>
  );
}
