// A board: its tabs, and the filter of its rows. pieces/tabs.css has the markup.
// A board with no filter bar has its tabs only.

/** A section with no id gets one, so its tab can name it. */
let made = 0;

/** Text in one line and in small letters: a title can wrap in the source. */
const plain = (text) => text.replace(/\s+/g, " ").trim().toLowerCase();

/** What a control of the filter bar asks for. An empty text asks for nothing. */
function askOf(control) {
  if (control.matches(".seg"))
    return control.querySelector('[aria-pressed="true"]').value;
  if (control.type === "checkbox") return control.checked ? control.value : "";
  return plain(control.value);
}

function matches(row, key, value) {
  if (key !== "text") return row.dataset[key] === value;
  const [id, title] = [".row-id", ".row-title"].map(
    (part) => row.querySelector(part)?.textContent ?? "",
  );
  return plain(`${id} ${title}`).includes(value);
}

/** The rows of a section. An empty part can still have the rows of its frame. */
const rowsOf = (panel) =>
  panel.closest('[data-load="empty"]')
    ? []
    : [...panel.querySelectorAll(".row")];

/** The tab of one section, made from its heading. */
function tabOf(panel) {
  const heading = panel.querySelector("h3");
  if (!panel.id) panel.id = `board-panel-${(made += 1)}`;
  const tab = document.createElement("button");
  const count = document.createElement("span");
  tab.type = "button";
  tab.id = `${panel.id}-tab`;
  tab.setAttribute("role", "tab");
  tab.setAttribute("aria-controls", panel.id);
  count.className = "count";
  tab.append(heading.textContent.trim());
  // Only a panel with a list of rows has a count.
  if (panel.querySelector(".rows")) tab.append(" ", count);
  heading.hidden = true;
  panel.setAttribute("role", "tabpanel");
  panel.setAttribute("aria-labelledby", tab.id);
  const rows = rowsOf(panel);
  return { panel, tab, count, rows, empty: panel.querySelector(".empty") };
}

Kit.piece(".board", (board) => {
  const list = board.querySelector(".tabs");
  const bar = board.querySelector(".filterbar");
  const readout = board.querySelector(".readout");
  const controls = bar ? [...bar.querySelectorAll("[data-filter]")] : [];
  const parts = [...board.querySelectorAll(":scope > section")].map(tabOf);
  let selected = parts[0];

  function tell() {
    const total = selected.rows.length;
    const shown = selected.rows.filter((row) => !row.hidden).length;
    readout.textContent = controls.some(askOf)
      ? `${shown} of ${total} rows ${shown === 1 ? "matches" : "match"}.`
      : total === 1
        ? "The 1 row shows."
        : `All ${total} rows show.`;
  }

  function filter() {
    const asked = controls
      .map((control) => [control.dataset.filter, askOf(control)])
      .filter(([, value]) => value);
    for (const { rows, count, empty } of parts) {
      let shown = 0;
      for (const row of rows) {
        row.hidden = !asked.every(([key, value]) => matches(row, key, value));
        if (!row.hidden) shown += 1;
      }
      count.textContent = asked.length
        ? `${shown} of ${rows.length}`
        : rows.length;
      if (empty) empty.hidden = shown > 0 || !rows.length;
    }
    // The readout is empty until the reader sets a filter.
    if (readout && (asked.length || readout.textContent)) tell();
  }

  function select(part) {
    selected = part;
    for (const { panel, tab } of parts) {
      const on = tab === part.tab;
      tab.setAttribute("aria-selected", String(on));
      tab.tabIndex = on ? 0 : -1;
      panel.hidden = !on;
    }
    // Only the row scrolls, and the end of the tab before stays in view.
    list.scrollLeft = part.tab.offsetLeft - list.offsetLeft - 32;
    if (readout?.textContent) tell();
  }

  function clear() {
    for (const control of controls)
      if (control.matches(".seg"))
        control.querySelector('button[value=""]').click();
      else if (control.type === "checkbox") control.checked = false;
      else control.value = "";
    filter();
    // The button that had the focus is gone.
    selected.tab.focus({ preventScroll: true });
  }

  list.append(...parts.map(({ tab }) => tab));
  parts.forEach((part, i) => {
    part.tab.addEventListener("click", () => select(part));
    part.tab.addEventListener("keydown", (event) => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey)
        return;
      const to = {
        ArrowRight: (i + 1) % parts.length,
        ArrowLeft: i - 1,
        Home: 0,
        End: -1,
      }[event.key];
      if (to === undefined) return;
      event.preventDefault();
      select(parts.at(to));
      parts.at(to).tab.focus({ preventScroll: true });
    });
    part.empty?.querySelector("button")?.addEventListener("click", clear);
  });
  // A segmented control sends `change`. A field and a toggle send `input`.
  bar?.addEventListener("input", filter);
  for (const control of controls)
    if (control.matches(".seg")) control.addEventListener("change", filter);

  // A host can write other rows while the part of the board loads.
  document.addEventListener("kit:state", ({ target }) => {
    if (!target.contains(board)) return;
    for (const part of parts) part.rows = rowsOf(part.panel);
    filter();
  });

  list.hidden = false;
  if (bar) bar.hidden = false;
  select(selected);
  // A browser can keep what the reader typed when the page loads again.
  filter();
});
