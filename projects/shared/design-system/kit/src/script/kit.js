// The one global of the kit. A piece with behaviour gets a file of its own in
// this folder and registers here. The page reads in full without this script.
const ready =
  document.readyState === "complete"
    ? Promise.resolve()
    : new Promise((done) =>
        document.addEventListener("DOMContentLoaded", done, { once: true }),
      );

globalThis.Kit = Object.freeze({
  /** Calls `setup` once for each element of the selector, in page order. */
  piece(selector, setup) {
    ready.then(() => {
      for (const element of document.querySelectorAll(selector)) setup(element);
    });
  },
});
