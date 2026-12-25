// The one global of the kit. A piece with behaviour gets a file of its own in
// this folder and registers here. The page reads in full without this script.
const ready =
  document.readyState === "loading"
    ? new Promise((done) =>
        document.addEventListener("DOMContentLoaded", done, { once: true }),
      )
    : Promise.resolve();

globalThis.Kit = Object.freeze({
  /** Calls `setup` once for each element of the selector, in page order. */
  piece(selector, setup) {
    ready.then(() => {
      for (const element of document.querySelectorAll(selector)) setup(element);
    });
  },
  /** The chart forms, by the name in data-chart. README.md, "Add a chart form". */
  charts: new Map(),
});
