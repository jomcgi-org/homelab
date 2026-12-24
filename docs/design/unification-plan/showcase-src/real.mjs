// Writes the real pages of rounds six and seven from content/real-snapshot.json
// and content/real-units.json: content/real-runbook.html, real-story.html,
// real-grid.html and real-work.html. Each fact of a page comes from the files
// that capture.mjs wrote. See HOOKS.md "Real pages".
//   node real.mjs               write the four pages
//   node real.mjs real-story    write only this page
// Run it after a capture, then build.
import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
const C = join(dirname(fileURLToPath(import.meta.url)), 'content', '/');
const f = JSON.parse(readFileSync(`${C}real-snapshot.json`, 'utf8'));
const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/ \u2014 /g, ', ');
/** A long path can break after a slash or an underscore. */
const path = (s) => esc(s).replace(/([/_])(?=\w)/g, '$1<wbr>');
const md = (s) => path(s).replace(/`([^`]+)`/g, '<code>$1</code>').replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
const at = (iso) => new Date(iso);
const long = (iso) => `${at(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' })}, ${at(iso).toISOString().slice(11, 16)} UTC`;
const only = process.argv.slice(2);
const put = (name, html) => { if (!only.length || only.includes(name)) writeFileSync(`${C}${name}.html`, html); };

/* ---- runbook ---- */
{
  const b = f.runbook, { grant, window: win } = b.metric, last = b.values.at(-1)[1], reset = new Date(b.reset * 1000).toISOString().replace('.000Z', '+00:00');
  const clock = (t) => new Date(t * 1000).toISOString().slice(11, 16);
  const fives = b.values.filter((_, i) => i % 5 === 0);
  const text = b.words.split('OPERATOR STEPS\n')[1].replace(/\n/g, ' ');
  const steps = text.split(/(?<=\.) (?=[A-Z])/);
  put('real-runbook', `<main class="page" data-page="real-runbook">
  <header class="hero">
    <p class="kicker"><span class="kicker-name">Runbook</span> <span class="kicker-rev">test values</span></p>
    <h1>FactoryCodexQuotaLow</h1>
    <p class="lede">The values on this page are test values. The limit and the steps are from the runbook.</p>
    <dl class="meta">
      <div data-k="state"><dt>Check</dt><dd><span class="state" data-state="failed">Fail</span></dd></div>
      <div data-k="grant"><dt>Grant</dt><dd>${grant}</dd></div>
      <div data-k="window"><dt>Window</dt><dd>${win}</dd></div>
      <div data-k="reset"><dt>Reset</dt><dd><time datetime="${reset}">${long(reset)}</time></dd></div>
    </dl>
  </header>

  <section class="section">
    <div class="section-head"><h2>Current check</h2></div>
    <div class="section-body">
      <dl class="stats">
        <div class="stat lead">
          <dt>${grant}, ${win}</dt>
          <dd class="value">${last}</dd>
          <dd class="delta">limit ${b.limit}</dd>
        </div>
      </dl>
    </div>
  </section>

  <section class="section">
    <div class="section-head"><h2>Operator steps</h2></div>
    <div class="section-body">
      <ol class="steps">
${steps.map((s) => `        <li><p>${md(s)}</p></li>`).join('\n')}
      </ol>
    </div>
  </section>

  <div class="split">
    <section class="section">
      <div class="section-head"><h2>Past hour</h2></div>
      <div class="section-body">
        <figure class="figure">
          <figcaption class="claim">${b.values[0][1]} to ${last}</figcaption>
          <table class="table" data-chart="line" data-focal="${grant}, ${win}" data-target="${b.limit}" data-target-label="limit ${b.limit}">
            <caption>Past hour, every five minutes, UTC</caption>
            <thead><tr><th scope="col">Time</th><th scope="col" class="num">${grant}, ${win}</th></tr></thead>
            <tbody>
${fives.map(([t, v]) => `              <tr><th scope="row">${clock(t)}</th><td class="num">${v}</td></tr>`).join('\n')}
            </tbody>
          </table>
          <p class="source">${grant}, ${win} · every five minutes, UTC</p>
        </figure>
      </div>
    </section>

    <section class="section">
      <div class="section-head"><h2>Codex grant windows</h2></div>
      <div class="section-body">
        <dl class="spec">
          <div><dt>${grant}, ${win}</dt><dd><strong>${last}%</strong></dd></div>
          <div><dt>Reset</dt><dd><time datetime="${reset}">${long(reset)}</time></dd></div>
        </dl>
      </div>
    </section>
  </div>
</main>
`);
}

/* ---- parts that two pages share ---- */
const STATE = { Working: 'running', 'In review': 'review', Shipped: 'shipped', Stopped: 'stopped' };
const issueUrl = (key) => `https://jomcgi.dev/factory/issues/${key}`, prUrl = (n) => `https://github.com/jomcgi-org/homelab/pull/${n}`;
const units = JSON.parse(readFileSync(`${C}real-units.json`, 'utf8')).units;
const link = (url, text, cls = '') => `<a${cls ? ` class="${cls}"` : ''} href="${url}" target="_blank" rel="noopener">${text}</a>`;
function row(r, body) {
  const facts = r.merged ? `merged ${r.merged}` : `opened ${r.opened}`;
  return `          <li class="row" data-id="${r.key}">
            <details>
              <summary><span class="state" data-state="${STATE[r.state]}">${r.state}</span><span class="row-id">${r.key}</span><span class="row-title">${path(r.title)}</span><span class="row-facts">${facts}</span><span class="chev" aria-hidden="true"></span></summary>
              <div class="row-body">
${body ?? spec(r)}
              </div>
            </details>
          </li>`;
}
const actions = (r) => `                <div class="actions">${r.pullRequests.map((p) => link(prUrl(p.number), `PR #${p.number}`, 'btn')).join('')}${link(issueUrl(r.key), r.key, 'btn')}</div>`;
function spec(r) {
  const list = [['Opened', r.opened], ...(r.merged ? [['Merged', r.merged]] : []), ...r.pullRequests.map((p) => ['Pull request', `#${p.number} ${path(p.title)}`]), ...(r.reviews ? [['Review rounds', r.reviews]] : [])];
  return `                <dl class="spec">${list.map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl>
${actions(r)}`;
}

/* ---- story ---- */
{
  const s = f.story, [lede, updated] = s.lede.split(' Updated '), num = (n, name) => s.figures.find((x) => x.name === name);
  const ranked = Object.entries(s.states).sort((a, b) => b[1] - a[1]);
  const table = (fig, attrs, { heads, indent = 10 } = {}) => {
    const pad = ' '.repeat(indent);
    return `${pad}<table class="table" ${attrs}>
${pad}  <caption>${fig.caption}</caption>
${pad}  <thead><tr><th scope="col">${fig.head[0]}</th>${(heads ?? fig.head.slice(1).map((h) => `<th scope="col" class="num">${h}</th>`)).join('')}</tr></thead>
${pad}  <tbody>
${fig.rows.map(([k, ...v]) => `${pad}    <tr><th scope="row">${k}</th>${v.map((x) => `<td class="num">${x}</td>`).join('')}</tr>`).join('\n')}
${pad}  </tbody>
${pad}</table>`;
  };
  const figure = (name, attrs, opts) => {
    const fig = num(0, name);
    return `        <figure class="figure">
          <figcaption class="claim">${fig.headline}</figcaption>
${table(fig, attrs, opts)}
          <p class="source">${fig.caption}${fig.measured ? ` · ${fig.measured}` : ''}</p>
        </figure>`;
  };
  const burn = num(0, 'Scope and delivery'), end = burn.rows.at(-1);
  const rowsOf = (state) => f.work.rows.filter((r) => r.state === state).slice(0, 5);
  const bars = `      <div class="split">
      <div class="meter" data-value="${s.states.Shipped}" data-max="${f.work.total}" data-unit="issues"><p class="meter-label"><b>${s.project.label.split(' ')[0]}</b> ${s.project.label.split(' ').slice(1).join(' ')}</p></div>
      <figure class="figure">
        <table class="table" data-chart="hbars" data-focal="Shipped">
          <caption>Issues by state</caption>
          <thead><tr><th scope="col">State</th><th scope="col" class="num">Issues</th></tr></thead>
          <tbody>
${ranked.map(([k, v]) => `            <tr><th scope="row">${k}</th><td class="num">${v}</td></tr>`).join('\n')}
          </tbody>
        </table>
      </figure>
      </div>
`;
  // Each issue is one square of a unit plot, and one line of the list under it.
  const grid = `      <figure class="figure">
        <figcaption class="claim"><b>${s.project.label.split(' ')[0]}</b> ${s.project.label.split(' ').slice(1).join(' ')}</figcaption>
        <table class="table" data-chart="units" data-list="issues" data-hint="Touch a square to read its issue and see its links.">
          <caption>Issues by state</caption>
          <thead><tr><th scope="col">State</th><th scope="col" class="num">Issues</th></tr></thead>
          <tbody>
${Object.entries(s.states).map(([k, v]) => `            <tr data-state="${STATE[k]}"><th scope="row">${k}</th><td class="num">${v}</td></tr>`).join('\n')}
          </tbody>
        </table>
        <p class="source">${s.grid}</p>
        <details class="units">
          <summary><span>${f.work.total} issues</span><span class="chev" aria-hidden="true"></span></summary>
          <ol id="issues">
${units.map(([key, state, title, opened, merged, links]) => `<li class="unit-mark" data-state="${STATE[state]}"${links ? ` data-links="${links.join(' ')}"` : ''}>${link(issueUrl(key), key)} <b>${state}</b>${title && ` <span>${path(title)}</span>`} <small>opened ${opened}</small>${merged ? ` <small>merged ${merged}</small>` : ''}</li>`).join('\n')}
          </ol>
        </details>
      </figure>
`;
  for (const [name, project] of [['real-story', bars], ['real-grid', grid]]) put(name, `<main class="page" data-page="${name}">
  <header class="hero">
    <p class="kicker"><span class="kicker-name">Factory</span> <span class="kicker-rev">jomcgi.dev</span></p>
    <h1><em>${s.title.split(' issues')[0]}</em> issues shipped.</h1>
    <p class="lede">${lede}</p>
    <dl class="meta">
      <div data-k="project"><dt>Project</dt><dd>${s.project.name}</dd></div>
      <div data-k="state"><dt>State</dt><dd><span class="state" data-state="running">${s.project.state}</span></dd></div>
      <div data-k="as-of"><dt>Updated</dt><dd>${updated.replace(/\.$/, '')}</dd></div>
    </dl>
  </header>

  <section class="section">
    <div class="section-head quiet"><h2>The project</h2></div>
    <div class="section-body">
${project}    </div>
  </section>

  <section class="section">
    <div class="section-head"><h2>The numbers</h2></div>
    <div class="section-body">
${figure('Scope and delivery', 'data-chart="line" data-focal="Merged"', { heads: [`<th scope="col" class="num" data-label="${end[1]} merged">Merged</th>`, `<th scope="col" class="num" data-label="${end[2]} scope">Scope</th>`] })}
      <div class="grid two">
${figure('Merged per week', 'data-chart="bars" data-focal-at="7 Dec"')}
${figure('Issue-to-merge time', 'data-chart="hbars" data-focal="6–12 h"')}
      </div>
      <div class="grid two">
${figure('Review rounds per PR', 'data-chart="bars" data-focal-at="2"')}
${figure('First-pass review rate', 'data-chart="bars" data-focal-at="7 Dec"')}
      </div>
    </div>
  </section>

  <div class="split">
${s.lists.map(({ title, count }) => `    <section class="section">
      <div class="section-head"><h2>${title} <span class="count">${count}</span></h2></div>
      <div class="section-body">
        <ul class="rows">
${rowsOf(title === 'Work in progress' ? 'Working' : 'Shipped').map((r) => row(r)).join('\n')}
        </ul>
      </div>
    </section>`).join('\n')}
  </div>
</main>
`);
}

/* ---- work ---- */
{
  const w = f.work, i = f.issue, s = f.story;
  const parts = i.description.split(/\n\n(?=\*\*)/).map((p) => { const [, name, rest] = /^\*\*([^*:]+):\*\*\s*([\s\S]*)$/.exec(p.trim()); return [name, rest.trim()]; });
  const list = (rest) => `<ul>${rest.split('\n').map((l) => `<li>${md(l.replace(/^- \[.\] /, ''))}</li>`).join('')}</ul>`;
  const reviews = i.timeline.filter((e) => e.kind === 'review');
  const finding = (text) => {
    const [summary, read, ...rest] = text.split('\n\n');
    const found = rest.filter((p) => p.startsWith('- **')).map((p) => /^- \*\*(\w+)\*\* (?:`([^`]+)` )?([\s\S]+?) \(`[^`]+`\): ([\s\S]+)$/.exec(p));
    return { summary, read, found };
  };
  const fold = (name, text) => `\n                    <details class="payload"><summary><span>${name}</span><span class="chev" aria-hidden="true"></span></summary>${text}</details>`;
  const pr = i.pullRequests[0], when = (kind) => i.timeline.find((e) => e.kind === kind).at;
  const body = `                <dl class="spec"><div><dt>Opened</dt><dd>${long(when('opened'))}</dd></div><div><dt>Merged</dt><dd>${long(when('merged'))}</dd></div><div><dt>Pull request</dt><dd>#${pr.number} ${path(pr.title)}</dd></div></dl>
                <h3>Brief</h3>
                <dl class="spec over">${parts.map(([k, v]) => `<div><dt>${k}</dt><dd>${/^- \[/.test(v) ? list(v) : md(v)}</dd></div>`).join('')}</dl>
                <h3>Review rounds</h3>
                <ol class="timeline">
${reviews.map((e) => { const { summary, read, found } = finding(e.findings); return `                  <li><time datetime="${e.at}">${long(e.at)}</time><h3>Review round ${e.round}: ${e.outcome}</h3><p>${esc(summary)}</p>${found.map(([, sev, file, title, more]) => fold(`<b>${sev[0].toUpperCase()}${sev.slice(1)}</b> ${md(title)}`, `${file ? `<p><code>${path(file)}</code></p>` : ''}<p>${md(more)}</p>`)).join('')}${fold('What the reviewer read', `<p>${md(read)}</p>`)}</li>`; }).join('\n')}
                </ol>
${actions(i)}`;
  const states = Object.keys(STATE), slug = (x) => x.toLowerCase().replace(' ', '-');
  put('real-work', `<main class="page" data-page="real-work">
  <header class="hero">
    <p class="kicker"><span class="kicker-name">Factory</span> <span class="kicker-rev">jomcgi.dev</span></p>
    <h1>Work in progress <em>${s.lists[0].count}</em></h1>
    <dl class="meta">
      <div data-k="project"><dt>Project</dt><dd>${s.project.name}</dd></div>
      <div data-k="as-of"><dt>Updated</dt><dd>${s.lede.split(' Updated ')[1].replace(/\.$/, '')}</dd></div>
    </dl>
  </header>

  <section class="section">
    <div class="section-head quiet"><h2>Work</h2></div>
    <div class="section-body">
      <div class="board" data-tabs>
        <div class="tabs tall" role="tablist" aria-label="Issue state">
${states.map((x, k) => `          <button type="button" role="tab" id="tab-${slug(x)}" aria-controls="panel-${slug(x)}" aria-selected="${!k}"${k ? ' tabindex="-1"' : ''}>${x} <span class="count">${s.states[x]}</span></button>`).join('\n')}
        </div>
        <div class="filterbar">
          <label class="field"><span>Search by key or title</span><input type="search" data-filter-text autocomplete="off" spellcheck="false" /></label>
        </div>
        <p class="readout" aria-live="polite">${states[0]}: ${w.rows.filter((r) => r.state === states[0]).length} of ${s.states[states[0]]} shown.</p>
${states.map((x, k) => { const rows = w.rows.filter((r) => r.state === x); return `        <div role="tabpanel" id="panel-${slug(x)}" aria-labelledby="tab-${slug(x)}" data-name="${x}" data-total="${s.states[x]}" data-stop="${x === 'Stopped' ? '' : x}" tabindex="-1">
          <ul class="rows">
${rows.map((r) => row(r, r.key === i.key ? body : undefined)).join('\n')}
          </ul>
          <p class="empty" hidden>No row in ${x} matches. Clear the search to see all ${rows.length}.</p>
        </div>`; }).join('\n')}
      </div>
    </div>
  </section>
</main>
`);
}
