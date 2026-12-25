// A table with a bar beside each number, and a table that sorts.
// pieces/table-bars.css has the markup.
const NS = "http://www.w3.org/2000/svg";

const textOf = (element) => element.textContent.replace(/\s+/g, " ").trim();
/** "1,234", "92%" and a minus sign give a number. Other words give NaN. */
const numberOf = (cell) =>
  parseFloat(textOf(cell).replaceAll(",", "").replace("−", "-"));
const known = Number.isFinite;
const headsOf = (table) => [...table.tHead.rows[0].cells];
const rowsOf = (table) => [...table.tBodies[0].rows];

Kit.piece("table[data-bars]", (table) => {
  const rows = rowsOf(table);
  const focal = rows.some((row) => "focal" in row.dataset);
  headsOf(table).forEach((head, k) => {
    if (!("bar" in head.dataset)) return;
    const values = rows.map((row) => numberOf(row.cells[k]));
    const max = Math.max(...values.filter(known));
    // An error on the console is a fault of the page checks.
    if (!known(max) || values.some((value) => value < 0)) {
      console.error(`Bars of "${textOf(head)}": no number, or one under zero`);
      return;
    }
    rows.forEach((row, i) => {
      if (!known(values[i])) {
        row.cells[k].classList.add("gap");
        return;
      }
      const svg = document.createElementNS(NS, "svg");
      const bar = document.createElementNS(NS, "rect");
      svg.setAttribute("class", "cell-bar");
      svg.setAttribute("aria-hidden", "true");
      bar.setAttribute("class", "bar");
      bar.setAttribute("width", `${(values[i] / (max || 1)) * 100}%`);
      bar.setAttribute("height", "100%");
      bar.dataset.role = !focal || "focal" in row.dataset ? "focal" : "ink";
      svg.append(bar);
      row.cells[k].append(svg);
    });
  });
});

Kit.piece("table[data-sort]", (table) => {
  if (table.classList.contains("stack")) {
    console.error("data-sort on a table.stack, which hides its head");
    return;
  }
  const heads = headsOf(table);
  // Each sort starts from the order of the author.
  const rows = rowsOf(table);
  // The mark of a head shows the order. A screen reader hears it from here.
  const status = document.createElement("p");
  status.className = "sort-status";
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");
  (table.closest(".table-wrap") ?? table).after(status);
  heads.forEach((head, k) => {
    const name = textOf(head);
    const numeric = rows.some((row) => row.cells[k].classList.contains("num"));
    const button = document.createElement("button");
    button.type = "button";
    button.className = "sort";
    button.append(name);
    head.replaceChildren(button);
    button.addEventListener("click", () => {
      const was = head.getAttribute("aria-sort");
      const up = was ? was !== "ascending" : !numeric;
      const turn = up ? 1 : -1;
      const byNumber = (a, b) => {
        const [x, y] = [a, b].map((row) => numberOf(row.cells[k]));
        // A row with no number is last in both orders.
        return known(x) && known(y) ? turn * (x - y) : known(y) - known(x);
      };
      const byText = (a, b) =>
        turn *
        textOf(a.cells[k]).localeCompare(textOf(b.cells[k]), "en", {
          numeric: true,
        });
      // motion.js reads the places of the rows here, before they move.
      table.dispatchEvent(new Event("kit:sort", { bubbles: true }));
      table.tBodies[0].append(...rows.toSorted(numeric ? byNumber : byText));
      for (const each of heads) each.removeAttribute("aria-sort");
      head.setAttribute("aria-sort", up ? "ascending" : "descending");
      const order = numeric
        ? `${up ? "smallest" : "largest"} first`
        : up
          ? "A to Z"
          : "Z to A";
      status.textContent = `Sorted by ${name}, ${order}.`;
    });
  });
});
