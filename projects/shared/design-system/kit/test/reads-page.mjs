// A village seed library. Its server writes the tabs and the first list.
import { KIT_JS } from "./host.mjs";
import { KIT_CSS } from "./rules.mjs";

const seeds = ["Runner bean", "Garden pea", "Sweet corn", "Marrow", "Leek"];
const packets = Array.from(
  { length: 30 },
  (_, i) =>
    `<li class="row"><a href="#packet-${i + 1}">
    <span class="row-title">${seeds[i % seeds.length]}</span>
    <span class="row-facts">Packet ${i + 1}</span>
    <span class="chev" aria-hidden="true"></span>
  </a></li>`,
).join("");

export const readsPage = () => `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Willow End seed library</title>
  <link rel="stylesheet" href="${KIT_CSS}">
  <script defer src="${KIT_JS}"></script>
</head>
<body>
  <div class="page console">
    <header class="console-head">
      <nav class="console-links" aria-label="Village"><a href="#garden">Village garden</a></nav>
      <h1>Willow End seed library</h1>
      <div class="console-scope"><p>Find seeds to collect from the <a href="#hall">village hall</a>.</p></div>
    </header>
    <main>
      <div class="tabs" data-wrap role="tablist" aria-label="Seed library">
        <button id="stock" role="tab" type="button" aria-controls="packets" aria-selected="true">Seeds in stock <span class="count">30</span></button>
        <button id="gifts" role="tab" type="button" aria-controls="donations" aria-selected="false" tabindex="-1">Recent donations <span class="count">2</span></button>
        <button id="check" role="tab" type="button" aria-controls="dates" aria-selected="false" tabindex="-1">When to sow</button>
      </div>
      <p class="tools-hint" id="hint">Search by plant name.</p>
      <div class="tools">
        <div class="tools-choices">
          <label class="field"><span>Source</span>
            <select><option>All gardens</option><option>The gardens behind the old school</option></select>
          </label>
          <label class="field"><span>Season</span>
            <select><option>All year</option><option>Spring</option></select>
          </label>
        </div>
        <div class="tools-find">
          <form class="tools-search">
            <div class="field"><input type="search" aria-label="Find seeds" aria-describedby="hint" placeholder="Find seeds"></div>
          </form>
          <div class="tools-line">
            <p class="readout" data-bounded role="status" aria-live="polite">30 packets in stock.</p>
            <button class="btn" type="button">Next page</button>
            <button class="btn" type="button">All seeds</button>
          </div>
        </div>
      </div>
      <div id="packets" role="tabpanel" aria-labelledby="stock">
        <section class="section">
          <div class="section-head"><h2>Packets</h2></div>
          <div class="section-body"><ul class="rows">${packets}</ul></div>
        </section>
      </div>
      <div id="donations" role="tabpanel" aria-labelledby="gifts" hidden>
        <section class="section">
          <div class="section-head"><h2>Donations</h2></div>
          <div class="section-body"><p>Two families gave seeds this week.</p></div>
        </section>
      </div>
      <div id="dates" role="tabpanel" aria-labelledby="check" hidden>
        <form class="field-row">
          <label class="field"><span>Plant name</span><input type="text" value="Runner bean"></label>
          <button class="btn" type="submit">Check</button>
        </form>
        <section class="section">
          <p class="readout" data-bounded role="status" aria-live="polite">Sow runner beans in May.</p>
        </section>
      </div>
    </main>
    <footer class="console-foot">
      <p>Counts come from the <a href="#register">seed register</a>.</p>
      <p>Last count on 12 March.</p>
    </footer>
  </div>
</body>
</html>`;
