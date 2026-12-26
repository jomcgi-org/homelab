// The parts in a page with React, for the browser tests.
import { flushSync } from "react-dom";
import { createRoot, hydrateRoot, type Root } from "react-dom/client";
import { type Drawing, Pair, Scene, type SceneProps, Story } from "./parts.tsx";

/** The number of animations of the page at each press on a chart. */
const presses: number[] = [];
const onPress = () => {
  presses.push(document.getAnimations().length);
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
