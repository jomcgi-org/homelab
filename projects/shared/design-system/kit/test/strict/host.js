// The script of the page. The kit shows the state of a part, and this script
// gets the data, writes it into the markup and sets the state.

/** What each part does with its data. */
const WRITERS = {
  space: (part, { free }) => {
    part.querySelector("#free").textContent = free;
  },
  checks: (part, { lists }) => {
    for (const [id, rows] of Object.entries(lists))
      part.querySelector(`#${id} > .rows`).replaceChildren(...rows.map(rowOf));
  },
};

/** A fold row of the kit from the template of the page. */
function rowOf({ state, word, id, title, facts, body }) {
  const row = document.querySelector("#row").content.cloneNode(true);
  const write = (selector, text) => {
    row.querySelector(selector).textContent = text;
  };
  row.querySelector(".state").dataset.state = state;
  write(".state", word);
  write(".row-id", id);
  write(".row-title", title);
  write(".row-facts", facts);
  write(".row-body > p", body);
  return row;
}

async function load(part) {
  const { part: name } = part.dataset;
  part.dataset.load = "loading";
  try {
    const answer = await fetch(`${name}.json`);
    if (!answer.ok) throw new Error(`${name}: ${answer.status}`);
    const data = await answer.json();
    WRITERS[name](part, data);
    part.dataset.at = data.at;
    delete part.dataset.load;
  } catch {
    part.dataset.cause = "source";
    part.dataset.load = "failed";
  }
}

document.addEventListener("kit:retry", ({ target }) => load(target));
addEventListener("load", () =>
  load(document.querySelector('[data-part="checks"]')),
);
