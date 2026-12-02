# Factory UX review, 2 December 2026

## Problem

The public factory preview loses navigation context across lists, issues and transcripts. Counts differ without explanation, and review details expose raw Markdown.

Reviewed [next.jomcgi.dev/factory](https://next.jomcgi.dev/factory) in its live browser UI.
The observed snapshot was dated **2 December 2026, 21:40 UTC**. The desktop viewport was **1363 × 936 CSS pixels**.

## Goal

Make navigation intuitive and each interaction predictable. Use clear typography and layout to lead readers from current work to the delivered change.

## Design direction

- Compose the overview to fit one ordinary desktop viewport.
- Keep context and navigation stable on issue and transcript pages. Give the reading area an explicit scroll owner.
- Place reusable components in defined slots at each breakpoint. Allow natural flow on small, short or zoomed screens.
- Add factory-local **Overview / Work / Metrics** navigation and a clear **Explore work** action.
- Preserve the result set, filters, selected issue, scroll position and session state when returning.
- Retain the existing monochrome palette, blue status accent, breadcrumbs, chart tables and code-copy feedback.

Proposed navigation:

```mermaid
flowchart TD
  O["Overview"] --> W["Work"]
  O --> M["Metrics"]
  W --> I["Issue"]
  I --> S["Session"]
  I -->|Restore results| W
  S -->|Restore issue context| I
```

## Files

- [Visual report with 11 embedded screenshots](factory-ux-review-2026-12-02.html). Download and open the HTML file in a browser.
- [Interactive layout proposal](layout-proposal.html). Download and open it to try the desktop and phone variants.
- [Layout proposal source](layout-proposal.fragment.html).
- [Individual screenshots](screenshots/).

The prototype uses sample records from the observed snapshot. Its navigation operates locally. It does not change the live factory.

## Findings

P1 findings should be fixed before calling the experience polished. P2 findings belong in the next design pass. These are review priorities.
### F01 · P1 · Make the numbers tell one coherent story

**Observed.** The overview headline and legend show 260 shipped. Its project card and delivery chart show 277; the project page shows 260 / 466 (56%) immediately above a chart saying 277 / 466. Work in progress says 83, while the visible Working, In review and In merge queue counts total 78. These were simultaneous observations, not a comparison between audit dates.

**Effect.** A reader cannot tell whether these are different definitions, stale values, or incomplete data. The interface presents them as directly comparable.

**Change.** Define each metric and its population. Use the same snapshot and definition wherever a measure repeats. Distinguish current workflow state from historical merged outcomes if that is intentional. Keep summary totals available when individual details fail. Explain incomplete coverage beside affected values.

**Done when.** Within one published snapshot, identical labels and scopes agree. Different populations are explicitly named. The five visible workflow counts plus an unavailable/unknown count reconcile with the total of 466.

![Overview headline, project card and chart; project top in screenshot 10.](screenshots/01-overview.jpg)
### F02 · P1 · Treat missing details as a recoverable state

**Observed.** 59 mosaic links had no data-state, and the project page contained 59 “Issue HOME-… not available” messages. Following HOME-49 opened “Record not available”. Browser evidence also recorded several factory object requests returning HTTP 429. This establishes a loading problem during this session; it does not establish why every record was missing or prove that the published snapshot itself was incomplete.

**Effect.** The page becomes a long wall of repeated failures. It also tells the reader the record does not exist when the evidence may instead be a failed detail request.

**Change.** Separate not published, loading, temporarily unavailable, and genuinely unknown routes. Keep identifiers and summary metadata in the list, group unavailable records into one disclosure, and offer a bounded retry where recovery is possible. Return to the originating project/filter from the detail error. Investigate request concurrency and caching before attributing the cause.

**Done when.** A simulated 429 preserves usable summary counts, explains the temporary problem once, and offers retry. A true missing record has an accurate message. Returning restores the prior list and position.

![Repeated unavailable rows on the project page; HOME-49 error in screenshot 08.](screenshots/11-unavailable-list.jpg)
### F03 · P1 · Give the landing screen an obvious next step

**Observed.** At a 1363 × 936 CSS-pixel viewport, an 88px headline and a large mosaic dominate the opening screen. “The project” begins near the bottom. Five charts precede the work lists. There is no factory-local Overview / Work / Metrics navigation or primary “Explore work” action.

**Effect.** The visual is attractive, but people must discover that the squares are links or scroll to find the work. New visitors have no clear guided path.

**Change.** Keep the black, white and blue identity. Introduce a compact factory shell, one short proposition, and a clear Explore work action. Show a latest delivery and a small active-work sample in the overview. Make the mosaic a supporting view with an explicit explanation and an accessible list destination.

**Done when.** At a normal desktop viewport, a visitor can find current work and the latest shipped change without scrolling. At small sizes both remain clearly reachable through visible navigation.

![Landing screen; the hover preview belongs to HOME-2.](screenshots/01-overview.jpg)
### F04 · P1 · Replace stacked status sections with a work browser

**Observed.** The collapsed project page measured 9,465 CSS pixels high in this session. Its chart and mosaic precede the issue lists. Status links jump to anchored sections; the header and breadcrumb then disappear above the viewport. There is no search or sort control.

**Effect.** Changing state, finding a known issue, or returning to the project requires considerable scrolling. The page repeats overview material before its main job: exploring issues.

**Change.** Use one persistent toolbar with project context, search, state filters and an explicit sort. Show one result set at a time, with a count and a selected row. Put project metrics on a separate tab or compact summary. Preserve query, filter and sort in the URL.

**Done when.** A user can move from Working to In review, locate HOME-800, open it, and return with the same query, filter, selection and list position. Every state is reachable without scrolling to the page top.

![Working anchor: the selected heading is underlined, but navigation is off-screen.](screenshots/03-working-anchor.jpg)
### F05 · P1 · Keep expansion controls and keyboard focus in view

**Observed.** “Show all 277” expanded the overview from about 3,727 to 16,844 CSS pixels. The focused button became “Show fewer” at approximately y=13,937 relative to the viewport. Expanding Working likewise left its focused collapse button below the viewport. Expansion state did survive browser Back.

**Effect.** One click radically changes page length and leaves keyboard focus somewhere the reader cannot see.

**Change.** For work lists, use bounded pages or a Load more control that retains a stable position and announces added results. For short disclosures, retain the control at the top and place focus deliberately. Keep the existing preservation of expansion state on browser Back.

**Done when.** After adding results, the initiating control or first new row is visible and focus is predictable. Collapsing cannot strand the viewport or keyboard focus below the remaining content.
### F06 · P1 · Make issue navigation respect the browsing context

**Observed.** Left and right arrows successfully moved HOME-2 → HOME-3 and back. Browser Back traversed those navigations. However, opening HOME-800 from Working exposes previous HOME-799 and next HOME-801: project order, rather than the Working result set. Previous/next controls sit at the bottom of the issue. “Back to HOME-800” from its session returned to the issue top with the session collapsed.

**Effect.** The controls technically work but do not match the route the reader is following. A session detour can lose the place that motivated it.

**Change.** Carry the originating result set and selected item into the issue workspace. Provide a visible Back to Working (or Back to results) and Previous / Next with position and titles. Preserve issue disclosure, scroll and turn context on session return. A directly opened issue should fall back to project order with that scope stated.

**Done when.** From Working, Next visits the next Working result. Browser Back restores the list. Returning from a session restores the originating disclosure/turn. Keyboard shortcuts do not fire while typing or selecting text.

![Issue header has breadcrumbs; sibling navigation is below the full document.](screenshots/02-issue-brief.jpg)
### F07 · P1 · Render review findings with the same care as the brief

**Observed.** HOME-800 review round 6 displayed literal Markdown: “### Blocking”, “- **high**” and backticks. Its brief and session transcript rendered formatted content. HOME-2 also contained an unmatched backtick and redacted source fragments in its rendered brief.

**Effect.** The most important decision evidence is harder to scan than the background. Raw markers and long commit identifiers compete with the actual findings.

**Change.** Apply one safe Markdown pipeline consistently, including after redaction. Present verdict and blocker count first, then individual findings with severity and readable titles. Put activation and optional/deferred material in separate sections. Keep technical evidence accessible without leading with full SHAs.

**Done when.** Headings, lists, emphasis, code and tables render consistently in briefs, transcripts and reviews. Redaction does not damage the surrounding Markdown. A reader can identify the four blockers without parsing raw syntax.

![Expanded HOME-800 review round 6, settled page state.](screenshots/07-review-markdown.jpg)
### F08 · P2 · Show the current outcome before the historical sequence

**Observed.** Issue pages lead with a title, status, PR and full brief. Latest review details are near the end of an oldest-first timeline. HOME-976 says five review rounds but exposes rounds 1, 3 and 5; the gaps have no explanation. HOME-26 is Stopped, while its visible history contains only issue-opened and PR-opened events.

**Effect.** The reader can see an event log but must infer what is happening now, what changed, and why work stopped.

**Change.** Add a compact current-state summary with last meaningful event, outcome/blocker and the next relevant link. Keep the complete history secondary. Explain omitted/unavailable review rounds and make stopped reasons explicit when the snapshot provides them; use “reason unavailable” when it does not.

**Done when.** A shipped issue explains the delivered change and links to its PR. Active work explains the latest known event. Stopped work shows its reason or explicitly states that it is unavailable. Timeline gaps are not silently presented as a complete history.
### F09 · P2 · Make transcripts a navigable reading workspace

**Observed.** The inline session disclosure expands the whole transcript into the issue timeline. Its standalone-page link appears after the transcript. The dedicated session page has a useful breadcrumb and an aligned turn layout, but the visible title repeats the issue title and the session is primarily identified by a hash. There is no visible turn index or jump-to-latest control in the sampled four-turn session.

**Effect.** Long sessions will push later history far away. The reader has to pass through the content before reaching the roomier view.

**Change.** Place Open transcript beside the session header. Lead with session purpose/date/outcome and use the hash as secondary metadata. On wider screens, give the transcript a turn index and reading pane; on phones use a compact jump control. Make turns addressable and preserve the selected turn on return.

**Done when.** A user can open a session directly, jump to its final summary, copy code with feedback, and return to the same issue context. Large tables and code scroll locally without making the entire page scroll horizontally.

![Dedicated session page. Code copy already announces “Copied”.](screenshots/06-session-settled.jpg)
### F10 · P2 · Give the mosaic an equivalent, obvious interaction path

**Observed.** Hovering a square shows an issue preview, and clicking opens the issue. Hovering a legend entry dims unrelated squares to 0.15 opacity. Squares measured 22 × 22 CSS pixels and are inside aria-hidden=true with tabindex=-1. Keyboard users can use the status lists, but cannot explore this visual directly.

**Effect.** The mosaic reads as decoration until discovered, and its tiny marks are not a dependable primary control for touch or keyboard use.

**Change.** Decide explicitly whether it is a summary graphic or a navigable grid. For a summary, keep it out of the focus order and put an obvious Browse issues action beside it. For an explorer, use a single keyboard entry with arrow navigation, a named selected-issue preview, and a separate Open issue action. Never add hundreds of tab stops.

**Done when.** Essential issue navigation works without hover. Pointer, keyboard and touch all have an obvious path. Selected, hovered and focused states are visibly distinct, and status is not conveyed by colour alone.

![Pointer hover preview; the alternative list needs a more prominent entrance.](screenshots/01-overview.jpg)
### F11 · P2 · Use motion to preserve continuity, not overlap documents

**Observed.** Navigation captures showed the outgoing and incoming pages simultaneously during a crossfade. A later capture was clean. On overview navigation, the initial accessibility state contained “Factory story” and generic section headings before the final numbers and title appeared. No frame timing, performance trace or reduced-motion emulation was available.

**Effect.** A whole-document crossfade makes dense text temporarily double-expose. Changing placeholder structure can weaken the sense of a stable application shell.

**Change.** Keep shared chrome still. Reserve the final content geometry while loading. Prefer short local transitions for selection and panel changes, and avoid text-to-text page overlays. Honour reduced motion and preserve the last useful snapshot during refresh.

**Done when.** Navigation produces no overlapping readable text. Loading preserves the page structure. Back/forward and anchor jumps feel immediate. Reduced-motion mode removes nonessential transition effects.

![Captured during navigation, not a persistent overlap defect; screenshot 06 shows the settled page.](screenshots/05-session-page.jpg)
### F12 · P2 · Use a restrained type scale and explicit data language

**Observed.** The overview hero is 88px with an 88px line height; section headings are 20px. Issue bodies are generally readable and use restrained borders, but raw reviews are dense and low-priority metadata appears at similar visual weight to useful content. Weekly metrics compare the current partial week with a completed prior week without a prominent “so far” qualifier.

**Effect.** The hierarchy strongly emphasises the total while underselling the next useful action and current outcome. Time-window ambiguity affects interpretation even when the values are correct.

**Change.** Use a 40–48px desktop overview heading, 28–32px compact heading, 18–20px section headings, 16px reading text and 13–14px metadata as starting tokens. Keep reading columns near 65–75 characters. Label partial periods, sample sizes and definitions. Preserve the accessible chart tables and hover readouts.

**Done when.** At all target sizes and zoom levels, titles wrap naturally, metadata remains readable, and no action depends on truncated text. Current-week charts are explicitly partial. Any capped histogram bucket is labelled as such after its data definition is verified.

![Clear editorial chart summaries are worth retaining; give them a dedicated destination.](screenshots/09-metrics.jpg)

## Responsive layout contract

| Layout | Overview | Issue and session | Overflow |
| --- | --- | --- | --- |
| Wide, initially ≥1200px and ≥800px tall | Compact intro and action; consistent totals; active work and latest delivery side by side | Stable context and results; reading pane; current-state summary; visible back and previous/next | Overview fits an ordinary viewport. Detail content has one main reading scroll area. |
| Compact, roughly 768–1199px or short height | Smaller heading and spacing; fewer preview rows; charts under Metrics | List and detail where space permits; full-width detail otherwise | Enable normal flow before content clips. |
| Phone, roughly 320–767px | Compact navigation; primary action; latest delivery; small active sample | List, issue and transcript as full-width views; compact context and jump controls | One document scroll; respect safe areas, browser chrome and keyboard. |
| Enlarged text or browser zoom | Reflow to compact layouts with the same logical content order | Stack panels and keep controls in reading order | No clipped content or forced small text. |

Use a restrained type scale as a starting point: 40–48px overview headings, 28–32px compact headings, 18–20px section headings and 16px reading text.
Use 13–14px metadata and reading columns near 65–75 characters. Validate these values with actual content and enlarged text.

## Interaction coverage

| Interaction | Coverage | Observed behaviour | Target behaviour |
| --- | --- | --- | --- |
| Site Factory link / breadcrumbs | Observed | Reach the overview, project and issue correctly. | Keep them, but add factory-local navigation and a source-aware return link. |
| Mosaic hover / click | Observed | Preview opens on hover; click opens the issue. | Make its purpose explicit. Offer an equivalent list, and a touch/keyboard selection model if the mosaic remains interactive. |
| Legend hover | Observed | Unrelated tiles dim; hovered state remains prominent. | Pair hover with keyboard focus; selected filtering must look different from transient hover. |
| Legend click | Observed | Working and Stopped jump to project sections and focus the section. | Use filter state in the work browser; keep other filters visible. |
| Project card | Observed destination | The project is reachable, with a chart and issues-by-state page. | Make the full card a clear link with a visible focus state and useful accessible name. |
| Show all / Show fewer | Observed expansion | Expansion works; focused collapse control moves far below the viewport. | Bound the result count and keep focus visible. Validate collapse and empty states explicitly. |
| List → issue → browser Back | Observed | Working expansion survives. A return to the anchor can reset the reader to its section. | Restore selected row, scroll, filters and query as one state. |
| Issue Left / Right | Observed | Moves between project neighbours; history records the changes. | Expose the shortcut and result-set scope; keep visible controls near the header. |
| Session disclosure | Observed | Expands transcript inline; standalone link is at the end. | Keep the disclosure lightweight and put Open transcript at the top. |
| Standalone session → Back to issue | Observed | Returns to issue top with the session collapsed. | Restore originating session, expansion and turn context. |
| Review disclosure | Observed | Round 6 expands, including blocker counts and raw Markdown. | Render semantic sections and findings; latest outcome should be easy to reach. |
| Code copy | Observed | Accessible label and live status change to Copied. | Preserve; also verify failure feedback and touch access in implementation. |
| Chart hover / data table | Observed | Scope/delivery tooltip shows date, scope and merged values. Data tables are in the accessibility tree. | Keep equivalent keyboard/touch detail and a visibly discoverable table where useful. |
| Unavailable issue | Observed | HOME-49 leads to a dedicated error with overview recovery only. | Distinguish missing vs failed loads; restore originating list; add retry where meaningful. |
| Skip to content | Observed | After navigation settles, focus moves to factory-content; next Tab reaches Working. | Preserve and verify visibility/focus on every template. |
| Read-only task checklist | DOM inspected | Checkboxes use aria-readonly=true, remain focusable and look like controls. No task state was changed. | Make read-only meaning explicit and avoid unnecessary tab stops while preserving completion semantics. |
| External PR / evidence links | Markup inspected | PR links indicate the external destination; the early PR card announces a new tab. | Keep destination and new-tab behaviour consistent. External destinations were not audited. |
| Phone menu, touch, swipes, zoom, reduced motion | Not validated | The available browser API did not expose viewport/device emulation. A zoom-key attempt did not change viewport dimensions. | Validate on actual narrow and touch viewports; do not treat the proposed phone composition as tested. |

## Delivery order

1. **Trust and rendering.** Investigate 429s and unavailable details. Reconcile repeated counts. Render review Markdown and label partial data.
2. **Navigation and state.** Add the factory shell and Work view. Preserve URL filters, selection and return context. Replace unbounded Show all expansion.
3. **Responsive composition.** Build wide, compact and phone layouts. Add issue and transcript workspaces with explicit scroll ownership.
4. **Interaction finish.** Validate focus, keyboard use, touch, motion, loading, long content, errors and copy feedback.

## Acceptance checks

- [ ] Identical metrics agree within one snapshot. Different populations and incomplete coverage are labelled.
- [ ] A 429 retains usable summary data, gives one accurate explanation, and supports bounded recovery.
- [ ] Review headings, lists, emphasis, code and tables render consistently. Redaction preserves surrounding formatting.
- [ ] At 1440×900 and 1280×800, the overview exposes its main action, current work and latest delivery without scrolling.
- [ ] At 1024×768 and 1366×650, the layout adapts before controls or content clip.
- [ ] At 390×844, 360×800 and 320px width, essential actions need no hover and the page has no horizontal overflow.
- [ ] At 200% zoom and 400% reflow, all essential content and controls remain reachable.
- [ ] From Working, opening an issue and session preserves context on return. Next follows the named result set.
- [ ] Expansion and collapse keep focus visible. Large lists use bounded browsing.
- [ ] Keyboard users can use navigation, filters, rows, disclosures, copy and previous/next controls.
- [ ] Long briefs, 100+ turn transcripts and 20-review histories retain reachable navigation and readable content.
- [ ] Reduced-motion mode removes unnecessary transitions. Page changes do not overlap readable text.

## Scope and limits

This is a review of the public preview. It covers four discovered page families and the sampled interaction states above.
No production code changed during the audit. The review does not authorize private operator actions or changes to the factory's review gates.

The browser API did not expose viewport resizing or touch emulation. Phone and tablet compositions are proposals requiring device validation.
The audit did not inspect all 466 issues, measure network timings, calculate contrast, or establish a source-code root cause.
Several data requests returned HTTP 429. That evidence does not prove why every unavailable record failed.
The transition screenshot captures a temporary crossfade. The settled session screenshot shows a readable page.

Revalidate findings against the current preview before implementing. The captured counts describe the audited snapshot.

## Observed routes

- [Overview](https://next.jomcgi.dev/factory)
- [Project](https://next.jomcgi.dev/factory/goals/home)
- [Working](https://next.jomcgi.dev/factory/goals/home#state-working)
- [Early shipped issue](https://next.jomcgi.dev/factory/issues/HOME-2)
- [Active issue with reviews](https://next.jomcgi.dev/factory/issues/HOME-800)
- [Recently merged issue](https://next.jomcgi.dev/factory/issues/HOME-976)
- [New working issue](https://next.jomcgi.dev/factory/issues/HOME-1206)
- [Stopped issue](https://next.jomcgi.dev/factory/issues/HOME-26)
- [Unavailable issue](https://next.jomcgi.dev/factory/issues/HOME-49)
- [Dedicated session](https://next.jomcgi.dev/factory/sessions/session-8863344711ed699b51852632102c375845bd839155b73ef425cc538531614513)
