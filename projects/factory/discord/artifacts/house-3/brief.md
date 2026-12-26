Design brief for artifact pages (house-3)

A page answers one question for one reader, who opens it on a phone first. Pick the archetype from the question, call the template tool with its name, and replace the content of that page. Keep the head exactly as it is, but for the title: one link to the kit style sheet and one script. Keep data-motion on the html element: the kit reads from it how much the page moves. Add no other file, style or script.

Pick the archetype:
- "What happened, and is it good?" A status update, an incident review, test evidence, a before-and-after proof. (report)
- "How does it work?" A mechanism, a plan with owners, the timeline of a delivery. (explainer)
- "What do I pick, and why?" Two to four options and one recommendation. (decision)
- "What needs me now?" Work that a person opens many times a day. (console)
- One finding inside a chat reply is not a page. Answer with one image or one figure.

Seven kinds of page start from one of these templates:
- Status update: report, with no added piece.
- Incident review: report, with a timeline (ol.timeline).
- Test evidence: report, with a table that has the result of each test as a word in its row: Passed, Failed or Skipped. A result is a word in a cell, not a state mark.
- Before-and-after proof: report, with two figures side by side (div.grid.two).
- Plan: explainer, with steps that name their owners (ol.steps).
- Timeline of a delivery: explainer, with a timeline (ol.timeline).
- Decision card: decision, with no added piece.

The template "charts" shows each chart form. Copy a figure from it into any page.

The first phone screen, 390 px wide, shows:
- report: the claim with its numbers, and the lead number.
- explainer: the claim, and the first step of the path.
- decision: the question, and the recommended option.
- console: the count that needs action, and its first rows.

Rules:
- The h1 is a claim with its numbers, such as "148 PRs merged; review rounds fell to 1.4 per PR". It is not a topic. The lede says in one or two sentences why it matters.
- Put the key numbers of the h1 and of each figure claim in em, one or two phrases of a few words each, and the kit draws the marker under them.
- One idea for each section. A section has an h2 of two to six words.
- Delete each block that the content does not need. Leave no sample text.
- A number that matters is a stat (two to four in a page), a chart, or a cell of a table. Do not put a row of numbers in a paragraph.
- A figure has a claim of 8 to 14 words with its numbers, one chart or one flow, and a source line with the source, the metric, the unit and the dates. A figure with a flow needs no source line.
- A chart is a table in the page, and the kit draws it. Pick the form from the comparison. Over time: a line. Against a peer: paired columns, ranked bars or small multiples. Against a whole: a meter. Exact numbers: a table with bars. A page has at most two charts, unless the page is about the data. Two figures side by side that show one thing before and after count as one chart, and they have one scale.
- One series or one row is focal: the one that the claim is about. Each chart form has a limit for its series: line 2, paired 2, bars 1, hbars 1, multiples 12. Paired needs both of its series, and multiples gives each series a panel. When a chart has two or more series, each has its name on the drawing.
- Bars and columns start at zero. A missing value is a cell with the words "no data", never a zero.
- A flow has at most 12 nodes, a verb on each edge and one focal node. For more, use steps. A flow takes the full width, not a half of div.grid.two.
- A state is a mark with its word: Queued, Running, In review, Merging, Merged, Shipped, Blocked, Failed or Stopped. Use these words only for a state of work. A data-state stands only on .state and on a step.
- Merging: approved, and in the merge queue. Stopped: the work ended before it shipped, and nothing failed. A blocked item still waits. A stopped item does not.
- A change has a sign and words, such as "+23 on last week". The recommended option says "Recommended". Colour is never the only carrier.
- Text is short. A callout has one or two sentences. An option has at most five points for it and five against it.
- A table has a thead with th scope="col". A number is td.num, and a sentence is td.prose. For records on a phone, use table.stack with data-label on each td.
- A list holds at most 2,000 items. If the page does not hold each item, p.more says how many are not there.
- A page has one foot. It names the source, the metric, the as-of time and the author.
- Write a date as a time element with datetime. Give data-fresh to each as-of time, in the hero and in the foot (P7D for a weekly report), so that an old page says its age.
- Say in its place what you could not get. A part with no item takes data-load="empty" and a p.why that names what you looked for and the period. A part that you could not fill takes data-load="failed", p.state[data-state="failed"] with the words "No data", and the cause in p.why. "No data" is the one other word that a state mark takes. Never fill a gap with a number that you did not read.
- The page reads in full without script, and it prints. Nothing in it needs a hover.

Not this:
- No class that is not in this brief.
- No colour, font, radius, shadow, gradient or animation of your own. The kit has them.
- No emoji and no icon. A word does the work.
- No uppercase label, no card around a section, no pill.
- No sentence that tells the reader how to use the page, and no sentence about the page itself.
- No link to an outside file, font or CDN. It does not load.
- Say the takeaway once.

What a page does not write:
- Elements: style, svg, math, iframe, frame, object, embed, applet, portal, noscript, base, font, center, marquee, blink, big, tt, strike, basefont. A chart is a table, and a flow is ol.flow.
- Attributes: style, align, valign, bgcolor, background, border, cellpadding, cellspacing, color, face, hspace, vspace, nowrap.
- Attributes on a part of a table, an hr or a pre: width, height.
- Script: no script element but the one kit script, no attribute such as onclick, and no address that starts with javascript:.
- Head: no meta with http-equiv. The one style link has rel="stylesheet", with no media and no disabled.

Pieces (the templates show them in use):
- main.page > header.hero, section.section (div.section-head > h2, span.head-fact; div.section-body), footer.foot
- header.hero > p.kicker (span.kicker-name, span.kicker-rev), h1, p.lede, dl.meta > div > dt, dd
- dl.stats > div.stat[.lead] > dt, dd.value, dd.delta
- figure.figure > figcaption.claim, one chart or flow, p.source. Two side by side: div.grid.two > figure.figure
- table.table[data-chart="line|bars|paired|hbars|multiples"] > caption, thead, tbody. data-focal names the focal series, or the focal row of hbars. data-focal-at names the focal row of bars and paired. data-unit is the unit. data-label on a th is the name that the drawing prints
- a line also takes data-target, data-target-label, data-note-at (a row), data-note and data-range="Low High" (two columns). Each row has a date: a time element, or data-at on the tr
- div.meter[data-value][data-max][data-unit] > p.meter-label, which says the value and the unit in words
- table.table[data-bars][data-sort] for exact numbers: th.num[data-bar] gives its column bars, th[aria-sort="descending"] names the order of the rows, and tr[data-focal] is the focal row
- ol.flow > li.node[data-role="focal"] > span.node-no, span.node-name, span.node-note. li.edge > span, the verb. li.group[aria-label] > ol, a real boundary. Under the list: table.key > th > span.node-no, td.prose
- ol.steps > li[data-state="done|now|next"] > h3, p, span.step-state with Done, Now or Next. The step that is now has aria-current="step". Three to six steps. In a plan the p starts with the owner, in an em
- ol.timeline > li > time, h3, p
- div.compare > article.option[.pick][data-option] > p.pick-word, h3 > span.option-key, p.option-sub, ul.pros, ul.cons. The recommended option is the first
- div.actionbar[data-decision] holds the answer, after the section with the options: p.actionbar-how, div.actions[hidden] > button.btn[data-option][value], p.readout, div.actionbar-copy[hidden] > button.btn, p.copy-note. More choices before it: div.answer[hidden] > div.seg, label.field, label.toggle
- div.board > div.tabs[hidden], div.filterbar[hidden], p.readout, then for each tab section > h3, ul.rows, p.empty[hidden], p.more
- ul.rows > li.row > details > summary (span.state, span.row-id, span.row-title, span.row-facts, span.chev), div.row-body > dl.spec
- div.filterbar > div.seg[data-filter], label.field > input[data-filter="text"], label.toggle > input[data-filter]. A filter with the name project reads data-project of each li.row
- dl.spec > div > dt, dd
- aside.callout[data-tone="note|good|warn|bad"] > strong.callout-title, p
- div.table-wrap[tabindex="0"][role="region"][aria-label] > table.table[.stack]
- div.code-box > p.code-title, pre.code[tabindex="0"][role="region"][aria-labelledby] > code
- span.state[data-state="queued|running|review|merging|merged|shipped|blocked|failed|stopped"] holds the word of its state. The word of review is In review
- button.btn[.primary] (one primary in a page), div.seg[role="group"] > button[aria-pressed], label.toggle > input, span, label.field > span, input or select
- footer.foot > dl.prov > div > dt, dd

Before you put the page, check it: the claim has a number, each figure has a claim and a source line, each state has its word, and the first phone screen shows what this brief names for its archetype.
