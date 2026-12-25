// The action bar of a decision page: a choice, the answer line and its copy.
// pieces/actionbar.css has the markup.

/**
 * The host of a page that has no server: the state is in memory, and an
 * action has its effect here. The bar talks only to this interface.
 */
class LocalHost {
  #values = new Map();
  #listeners = [];

  state = {
    get: (path) => this.#values.get(path),
    set: (path, value) => {
      this.#values.set(path, value);
      for (const [at, listener] of this.#listeners)
        if (at === path) listener(value);
    },
    subscribe: (path, listener) => this.#listeners.push([path, listener]),
  };

  dispatch({ type, payload }) {
    if (type === "decision.choose")
      this.state.set(`decision.${payload.decision}`, payload.option);
  }
}

const NOTES = {
  chosen: "To answer, paste this line in the chat.",
  copied: "Copied. Paste the line in the chat.",
  refused: "The line is selected. Copy it, then paste it in the chat.",
};

/** Selects the line and copies it. Returns whether the browser took it. */
async function copyLine(line) {
  getSelection().selectAllChildren(line);
  try {
    await navigator.clipboard.writeText(line.textContent);
    return true;
  } catch {
    // The sandbox of an artifact can refuse the clipboard, and a page without
    // https has none. This older way copies the selection.
    return document.execCommand("copy");
  }
}

Kit.piece(".actionbar[data-decision]", (bar) => {
  const host = new LocalHost();
  const { decision } = bar.dataset;
  const path = `decision.${decision}`;
  const find = (selector) => bar.querySelector(selector);
  const choices = [...bar.querySelectorAll("[data-option]")];
  const line = find(".readout");
  const copy = find(".actionbar-copy > .btn");
  const note = find(".copy-note");
  const more = document.querySelector(".answer");

  function write() {
    const option = host.state.get(path);
    if (!option) return;
    const { value } = choices.find((el) => el.dataset.option === option);
    const added = more?.querySelectorAll('[aria-pressed="true"], :checked');
    line.textContent = `Decision ${decision}: ${[
      `${option}, ${value}`,
      ...[...(added ?? [])].map((el) => el.value).filter(Boolean),
    ].join("; ")}`;
    note.textContent = NOTES.chosen;
  }

  host.state.subscribe(path, (option) => {
    for (const el of choices) {
      el.setAttribute("aria-pressed", String(el.dataset.option === option));
      // A page has one primary button. After the choice it is the copy.
      el.classList.remove("primary");
    }
    copy.classList.add("primary");
    copy.parentElement.hidden = false;
    for (const el of document.querySelectorAll(".option[data-option]"))
      el.toggleAttribute("data-chosen", el.dataset.option === option);
    write();
  });

  for (const el of choices) {
    el.setAttribute("aria-pressed", "false");
    el.addEventListener("click", () =>
      host.dispatch({
        type: "decision.choose",
        payload: { decision, option: el.dataset.option },
      }),
    );
  }
  more?.addEventListener("change", write);
  copy.addEventListener("click", async () => {
    note.textContent = NOTES[(await copyLine(line)) ? "copied" : "refused"];
  });

  find(".actionbar-how").hidden = true;
  find(".actions").hidden = false;
  if (more) more.hidden = false;
});
