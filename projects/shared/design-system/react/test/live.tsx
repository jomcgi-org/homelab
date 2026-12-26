// The parts in a page with React, for the browser tests.
import { StrictMode } from "react";
import { flushSync } from "react-dom";
import { createRoot, hydrateRoot, type Root } from "react-dom/client";
import {
  type Answering,
  Answers,
  type Drawing,
  Pair,
  ReactList,
  ReactSheet,
  Scene,
  type SceneProps,
  Story,
  unitList,
  Units,
  type UnitsProps,
  TableScene,
  type TableSceneProps,
} from "./parts.tsx";
import { Page } from "../src/index.ts";
import { Charted, Floor, type Given } from "./part-page.tsx";
import { ReadyPage, type ReadyProps } from "./ready-page.tsx";

/** The number of animations of the page at each press on a chart. */
const presses: number[] = [];
const onPress = () => {
  presses.push(document.getAnimations().length);
};

/** The names of the parts that a reader loaded again. */
const retried: string[] = [];

/** What a unit plot gave to its caller: the id, and the text of the link. */
const opened: [id: string, link: string | null][] = [];
const onOpen: UnitsProps["onOpen"] = (id, link) => {
  opened.push([id, link.textContent]);
};

/** What a unit plot said that the reader holds. */
const holds: (string | undefined)[] = [];
/** The props of a unit plot, as a test can send them to the page. */
type Sent = Omit<UnitsProps, "links"> & {
  opens?: boolean;
  links?: [id: string, names: string[]][];
};

type ListName = Parameters<typeof ReactList>[0]["name"];

let root: Root | undefined;
const place = () => document.querySelector("main") as HTMLElement;
const show = (page: React.ReactNode) => {
  root ??= createRoot(place());
  flushSync(() => root?.render(page));
};

const unitsOf = ({ opens, links, ...props }: Sent) => (
  <Units
    {...props}
    links={links && new Map(links)}
    onHold={(id) => holds.push(id)}
    onOpen={opens ? onOpen : undefined}
  />
);

const live = {
  presses,
  scene: (props: SceneProps) => show(<Scene {...props} onPress={onPress} />),
  story: (charts: Drawing[], sheet?: string) =>
    show(<Story charts={charts} sheet={sheet} />),
  /** Charts that answer, and a unit plot after them. */
  answers: (charts: Answering[], level?: SceneProps["level"], units?: Sent) =>
    show(
      <>
        <Answers charts={charts} level={level} />
        {units && unitsOf(units)}
      </>,
    ),
  /** Figures in ready HTML, and a unit plot after them. */
  ready: (props: ReadyProps, units?: Sent) =>
    show(
      <>
        <ReadyPage {...props} />
        {units && unitsOf(units)}
      </>,
    ),
  /** The same in the strict mode of React. */
  strictReady: (props: ReadyProps) =>
    show(
      <StrictMode>
        <ReadyPage {...props} />
      </StrictMode>,
    ),
  hydrateReady: (props: ReadyProps) => {
    root = hydrateRoot(place(), <ReadyPage {...props} />);
  },
  opened,
  /** Makes a list before a test takes the time of its plot. */
  makeList: (count: number) => unitList(count).length,
  holds,
  units: (props: Sent) => show(unitsOf(props)),
  hydrateUnits: (props: UnitsProps) => {
    root = hydrateRoot(place(), <Units {...props} />);
  },
  /** Removes all that the page shows. */
  clear: () => show(null),
  pair: (framed?: boolean) => show(<Pair framed={framed} />),
  retried,
  /** Three parts. A press on "Try again" loads their data. */
  floor: (given: Given): void =>
    show(
      <Floor
        {...given}
        onRetry={(name) => {
          retried.push(name);
          live.floor({ ...given, load: "loading", cause: undefined });
        }}
      />,
    ),
  /** One chart, in a figure or in a part. */
  charted: (as: Parameters<typeof Charted>[0]["as"]) =>
    show(<Charted as={as} />),
  hydrateFloor: (given: Given) => {
    root = hydrateRoot(place(), <Floor {...given} />);
  },
  /** A list of `kit/test/row-forms.mjs`. With `item` its sheet opens from the row
   * of that place, and the call returns while the sheet moves. */
  list: (name: ListName, item?: number, title = "An item") => {
    const page = (row?: Element | null) => (
      <Page motion="quiet">
        <ReactList name={name} />
        <ReactSheet
          {...{ state: undefined, id: undefined, title }}
          open={row !== undefined}
          origin={row}
        >
          <div className="room" />
        </ReactSheet>
      </Page>
    );
    if (!document.querySelector(".sheet[open]")) show(page());
    if (item !== undefined) show(page(document.querySelectorAll(".row")[item]));
  },
  hydrateList: (name: ListName) => {
    root = hydrateRoot(place(), <ReactList name={name} />);
  },
  /** Takes over the markup of the server. */
  hydrate: (props: SceneProps) => {
    root = hydrateRoot(place(), <Scene {...props} onPress={onPress} />);
  },
  table: (props: TableSceneProps) => show(<TableScene {...props} />),
  hydrateTable: (props: TableSceneProps) => {
    root = hydrateRoot(place(), <TableScene {...props} />);
  },
};
export type Live = typeof live;
Object.assign(globalThis, { live });
