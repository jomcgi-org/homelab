// A story with each place that a page of pages/ does not use yet: numbers in
// text that roll, the ways on under the sheet, a comment, a pair with one
// comment, one number, and the three marks of a row.
import { figure, head, hostPage, SLOTS } from "./host.mjs";
import { foldRows, lineRows, linkRows } from "./sheet-page.mjs";

const count = (text) => `<span data-roll><span>${text}</span></span>`;
const says = (claim, comment = "") =>
  figure("", SLOTS)
    .replace("></figcaption>", `>${claim}</figcaption>${comment}`)
    .replace(
      / data-part="trend"| data-fresh="PT15M"|<p class="why">.*<\/p>/g,
      "",
    );
export const COMMENT =
  '<p class="comment">The night crew closed the <a href="#gate">old gate</a>, and the queue got short.</p>';

export const HERO = `<header class="hero">
  <p class="kicker"><span class="kicker-name">Night crew</span><span class="kicker-rev">22 Dec</span></p>
  <h1><em>${count("1,018")}</em> of <em>${count("1,367")} parcels</em> arrived</h1>
  <p class="lede">Each parcel has one square, and a reader can open it.</p>
  <dl class="meta"><div><dt>Period</dt><dd>One week</dd></div></dl>
  <div class="actions"><a class="btn primary" href="#work">See the work</a><a href="#numbers">Numbers</a><a href="#how">How it works</a></div>
</header>`;

/** The page at a level of motion. */
export const storyPage = (level = "") =>
  hostPage(
    `${HERO}
    <section class="section">${head("Numbers", "one week").replace("<h2", '<h2 id="numbers" tabindex="-1"')}
      <div class="section-body">
        <dl class="stats"><div class="stat lead"><dt>Slots in use</dt><dd class="value">22</dd><dd class="delta">+8 on <a href="#day">the day</a> before</dd></div></dl>
        ${says("Slots in use rose <em>from 14 to 22</em>", COMMENT)}
        <div class="grid two">${says(`<em>${count("22")} slots</em> at nine`, COMMENT)}${says("The same five hours, and a claim that has more words than the one beside it has")}</div>
      </div>
    </section>
    <section class="section">${head("Work", "at this moment")}
      <div class="section-body">${foldRows().replaceAll(/<p>(.*?)<\/p>/g, '<dl class="spec"><div><dt>Checks</dt><dd>$1</dd></div></dl>')}${linkRows()}${lineRows()}</div>
    </section>`,
  ).replace("<html", `<html${level && ` data-motion="${level}"`}`);
