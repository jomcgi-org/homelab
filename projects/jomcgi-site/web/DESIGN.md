# jomcgi.dev design language

One quiet language for every page, the same on a phone and a desktop. The home
page is the title sheet of the site: it has the same tokens, fonts and corners.
`src/site.css`, `src/palette.generated.css` and `src/palette.css` hold the
values; this file states the rules.

## Type

Three families, each with one job. The font files and the stacks are those of
the house kit; `fonts_test` fails when one differs.

- **Source Serif 4** names a page and its sections (h1 and h2), at normal
  tracking. Its italic is for commentary: the sentence under a title, a note
  and an annotation of a chart (`.commentary` in `src/site.css`).
- **Source Sans 3** is for all other text, labels, controls, tables and
  numbers. It has no italic here: emphasis in running text is weight 600.
- **JetBrains Mono** is for code.

| Role                         | Size                                | Weight     |
| ---------------------------- | ----------------------------------- | ---------- |
| Title (h1)                   | 2rem to 3.25rem, line height 1.1    | 600        |
| Section (h2)                 | 1.25rem, line height 1.25           | 600        |
| Post section (blog prose h2) | 1.5rem, more space above than below | 600        |
| Heading (h3, h4)             | 1rem                                | 600        |
| Body                         | 1rem, line height 1.6, measure 68ch | 400        |
| Small                        | 0.875rem, for supporting text       | 400        |

Text is 14px or more. A tick label of a chart can be 12px. `house-faults.json`
lists the places on the main pages that are still smaller, and that list only
gets shorter.

A column of numbers and a count that changes have tabular figures.

## Colour

- The interface colours come from the Survey tokens of the house.
  `src/palette.generated.css` is a checked copy of
  `projects/shared/design-system/tokens/survey/astryx-palette.css`. Do not
  edit it. When `palette_test` fails, run the `cp` command that it prints.
- An amount in steps, such as the clear hours of Stars, takes
  `--data-focal-step-1` (the least) to `-3` (the most): one hue, in an order by
  lightness. `src/focal-ramp.generated.css` is a checked copy in the same way
  (`focal_ramp_test`), and a page that shows an amount imports it.
- `src/palette.css` has only the names of this site: data palettes, the
  recorded exceptions (`--portrait-*`, `--dial-*` and `--hikes-effort-*`),
  fonts, shapes, and the times and curves of the house kit (`motion_test`).
  Each name is in one of the two files. A source file of the site never names
  a custom property that `parts.css` of the React package declares: the site
  has its own names, such as `--site-motion-fast` (`states.test.tsx`).
- Ink on a near-white page (`--color-background-body`). The dark scheme is
  light ink on a dark navy page. Each token sets both through `light-dark()`.
- Hairlines (`--color-border`) separate content. Nothing is boxed in ink,
  except the title block and the portrait of the home page, and the hero and
  the charts of a story page (Metrics): each has the neatline of a map sheet.
- Links are ink and underlined. The current nav item is underlined, so
  colour is never the only mark.
- The interface has no accent hue. Action, selection and focus are ink, and so
  are the pointer's mark and the mark of the part that a page address names.
  A control has one focus ring. It keeps a gap of at least 2 px to an ink fill.
- Hue is for data. Data palettes (`--data-focal-step-*`,
  `--hikes-effort-*`) are for charts and maps only. No label of a state has a
  hue.
- A map or chart follows the page scheme. Stars uses the OpenFreeMap
  `liberty` style on a light page and `dark` on a dark page.

## Space and shape

- The page gutter is 1rem on a phone and 1.5rem above it.
- The title is the first thing under the nav. Secondary navigation never
  pushes the title off a phone screen: it becomes one row.
- The home page has no site header. Its list of sections is the `Site` nav, so
  each listed section has a row there, and the blog has "All posts". The clock
  and the switch of the scheme are in its title block, under the contact links.
- With a mouse, the home page fits a window of 1280 by 720 with no scroll.
- A scroll stops at the top and at the end of a page, with no bounce. A scroll
  up does not scatter the portrait of the home page.
- Each corner is 2px (`--radius-*`). A control, a chip, a panel and a switch
  are boxes, not pills. A circle stays where the round form is the mark, such
  as the dot of an event or a point of a chart. Shadows are off.
- Astryx draws a radio and an avatar with `--radius-full`, which is 2px
  here. The site has neither today. The first radio gets a round corner of
  its own, because a square radio reads as a checkbox.

## Requirements for visual work

Each requirement comes from Joe's reviews of the Factory pages on 2026-11-30
and 2026-12-01
([decisions](https://factory-plan.jomcgi.dev/factory/issue/HOME-965#comment-13870)).
State in the PR how the change meets each one that applies.

1. **Use Astryx, and fix Astryx.** Before you write a control, an overlay, a
   layout or a data display, list the installed components
   (`astryx component`) and use the one that fits. When a component is heavy,
   lacks something or breaks a site rule, fix that where every page gets the
   fix: the theme, a site stylesheet, a local copy or a gap report. Do not
   write a hand-built piece in its place. When no Astryx component fits the
   shape, build a shared component in `src/components/`, with its own
   stylesheet and test and no page name in its class names, so every page
   can use it. Do not build the piece inside one page. A hand-built
   component has its reason in the PR. Weight is not a reason: the budget is 500 KiB of
   first-load JavaScript for each page, because this is a show site.
2. **No text that says nothing.** Each visible label tells the reader
   something that the text beside it does not. Do not show a placeholder or
   a default string from the data, such as a headline that repeats the
   section name or an event text that repeats its own heading.
3. **No dead space.** A plot, a card and a column fill their box at 390 px
   and at 1360 px. A chart's scale follows its data. A weekly chart keeps one
   empty slot for the week to come while its series is current, and at least
   four columns. A blank area taller than a quarter of a phone screen
   is a defect.
4. **Look at the page before you ship it.** Render each changed page with
   real data, at phone and desktop width, in the light and the dark scheme,
   and read the screenshots. The tests do not see a gap, a placeholder or a
   component that looks wrong. `browser.mjs` has the offline browser.
5. **One meaning for each mark and each word.** A colour, a shape and a term
   mean one thing on every page. "Shipped" is an issue's state and "merged"
   is an event.
6. **Keep the reader's place.** Back and Forward return to the same scroll
   position with the same lists open. A first visit takes no focus and does
   not scroll.
7. **Say what would please a reader.** Correct is the floor. In the PR, name
   the interaction or the visual that a reader would enjoy, and name the
   weakest part of the page.
8. **Three type sizes.** A page uses its title size,
   16 px for reading and 14 px for the facts beside a row. A fact that a
   reader came for, such as the dates of an issue, is set at reading size in
   one sentence, not as a row of small labels. A label of a state has the
   size of the house kit, in a head too.
9. **No label that repeats the page.** Do not put a line above a title that
   the breadcrumb already names, a caption above a sentence that already
   names its measure, or a footer that repeats the breadcrumb. The page's
   own name is the last breadcrumb item.
10. **One left edge.** Headings, rows, sentences and cards start on the same
    edge. A row's hover band reaches past the edge; the text does not move.
11. **Smooth on every change.** A new page replaces the old one in one
    frame, at its scroll position, with no fade and no slide. A view
    transition scales a short page into the box of a tall one, so text looks
    squeezed for some frames. The site header and the bar of the Factory stay
    still. Hover marks fade in 120 ms; nothing on the page jumps while data
    loads. A reader who asks for less motion gets each change at once.
12. **One grid, and no column without a job.** The parts of a page share
    column edges: the one column of the kit on the Factory overview, and two
    thirds beside one third on a page a reader reads through. A column that
    stays in view holds what the reader needs there, such as the way back and
    a jump to each part. One thing has one home: a chart or a picture is not
    repeated on a second page.

## Hand-built pieces

Requirement 1 asks for a reason for each piece that is not an Astryx
component. These stay, for these reasons (HOME-965):

| Piece                                            | Reason                                                                                                                                                               |
| ------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Pull-request glyph in `LinkRow`                  | Astryx has no pull-request icon. The glyph is an SVG component passed to Astryx `Icon`, as the Astryx icon docs say.                                                 |
| Issue history rail (`ol.issue-timeline`)         | Astryx has no timeline. The rail is CSS on a list; each row's content uses Astryx `Collapsible`, `Heading` and `Link`.                                               |
| The way of one issue (`WayPlot`)                 | The steps of an issue as a table beside a scale of time, with the marks of the unit plot. Neither Astryx nor the house kit has a form for it.                        |
| Tool-call folds in a turn (`details.tool`)       | Each fold holds raw tool input and output as preformatted text; a native `details` keeps it out of the page until opened, with no script.                            |
| State mark (`Status` in `factory/parts.tsx`)     | The mark and word of the house kit (`@homelab/design-system-react`), one shape per state. Astryx `StatusDot` has no shapes; `Badge` is for exceptions, not each row. |
| Arrow glyph (`Arrow`)                            | Astryx icons have no plain left or right arrow. The glyph follows the text colour.                                                                                   |
| Issue rows (`Rows`, `a.record`)                  | A row can hold a second link, to its project. Astryx `ListItem` forbids interactive content inside an interactive row.                                               |
| Project rows (`.chapter`)                        | The names of the projects when the story did not load. With the story, the overview has the rows of the house kit.                                                   |
| Where the reader is (`Context`, `div.context`)   | The way back to the list, the place in it and the neighbours by name. Astryx `Pagination` numbers pages; it cannot name the neighbouring issues.                     |
| Lists in Work (`.overview-lists`)                | The way from the count of a state to its list. The key of the unit plot of the kit picks squares out, and has no links.                                              |
| Session turn index (`ol.turns`)                  | Jump links to turns on the same page. Astryx `Pagination` pages through results and cannot target an anchor.                                                         |
| Transcript turns (`TranscriptTurn`)              | A turn shows an agent's report, its tool calls and its diff in a reading column. Astryx `ChatMessage` is a two-sided chat bubble layout.                             |
| Notices (`.notice`, `.withheld`, `NotAvailable`) | One status line inside a list, a turn or a section. Astryx `Banner` is a page-level message.                                                                         |
| Bar rows (`.dashboard-chart-rows`)               | Each row holds a name, a value and a bar. Astryx charts have no sideways bar, and Astryx `ProgressBar` draws a small share too wide on a touch screen.               |
| Marks of a plot (`DashboardPlot.tsx`)            | Astryx draws the scales, the axes and the grid. Its marks have one colour for a series and no address, so the claim could not have its own mark.                     |
| Answer of a plot (`Figure`)                      | The answer of the house kit to a touch, a mouse and the keys, with the texts of the table. The tooltip of Astryx has no hold, no keys and a card of its own.         |
| Steps of a run (`TrialSteps`)                    | Astryx draws no step line with a gap for a trial that has no record. Each column is a link to its trial, and the marks are those of the other experiment figures.    |
| Chart of a post (`RatchetChart`) | The drawing of `TrialSteps` with direct labels. Its slider stands over the plot and reads the nearest trial. Astryx `Slider` has a track and a thumb of its own, and its `Button` is used for the steps. |
| Trial rows (`.trial-row`, `factory/Trials.tsx`)  | A row has five aligned values and is one button. Astryx `Collapsible` has one line of text as its trigger, and a row of the kit `Table` does not open.               |
| Review findings (`ul.finding-list`)              | Each finding holds a severity, a title, prose and the reviewer's reference. Astryx `List` rows hold one line of content.                                             |
| Site header menus (`details` in `Shell.tsx`)     | They must work before script runs on prerendered pages. Astryx `MobileNav` and `DropdownMenu` need script.                                                           |
| Issue sheet (`factory/IssueSheet.tsx`)           | The `Sheet` of the house kit. Its moves, its keys and its focus come from the package; the site has the history (`factory-page.tsx`).                                |
| Rows of Work and Blog (`.work-row`, `.blog-row`) | The `Rows` and `Row` of the house kit. The site draws the band under the pointer and the row of an issue that did not load, which the kit does not have.             |
| Sections of a post (`.post-sections`)            | A fold on a phone and an open list on a wide page. It must work before script runs, and Astryx `Collapsible` needs script.                                           |
| Time in each state (`ol.way`)                    | A record of past times, with no control. Astryx `Stepper` shows a flow with an active step, and the steps of the house kit have no place for a time.                 |
| Page moves (`factory/moves.ts`)                  | ← and → follow the pager, Esc follows the trail up, and a sideways swipe follows the pager. In Work, / goes to the search, and ↑ and ↓ go through the rows. Astryx has no page-level shortcuts; key caps use Astryx `Kbd`. |

## Rules

- Use the theme tokens for colour and spacing.
- Follow `docs/visuals.md` for charts and diagrams (claim titles with key
  numbers, zero-baseline bars, rate normalization, visible gaps and
  uncertainty, direct labels, and small multiples past three series).
  A change to a data palette in `src/palette.css` moves it to a colourway from
  that guide.
- A class of the site never has a name of the house kit, and the site writes
  no rule for a class of the kit. `kit-classes.test.tsx` checks both.
- A component may set custom properties at runtime. The pre-rendered HTML
  has no `style` attribute, and the sources have no inline style: the
  policy `style-src 'self'` blocks both.
- `a11y.test.tsx`, `contrast.test.tsx` and the browser tests check both
  schemes.
