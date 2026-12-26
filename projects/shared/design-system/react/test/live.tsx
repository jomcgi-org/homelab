// The parts in a page with React, for the browser tests.
import { flushSync } from "react-dom";
import { createRoot, hydrateRoot, type Root } from "react-dom/client";
import {
  type Answering,
  Answers,
  type Drawing,
  Pair,
  Scene,
  type SceneProps,
  Story,
  unitList,
  Units,
  type UnitsProps,
} from "./parts.tsx";

/** The number of animations of the page at each press on a chart. */
const presses: number[] = [];
const onPress = () => {
  presses.push(document.getAnimations().length);
};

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

let root: Root | undefined;
const place = () => document.querySelector("main") as HTMLElement;
const show = (page: React.ReactNode) => {
  root ??= createRoot(place());
  flushSync(() => root?.render(page));
};

const live = {
  presses,
  scene: (props: SceneProps) => show(<Scene {...props} onPress={onPress} />),
  story: (charts: Drawing[], sheet?: string) =>
    show(<Story charts={charts} sheet={sheet} />),
  answers: (charts: Answering[], level?: SceneProps["level"]) =>
    show(<Answers charts={charts} level={level} />),
  opened,
  /** Makes a list before a test takes the time of its plot. */
  makeList: (count: number) => unitList(count).length,
  holds,
  units: ({ opens, links, ...props }: Sent) =>
    show(
      <Units
        {...props}
        links={links && new Map(links)}
        onHold={(id) => holds.push(id)}
        onOpen={opens ? onOpen : undefined}
      />,
    ),
  hydrateUnits: (props: UnitsProps) => {
    root = hydrateRoot(place(), <Units {...props} />);
  },
  /** Removes all that the page shows. */
  clear: () => show(null),
  pair: (framed?: boolean) => show(<Pair framed={framed} />),
  /** Takes over the markup of the server. */
  hydrate: (props: SceneProps) => {
    root = hydrateRoot(place(), <Scene {...props} onPress={onPress} />);
  },
};
export type Live = typeof live;
Object.assign(globalThis, { live });
