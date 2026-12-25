# Ten aesthetic directions

Ten looks for one set of pieces. Each direction restyles the same four pages
in [showcase.html](showcase.html): a weekly report, an explainer, a decision
brief and a live console. The HTML is byte-identical across directions. Only
the token file and one grammar stylesheet change.

Every direction passes the same UX contract
([SPEC section 3](showcase-src/SPEC.md)): 390 px first, 44 px targets, 16 px
inputs, text at 4.5:1 or more, secondary text at 5:1 or more, no dead space,
state as a shape plus a word, light and dark with equal care. A direction
that needs a waiver of that contract is not in this list.

Four directions draw on the people in the [design catalog](../README.md): Ink
and Ulm on Dieter Rams, Broadsheet and Riso on Tracy Ma.

## The choice

Joe chose **05 Survey** on 2026-12-23, after a look at the showcase on a phone.

| Joe said | What follows |
| --- | --- |
| Survey is the favourite, because it is clean | Survey becomes the house grammar (D1 in the [plan](03-unified-architecture-plan.md#12-decisions-for-joe)) |
| The grid under the charts made them harder to read | The grid ground is gone ([before and after](evidence/survey-grid-before-after.webp)). The value lines are the only grid in a figure, and nothing else lies under data |
| Riso and Plate have interesting ideas, and both feel generic | Neither becomes a second register. Their ideas are candidates for Survey (D17) |
| Joe's favourite websites make transitions, objects and interactions feel clean and engaging | Round one capped motion at 200 ms. Round two tests four levels of motion on Survey (D16) |
| Linear is the model for interactions: "CRISP is ideal" | The Quiet level is the register for a page that a person operates |
| The Pudding is the model for a narrative, and it may suit a page that shares information more than a page that a person operates | Plotted and a story piece are the register for a page that shares information. Round three builds the story piece |
| The ideas of Riso and Plate were interesting and their execution was weak. Could Survey take some of them? | Yes, three: the marker, overprint and a colourway for each project. Round three shows them behind a switch (D17) |

After the rounds, on 2026-12-23 and 2026-12-24, Joe made these choices.

| Decision | Joe chose |
| --- | --- |
| D16, the default motion level | Plotted for a page that shares information. Quiet for a console |
| D17, the ideas of Riso and Plate | All three: the marker, overprint and a colourway for each project |
| D18, a work row that grows into its own sheet | First a mock, which is round four. Then the sheet |
| D19, the density of a chart | Roomy for a page that shares information. Dense for a console. Round five showed both |
| Survey on real pages | All three pages of round six hold. No page needs more work |
| D20, a compact grid for the story | First a mock, which is round seven. Then the grid with the colours of B: "B grid is nice but it should be interactive and bounded". Joe asked if it gets bigger over time. The mock did. The second pass of round seven gives the grid a greatest height and a smallest square, and brings the answer into sight |

With the choice Joe gave one note on the first overprint: "the dull red <> blue
on charts doesn't really pop. Although the visual style is great!" The first
try mixed two tints. Now the bars are at full strength, and the part that two
series share has a colour of its own: the hue between the two inks, darker
than both ([first try and now](evidence/survey-overprint-before-after.webp)).
A token rule makes the colour for each colourway, and gate 12 measures it.
Joe saw the new overprint in round three and kept it.

The [recommendation](#recommendation) at the end of this file was 04 Manual.
It stays as a record of the advice.

## Round two: motion on Survey

[survey-round-2.html](survey-round-2.html) shows the four Survey pages at four
levels of motion. The content and the layout are the same at every level, and
every level ends in the same still page.

The rule behind the levels mirrors the colour rule of the house. The interface
is ink, and colour belongs to data. In the same way the interface is quick and
quiet, and expressive motion belongs to data.

| Level | What moves | Timing |
| --- | --- | --- |
| A Still | Nothing | 0 ms |
| B Quiet | The page answers a touch: a press, a slide, a fold, a swap | 90 to 200 ms |
| C **Plotted** | Quiet, and the data draws: the first screen arrives, numbers count, lines plot, the route runs, the slot grid fills | 220 ms for a control, 700 ms for a draw |
| D Lively | Plotted, with springs that go past the mark, sections that rise on scroll and a route line that follows the reading | 300 ms for a control, 1.1 s for a draw |

At every level a touch on a chart shows the value under the finger.

### How to judge the levels

1. **Open the file on the phone.** It starts at C Plotted. The arrows step
   through the levels, and each step plays the arrival again. On a wide
   screen the file opens with all four levels side by side.
2. **Press Replay** (the round arrow) to see a move again. View, then Speed,
   plays it at half or quarter speed.
3. **Report page.** Watch the first screen arrive, then scroll to the first
   chart. Touch the chart and drag sideways.
4. **Console page.** Switch a tab, open a row, press Approve, then Undo.
5. **Decision page.** Press Approve A and watch the action line and the log.
6. **Mark Keep or Drop**, then "Copy my picks".

Joe chose **C Plotted** for a report, an explainer, a decision and a story,
and **B Quiet** for a console that a person opens many times a day (D16).

## Round three: a story page and three borrowed marks

[survey-round-3.html](survey-round-3.html) adds one page, **Story**, and shows
Survey in three states.

**The story page** is the register of The Pudding, for a page that shares
information. A figure stays in place while short paragraphs pass it. Each
paragraph changes the figure: the line draws to a week, a second series comes
in, one bar stays in focus. The scroll of the reader drives it, forward and
back. A page author writes HTML only: a figure, a list of steps and one or
two attributes on a step ([contract](showcase-src/HOOKS.md#story)).

| Window | Form |
| --- | --- |
| Phone | The claim and the chart hold at the top, in 44% of the height at most. The steps pass under them |
| Desktop | Steps at the left, the figure at the right |
| Print, an inline host, a low window, no script | A plain document. Each figure is whole and stands above its steps |

**The three states** answer D17. Joe took all three ideas.

| State | What it adds |
| --- | --- |
| A As chosen | Nothing. Survey at the Plotted level |
| B **Marked** | The marker under the key numbers. Overprint where two series share a column: full-strength bars, and the shared part in a colour of its own |
| C Project colours | Marked, and each page takes the listed colourway of its project: Jasper for the story and the report, Russet for the decision, Eosine for the console |

The Console page runs at Quiet in every state, as D16 advises.

### How to judge round three

1. **Open the file on the phone.** It starts on the Story page, at B Marked.
2. **Scroll slowly.** Each numbered step changes the figure. Scroll back up,
   and the figure goes back.
3. **Flick through the page.** The figure must keep up with the text.
4. **Step to A and C** with the arrows. Then open the Report page in each
   state: its paired bars show the overprint.
5. **Switch to dark.** The shared part keeps a colour of its own.
6. **Mark Keep or Drop**, then "Copy my picks".

## Round four: a row that grows into its own sheet

[survey-round-4.html](survey-round-4.html) shows one page, the Console, in two
states. It is the mock that Joe asked for in D18.

| State | A tap on a row |
| --- | --- |
| A Fold | Opens the row in place, under its line. It is the console of the rounds before |
| B **Sheet** | The row grows into a sheet of its own, and the sheet closes back into the row |

Both states have the marks and the project colourway that Joe took in round
three. The page runs at Quiet.

**The sheet** holds the whole item: its state, its title, the route of the
item through the four stages of the board, its facts and its actions. A page
author writes nothing new: the sheet is built from the row
([contract](showcase-src/HOOKS.md#sheet)).

**The move** takes 240 ms to open and 200 ms to close. The sheet grows from
the row, and its text stands still while it comes into view. On a phone a
copy of the row goes up to the head of the sheet and gives way there to the
larger title. The close goes the same way back, so the reader sees where the
sheet comes from and where it goes back to. The film strips show each move:
[open](evidence/motion-sheet-open.webp),
[open in dark](evidence/motion-sheet-open-dark.webp),
[open on a desktop](evidence/motion-sheet-open-1360.webp),
[close](evidence/motion-sheet-close.webp) and
[a drag down](evidence/motion-sheet-drag.webp).

| Window | Form |
| --- | --- |
| Phone | The sheet fills the window. The actions stay at the lower edge. The Back control, or a drag down on the bar, closes it |
| Desktop | A side sheet at the right, 560 px wide, beside the dimmed list. A click on the list, the Back control or Escape closes it |
| Print, an inline host, no script | The fold |

The mock has three limits. A sheet has no address of its own: a link cannot
open an item, and the Back button of a browser can leave the page. One sheet
is open at a time. The checks ran in headless Chromium only.

### How to judge round four

1. **Open the file on the phone.** It starts on the Console page, at B Sheet.
   On a wide screen, set Frame to Desktop in View to see the side sheet.
2. **Tap a row.** Look where the sheet comes from. Close it with the Back
   control, then open it again and drag the bar down.
3. **Use an action in the sheet**, then Undo. The sheet stays open and shows
   the new state.
4. **Set Speed to Quarter** in View, and open a row again. A clean move stays
   clean when it is slow.
5. **Step to A Fold** with the arrow, and open the same row.
6. **Choose**: the sheet, the fold, or both (D18).

Joe chose **the sheet** (D18). The fold stays as the form without script, in
print and in an inline host.

## Round five: charts on a phone

[survey-round-5.html](survey-round-5.html) shows one page, the **Chart
sheet**, with each chart form of the house at phone width. Each chart answers
a touch. A page author writes a table and attributes, with no script
([contract](showcase-src/HOOKS.md#charts-on-a-phone)).

| Figure | Form | It compares | A touch gives |
| --- | --- | --- | --- |
| 1 | Line with a target and a note | A number against time | The value of that week |
| 2 | Columns, one in the focal colour | A number against time | The value of that day |
| 3 | Line with a range and a gap | A number against time, with its doubt | The median and the range, or "no data" |
| 4 | Paired columns | This week against last week | Both values of that day |
| 5 | Ranked bars | One cause against its peers | The name and the value |
| 6 | Small multiples | Five series on one scale | One line in every panel, and each value in its head |
| 7 | Meter | A part against the whole | The two counts in words |
| 8 | Table with bars | Exact numbers | A tap on a column head sorts by it |

A tap or a sideways drag reads a chart. A drag up or down scrolls the page.
The film strips show four moves:
[the panels draw](evidence/motion-charts-plotted-chart-6.webp),
[a drag over the gap](evidence/motion-charts-plotted-scrub-3.webp),
[a drag in the panels](evidence/motion-charts-plotted-scrub-6.webp) and
[the table sorts](evidence/motion-charts-plotted-table.webp).

**The two states** are two densities
([phone](evidence/survey-charts.webp),
[desktop](evidence/survey-charts-desktop.webp)). They follow the split of D16:
a page that shares information, and a page that a person operates.

| State | For | On a phone |
| --- | --- | --- |
| A **Report** | A page that shares information | A chart is 230 px high. A line and a set of columns print every value that fits. Each chart draws once |
| B Console | A page that a person opens many times a day | A chart is 150 px high. A line and a set of columns print only their key values: the first, the last, the highest, the lowest and the focal one. Nothing draws. The page is one fifth shorter |

Four rules hold in both states. A ranked bar prints each value. A pair of
columns prints only its key values, so that the names of its two series have
room. Each panel has a tint from its line down to zero, and all panels share
one scale. The words of a table cell without a number, here "no data", stand
in the gap of the line.

The round has three limits. The checks ran in headless Chromium only: no run
used a real phone or Safari. The full chart checks cover Survey only. A pair
of columns prints no value of its second series, and a touch gives it.

### How to judge round five

1. **Open the file on the phone.** It starts at A Report. On a wide screen it
   opens with the first screens of both states side by side, at phone size.
2. **Touch each chart.** A tap shows the values at that place. A sideways drag
   reads along the chart.
3. **Small multiples.** Drag in one panel: every panel shows the same week.
4. **The table.** Tap a column head to sort by it, and tap it again for the
   other order.
5. **Step to B Console** with the arrow. Look how much fits on one screen, and
   if each chart still reads.
6. **Switch to dark.**
7. **Choose** the density rule (D19).

Joe chose **the split** (D19): the roomy chart for a page that shares
information, and the dense chart for a console. It is the split of D16.

## Round six: three real pages

[survey-round-6.html](survey-round-6.html) takes three pages that people use
today and builds each one again in Survey with the same facts. Each number,
title, label and sentence is on the page of today or in its data
([contract](showcase-src/HOOKS.md#real-pages)). The story and the work list
have the content of `jomcgi.dev/factory` on 23 December 2026 at 17:28 UTC. The
runbook has its real steps and limit, with test values.

| State | It shows |
| --- | --- |
| A Today | A picture of the live page at 390 px. It scrolls, and it does not answer a touch |
| B **Survey** | The same facts on the pieces of Survey, with each choice that Joe made: Plotted and roomy for the story, Quiet and dense for the work list and the runbook, the sheet and the three marks |

| Page | Today, at 390 px | In Survey, at 390 px |
| --- | --- | --- |
| Story | The headline, a grid of one square for each of 1,367 issues, five charts, then two lists of 12 issues. 6,114 px | The headline and the four states of all issues on the first screen, the five charts, then two lists of 5 issues. 4,009 px |
| Work | The two lists at the end of the story page, 2,542 px. An issue has a page of its own: 2,371 px for HOME-1244 | Four tabs with their counts, a search and 33 rows, 1,359 px. A tap on a row opens its sheet. The sheet of HOME-1244 has its brief, its pull request and its review rounds, 2,028 px |
| Runbook | The check, the grant window, a line without a scale, then the steps as one block of text. 1,681 px | The failed check, the value beside its limit, the steps as a route of three, then the past hour with the limit as a line. 1,329 px |

The contact sheets show each pair
([phone](evidence/survey-real.webp),
[desktop](evidence/survey-real-desktop.webp)), and a film strip shows
[the sheet of HOME-1244 as it opens](evidence/motion-real-sheet-open.webp).

**Where each side is better**, for a reader on a phone:

| Page | Survey | Today |
| --- | --- | --- |
| Story | The state of all issues is on the first screen. The dates of the first chart read, and both of its lines have a name. Each bar of the time to merge has its name | One square for each issue shows its place and its age, and a tap opens it. The bars do not show which issue is where |
| Work | A reader selects a state and searches by key or title. A title prints in full | All 1,367 issues are behind "Show all", and an issue has an address of its own. The rebuild has 33 rows, and only HOME-1244 has its issue |
| Runbook | The grant label reads: today it breaks into 33 lines of one letter. The steps come second, as a route, and the chart has a scale | The past hour has a point for each minute. The rebuild has each fifth minute |

**What real text asked of the kit.** Sample text was kind to the pieces. Real
text broke ten things, and the kit now has a fix for each:

- The second line of a chart had no name.
- Four tabs with their counts did not fit in 390 px.
- A row in half of a wide page broke its title letter by letter.
- A lone number on a wide page broke the name beside it.
- The wide sheet cut its title and put long facts into two narrow columns.
- The route of a sheet named "In review" as "In", and counted "Stopped" as a
  stage of the work.
- A link was browser blue.
- In Eosine the target line was darker than the focal line.
- A touch on the bar of all issues gave the words of a quota meter, which are
  false there.
- Without script a reader got only one of the tabs. The console page of the
  rounds before has the same fault.

The kit got four small parts: a stopped state, a name over a long value, tabs
with the count under the name, and a route name for each tab. Pieces grew by
1.8 kB.

**The open question is the grid.** Today's story opens with one square for
each of 1,367 issues, oldest first. It is the signature of the page, and on a
phone it is about 1,000 px high. The rebuild gives the same four counts in
240 px, with one bar and four ranked bars. It loses the single issue. A
compact grid could keep both: the four counts at the top, and squares small
enough for one phone screen (D20).

**The capture saw three findings of the audit again**
([7.1](01-inventory-and-ux-audit.md#71-findings)). A cold load of `/factory`
asked for about 2,500 records at once, about 2,150 requests failed, and the
page said for about a minute that the story was not available (U2, U4). The
grant label of the runbook breaks into one letter on each line (U1), and the
dates of the burn-up print over each other (U5). One fact is new: the address
`/factory/work` has no record, so the site has no work list of its own.

The pages copy the page of today also where it is odd. The headline says 993
shipped and the first chart says 807 merged. The issue names "Review round 4"
twice.

The round has five limits. The pages are a copy of one moment and load no
data. Only HOME-1244 has its issue, so the sheet of each other row is almost
empty: a sheet needs a height that follows its content. A line puts its rows
at equal steps, so the two days that the burn-up data does not have take no
space. A commit hash of 40 letters breaks over two lines. The checks ran in
headless Chromium only.

### How to judge round six

1. **Open the file on the phone.** It starts on the Story page, at B Survey.
   On a wide screen it opens with the first screens of Today and Survey side
   by side, at phone size.
2. **Read the first screen**, then step to A Today with the arrow. It is a
   picture of the live page. Step back to B.
3. **Scroll the story.** Each chart draws once and answers a touch.
4. **Change the page to Work.** Select a tab, and search for a key. Then open
   the Shipped tab and tap HOME-1244, the last row: its sheet has the brief
   and the review rounds. Open a finding.
5. **Change the page to Runbook.** The first screen must say what fails and
   what to do.
6. **Switch to dark.**
7. **Choose**: does Survey hold on real pages, and does the story get a
   compact grid (D20)?

Joe judged that **all three pages hold**, and chose **a mock first** for the
grid (D20): round seven shows the story with a compact grid beside the
bars.

## Round seven: the grid of the story

[survey-round-7.html](survey-round-7.html) gives the story its grid back in a
small form, beside the bars of round six. The page of today opens with one
square for each of 1,367 issues, and on a phone that grid is about 1,000 px
high. Here the same squares take 255 px, under the four counts. Joe took the
grid on two conditions (D20), and a second pass built them: the grid has a
greatest height at any number of issues, and a touch brings its answer into
sight. Joe found that the second pass looks great, and asked for two more
things. A third pass built them: a reader can hold a square and let it go,
and a held issue shows its thread, the issues that it is linked to.

| State | The first part of the story shows |
| --- | --- |
| A Bars | The story of round six: one bar and four ranked bars |
| B **Grid** | The four counts, then one square for each issue. Shipped work has the leading colour |
| C Grid, ink | The same grid. Finished work is grey, and only the 87 open issues have colour |
| D Grid, dense | The grid of B in 125 px. It shows the newest 881 issues and scrolls back to the first one |

The grid is a ninth chart form of the kit, a **unit plot**: one mark for each
item of a list, column by column in the order of the list
([contract](showcase-src/HOOKS.md#unit-plot)). The author writes a table of
the four counts and a list of the issues, and no script.

| Part | What it does |
| --- | --- |
| The squares | Time goes from left to right. The oldest issue is at the top left, and the newest in the last column |
| The marks | A full square reached its next stage, and a hollow one did not. The hue says if the work is open. B needs two hues and a grey, C one hue and a grey |
| The key | The four counts stand over the grid, in the order of the page of today. Each is a button: a press fades the other states, and a second press ends that |
| A peek | A mouse over the grid, or a finger that slides, reads each square on its way, and a vertical drag scrolls the page. A ring of one line marks the square. The answer stands under the grid in a place of fixed height: the state, the key, the days, the title on two lines at most, and a link to the issue page of the live site |
| A hold | A tap or a click holds a square. Its ring gets a second line, and a cross shows in the answer. A mouse that moves then changes nothing, so the reader can reach the link. Four things let the square go: a press on it again, the cross, Escape, and a press outside the chart |
| The thread | A held issue shows the issues that it is linked to. Each gets a ring and a straight line of 1 px in ink, and the other squares fade to 30% of their colour. Time goes from left to right, so older work is to the left. A peek shows the lines without the fade. The grid draws 12 lines at most, and the answer says so if an issue has more |
| The row | The linked issues stand under the answer as buttons, in the order of the list, each with the mark of its state. A press holds that issue, so a reader walks a thread step by step. An issue with no link says "No linked issue." |
| The bound | The grid is never higher than 260 px on a phone, and a square is never smaller than 6 px. A list that fits shows whole, with the largest square that fits. A longer list keeps squares of 6 px, opens at its newest end and scrolls sideways. A row under it has the buttons Older and Newer, and the keys of the first and the last issue in view |
| A touch on a grid that scrolls | A sideways drag moves the grid, so only a tap reads, and the tap holds its square. A tap at an edge of the view moves the grid by 6 px at most, so the ring shows whole. A line to an issue out of view ends at the edge of the view. A press on that issue in the row brings it into view |
| The answer in sight | After a tap, a click, the end of a slide or a key, the page moves by the smallest amount that shows the whole answer. It moves smoothly at Quiet and above, and never in a peek or under a finger |
| The keys | Left and Right go by one column, Up and Down by one square. Home and End go to the first and the last square. A key holds the square that it reaches. Enter follows the link, and Escape lets the square go. A grid that scrolls follows the current square |
| The draw | At Plotted the grid draws once, from the oldest square to the newest, in 700 ms. Each line of a thread draws from the held square in 240 ms. At Quiet the lines fade in over 120 ms, and at Still they cut |
| Without script | The table of the four counts, and a fold with one line for each issue: its state, its key as a link, its title and its days. The list scrolls in a box of 420 px. A line does not say its links |

| Window | A square | Columns by rows | The grid | Issues that fit | In the dense form |
| --- | --- | --- | --- | --- | --- |
| 360 px | 6 px | 45 by 31 | 314 by 216 px | 1,665 | 810 fit, so the grid scrolls: 809 of the 1,367 are in view |
| 390 px | 7 px | 43 by 32 | 343 by 255 px | 1,850 | 900 fit, so the grid scrolls: 881 are in view |
| 1360 px | 9 px | 106 by 13 | 1,059 by 129 px | 2,880 | 2,880 fit, so all show |

The gap is 1 px at each width. In the last weeks the project got about 35
issues a day. At that rate the grid of B scrolls on a phone in about two
weeks, from 1,851 issues. Its figure is then 25 px higher at 390 px, and
64 px at 360 px. From there the height stays the same at any number of
issues: the checks drew 5,000 and 20,000.

The contact sheet shows
[the four states on a phone](evidence/survey-grid.webp), with B and D in
dark. More pictures show [the marks, six times larger](evidence/survey-grid-marks.webp),
[the desktop form](evidence/survey-grid-desktop.webp),
[the draw](evidence/motion-real-grid-draw.webp),
[a finger on the grid](evidence/motion-real-grid-scrub.webp),
[one height at 1,367, 5,000 and 20,000 items](evidence/survey-grid-bound.webp),
[a pull to the oldest issue](evidence/motion-real-grid-pan.webp),
[the page as it moves to the answer](evidence/motion-real-grid-nudge.webp),
[the grid at rest, in a peek and in a hold](evidence/survey-grid-thread.webp) and
[a hold, a step in the row and a release](evidence/motion-real-grid-thread.webp).

**Where each state is better**, for a reader on a phone:

| State | Better at | Weaker at |
| --- | --- | --- |
| A Bars | The four counts to scale: at one look, 993 is much more than 287. The story is 4,009 px long, and the next part starts 690 px down the page | The single issue. Nothing in this part opens one, and the signature of the page of today is gone |
| B Grid | The whole project with its pattern. The work in review stands in the middle, the work of today at the right edge, and the stopped issues lie over the whole grid. A touch opens each issue, and a hold shows how far back its work goes. Pink means shipped here, and merged in the charts below | The length and the weight. The story is 4,436 px long, and the next part starts at 1,118 px. 993 pink squares are the loudest thing on the page. A square is smaller than a finger, so a reader slides to one issue. 723 issues have no linked issue, and the grid does not say which ones before a touch |
| C Grid, ink | The question of what is open now: 87 squares with colour among 1,280 grey ones. The sheet is calmer | The headline. It says 993 shipped, and those squares are the quiet ones. Shipped and Stopped differ only by their form. Pink means open in the grid, and merged in the charts below it |
| D Grid, dense | A page that a person opens many times a day. The newest issues stand first. The story is 3,730 px long, and the next part starts at 980 px | One exact issue. A square is 6 px, and a slide moves the grid, so a reader corrects a tap with a second tap. At the start 486 of the 1,367 issues are out of view, so a thread can show only a part of its lines |

**The creative lead recommends the grid, with the colours of B, for the
story.** The chart rule of the house gives the leading colour to the claim,
and the claim of this page is "993 shipped". C is the same piece with one
attribute. It fits a console, where the claim is the open work. That is the
split of D16 and D19 again: one form for a page that shares information, and
one for a console.

**Joe took the grid with the colours of B** (D20), and asked that it is
interactive and bounded. The first mock failed both on a phone. Its squares
got smaller as the list got longer, down to 3 px, and past about 5,600 issues
the grid got taller. Its answer stood under the first screen of the app. The
second pass holds both conditions. State D shows the form that scrolls, with
the real list.

**Joe judged the second pass on 2026-12-24: it looks great, and the touch is
slick.** Joe named one fault and one wish. With a mouse the answer followed
the pointer, so it changed on the way to its own link, and a reader could not
press Open. The wish was a task that stands out, with a graph to its related
things. The third pass gives the grid three states
([diagram](showcase-src/HOOKS.md#peek-hold-and-release)) and the thread.

| State | How a reader gets there | The grid shows |
| --- | --- | --- |
| Rest | The page opens, or a release | The hint in the place of the answer |
| Peek | A mouse over a square, or a finger that slides | A ring of one line, the answer, and the lines of the thread |
| Hold | A tap, a click or an arrow key | A ring of two lines, the answer with a cross, the thread, and the other squares at 30% |

The grid shows one step of a thread: the issues that the held issue names,
and the issues that name it. The links join 644 issues into 163 groups, and
the largest group has 164 issues. A graph of a whole group would mark an
eighth of the grid, so the row lets a reader walk a thread step by step.

**Joe judged the third pass on 2026-12-24: it holds.** The hold, the lines of
one step, the fade and the row stay as they are.

**What the form asked of the kit.**

- The grey of the charts is too weak for a ring of 1 px: it has 2.83:1 on the
  light ground. The unit plot takes the line grey of Survey, with 4.03:1. That
  is more than the 3.17:1 of the pink, and the house guide wants the focal
  data to have the most contrast. The bars of A keep the lighter grey. One
  grey for both is token work for P1
  ([open point](03-unified-architecture-plan.md#13-risks-and-open-points)).
- Four states fit under the cap of three hues, because a state is a hue and a
  form: full or hollow.
- A round with one page needed three changes in the explorer: no view of all
  pages, no row of page tabs, and a state that shows another page in the
  place of the first.
- The list of 1,367 lines made the page 112,000 px long when a reader opened
  the fold. Now the list scrolls in its own box, each line is a target of
  44 px, and each line names its state.
- A grid that scrolls needs the sideways drag. The motion layer read each
  such drag as a slide over the chart. Where a grid scrolls it now leaves the
  drag to the browser, and only a tap reads.
- An answer with a link needs a hold. Each chart of the kit answers a mouse
  that moves, and the unit plot is the first form with a link in its answer.
  The other forms keep the answer that follows the pointer.
- A thread needs lines in ink over the marks of a chart. The house rule holds:
  the interface is ink, and colour is data. A line is 1 px, has no colour, and
  shows only for the one item that a reader chose.
- A link is one attribute on a line of the list, and the piece reads it in
  both directions. The author writes each link once, and no script.

The pieces grew by 6.4 kB and the motion layer by 1.2 kB. The second pass
added 2.0 kB and 1.0 kB, and the third pass 2.5 kB and 1.2 kB.

The data of today has three oddities, and the grid copies them. 189 shipped
issues have no merge day, and three stopped issues have one. No day in the
data is later than 12 December, and 440 issues opened on that day. Five
titles are left out of the files: three name a cluster node, and two a
scratch path of a machine. Their squares keep the key, the state and the
days.

The links come from the capture that the round already had. An issue is
linked to each issue of the grid whose key stands in its title or its
description, and only those keys are in the files. 591 such mentions make 553
links. 644 issues have a link and 723 have none. No issue has more than 10.

The round has these limits:

- **The data.** The grid is a copy of one moment and loads no data. A link is
  a mention in the words of an issue: it has no kind, and a mention can be
  wrong.
- **The first tap.** The answer still stands under the first screen of the
  app, so the first tap moves the page: by 178 px in D and by 298 px in B, in
  a frame 700 px high.
- **The place of the answer at rest.** It is 180 px high on a phone and holds
  one line, the hint. It keeps that height so that the page under it does not
  move at a touch.
- **The thread.** Two linked issues that stand side by side have no line
  between them, because their rings touch. A long row scrolls sideways, and
  only a cut button says that it goes on. In dark the edge of a hollow square
  almost goes when the grid fades.
- **A grid that scrolls.** A slide does not read, so a reader corrects a tap
  with a second tap. A held answer stays when the reader moves the grid away
  from its square.
- **The size.** The bound holds for the grid only: the fold has one line for
  each issue, and the page has 429 kB of HTML today. At 1360 px the last
  60 px of the frame stay free, because a square has a whole number of
  pixels.
- **The words.** The hint says "Touch a square" also to a reader with a
  mouse. Without script a line of the fold does not say its links.
- **The checks.** They ran in headless Chromium only, with no finger on glass
  and no screen reader: the feel of a pull is not tested, and a hand that
  comes from below can cover the answer while a finger slides. The checks of
  the hold and the thread ran in B and D. C has the same script with other
  colours.

### How to judge round seven

1. **Open the file on the phone.** It starts at B Grid: all 1,367 issues in
   255 px. On a wide screen it opens with the first screens of the four
   states side by side, at phone size.
2. **Tap a square.** The grid holds it: a ring, its issue under the grid, and
   a line to each issue that it is linked to. Tap other squares until one
   has lines.
3. **Press a button in the row** under the issue. The grid holds that issue,
   and its row has the way back.
4. **Let it go.** Tap the held square again, or press the cross.
5. **Draw a finger over the grid.** Each square answers on the way, and the
   grid holds the last one when the finger lifts.
6. **Use a mouse**, if a computer is near. Move over the grid, click a
   square, and go to **Open**: the answer stays. Escape lets the square go.
7. **Press In review** over the grid. Only those squares stay. Press it
   again.
8. **Go to D** with the arrow. Pull the grid sideways to the oldest issue,
   press **Newer** under it, and hold a square there.
9. **Switch to dark.**
10. **Say if the hold and the thread are right**: the ways to let go, the
    lines, the fade and the row.

## Round eight: the states between

[survey-round-8.html](survey-round-8.html) shows what a page says while its
data loads, when there is none, when it is late, when the connection is off
and when a part fails. A sixth state is a report that has no server. Joe
chose this look on 2026-12-24. The audit found a live page that answered a
failed read with one grey box and the words "Story not available.", with no
cause and no button ([U4](01-inventory-and-ux-audit.md#71-findings)). The
picture shows [that page beside state E](evidence/survey-states-before-after.webp).

| State | The page | What the reader sees |
| --- | --- | --- |
| A Loads | The console, and the report | Each part stands as a ruled sheet and fills in when its data comes: the numbers after 0.25 s, the chart after 1.2 s, the rows after 2.6 s |
| B Empty | The console | The data came, and there is nothing in it. Each empty part says what is not there, in one sentence |
| C Late | The console | One source is 12 min behind. Its rows stay, and a triangle with the age stands over them |
| D Offline | The console | The connection is off since 09:08. One line says so and stays in view, and each part gives its age in ink |
| E Failed | The console | The chart and the list of actions did not load. Each says why and has one button, and the rest of the page works |
| F No host | A report with no server | The report is 12 days old, and it says so on the first screen |

Five rules hold in each state.

1. **A part keeps its place.** A chart, a meter and a row of numbers have one
   height in each state, so what stands under them never moves. A list is as
   high as its rows.
2. **Data stays.** Late data and data without a connection stay on the page
   and work. Only a part that never got its data is blank.
3. **One cause, one place.** A lost connection is one line for the page. A
   late source is one mark at its part.
4. **The words say what to do.** A failure gives its cause and one button,
   "Try again". An empty part says what is not there. A late part needs no
   action, so it has no button.
5. **A quick load shows nothing.** The word "Loading" comes after 400 ms. A
   part that has its data sooner never says it.

An author names each part of the page that gets its data together
(`data-part`), says how long that data stays fresh (`data-fresh`), and writes
one sentence for the case that there is none (`p.why`). The host gives the
state of each part, and the kit shows it
([contract](showcase-src/HOOKS.md#data-states)). A page with no host has its
states in the HTML.

| State of a part | Mark | Words | A chart, a meter, the numbers | A list, a table |
| --- | --- | --- | --- | --- |
| Loading | A ring, after 400 ms | "Loading" | The frame: the border, open cells, and a ruled blank for each number | Ruled rows |
| Empty | None | The sentence of the author | The sentence stands in the frame of the chart. Zero is a value: the meter shows 0 of 30, and a number that does not exist is the word "none" | Closes to the sentence |
| Late | Triangle, `warn` | The age: "12 min old" | The data, unchanged | The data, unchanged |
| Failed | Cross, `bad` | "Did not load", then the number of tries | The cause and the button stand in the frame | Closes to the cause and the button |

Each part has one place for its mark and words, at the right end of a line
that the piece already has. No state adds a line or moves one.

| Part of the design | What it does |
| --- | --- |
| The frames | In Survey a number that waits is a ruled blank, and a row that waits is a ruled row with an open mark. The other nine directions show the frame of each part and no more |
| The move | Settle is the move from loading to data. It is a cut at Still and a fade of 200 ms at Quiet. At Plotted the chart draws when its own data comes |
| Try again | The loading frame shows in the frame after the press, and the focus goes to the part |
| The age | "<1 min old", "12 min old", "3 h old", then "12 days old". It grows each minute. A screen reader also gets the time of the last update |
| The line of the connection | While the connection is off, the Sync line stays at the top edge when its section is in view, 40 px high. It says since when, and how many changes wait. When the connection is back it says "Live" there for 2 s, and then goes back to its place |
| A page with no host | The kit writes the age after the date, from one day on, with a triangle after the time that the author gave. A missing value is a gap in the line with the words "no data" |
| Without script, and in print | Without script the page shows the data of its HTML and the states that the author wrote. A report then says its date and no age. Print leaves out the word "Loading", the button and the line at the top edge |

The contact sheet shows
[the first screens of the six states on a phone](evidence/survey-states.webp),
with A and E in dark. More pictures show
[each piece in each state](evidence/survey-states-pieces.webp),
[the console as it fills](evidence/motion-states-load.webp),
[the report as it fills and its chart draws](evidence/motion-states-load-plotted.webp),
[a press on Try again](evidence/motion-states-retry.webp) and
[the line at the top edge, and the connection back](evidence/motion-states-offline.webp).

**Where each state is better**, for a reader on a phone:

| State | Better at | Weaker at |
| --- | --- | --- |
| A Loads | A calm start. The console is 2,303 px long before its data and after it | The first screen of a phone has all its numbers after 0.25 s, so a reader scrolls to the chart and presses Replay to see the ruled sheet. A list that gets more or fewer rows than its frame moves what stands under it, one time |
| B Empty | A quiet day. The reader sees that all is well and that nothing is broken. The chart keeps its 186 px | The lists close, so the console is 1,727 px long, 576 px less than with data. Three marks stand beside three small numbers, and the page looks bare |
| C Late | Trust. The reader can use the data and knows how old it is | The first screen of a phone. The rows start far down the page, and nothing at the top says that they are late |
| D Offline | A phone that loses its signal. All data stays, and the page has one warning and not five | The line takes 40 px of a small screen for as long as the connection is off. The same age stands four times on the page |
| E Failed | A page with many sources. One bad answer costs one part and not the page | The cause. "The server gave an error (502)." helps the person who runs the server, and says little to a reader. The line of the claim stays blank over the failed chart |
| F No host | A page that somebody finds in a search a month later | The age needs script. Without it the date stands alone. The author chooses the limit of seven days, and nothing checks it |

**Joe took the rules of this round on 2026-12-24 (D21): each part has its own
state and keeps its place.** The creative lead recommended the five rules for
each page that shows live data. The weakest state is C: on a phone the age of the rows stands
under the first screen. A mark at the top of the page for each late part
breaks rule 3, so the rule stays, and the tab counts of a late list are the
open point.

**What the round asked of the kit.**

- The host seam got the state of each part (`parts`), a clock (`now()`) and
  the time of a lost connection.
- The sample pages have a host of their own, `cases.js`, with a list of cases.
  It is 4.6 kB and no part of the kit.
- An empty filter got a button, "Clear filter".
- A chart keeps its frame when it is empty or failed. The first build closed
  an empty chart to its sentence, and the list under it moved by 160 px.
- The explorer got an entry with its own connection, and a wide start with
  desktop first screens, three by two.

The pieces grew by 8.6 kB, the motion layer by 2.1 kB and the
grammar of Survey by 1.5 kB.

The round has five limits. Only Survey has the ruled blank and the ruled
rows. The frame of a list has the rows of the sample page: a real host must
send the claim or its number of lines, and the number of rows, before the
data. No sample page has a value that changes, so the wash of a changed value
has no picture. In the wide start, state A plays one time and then looks like
a fresh page. The checks ran in headless Chromium only, with no screen reader
and no real loss of a connection.

### How to judge round eight

1. **Open the file on the phone.** It starts at A Loads, on the console. On a
   wide screen it opens with the first screens of the six states, three by
   two, in the desktop form.
2. **Scroll to the chart and press Replay**, the round arrow in the top bar.
   The frame waits, says "Loading", and the chart comes.
3. **Open the Report tab** and press Replay. Each chart draws when its own
   data comes.
4. **Step to B** with the arrow, and press each tab of the list.
5. **Step to C** and scroll to the rows. The triangle and the age stand over
   them.
6. **Step to D** and scroll down. The line stays at the top edge. Open a row
   and press **Approve**: the line says that one change waits. Then open
   **View** and set the connection to **Live**.
7. **Step to E.** Press **Try again** in the chart, and then under Actions,
   two times.
8. **Step to F.** See the age beside the date, the gap in the first chart,
   and the figure with no data.
9. **Switch to dark.**
10. **Say which states hold**, and which one needs more work.

## What to look at next

Joe asked what else to look at. The list is in the order that the creative
lead recommends. Each look is a page of the same kind as round two: Survey,
sample or real content, phone first.

| Order | Look | Why | What Joe gets |
| --- | --- | --- | --- |
| 1 | Motion | Joe's favourite sites feel clean because of how they move. Round one had almost no motion | Round two, ready now. Round three adds the story page |
| 2 | Charts at phone width | The one complaint about Survey came from a chart. Charts carry the colour, and from round two they carry the motion | Round five showed each chart form of the house at 390 px, at two densities. Joe took the split (D19) |
| 3 | Real pages | Sample pages are kind to a design. A long real report and a real runbook are harder | Round six showed three live pages rebuilt in Survey, each beside a picture of the page of today. Joe found that all three hold. The next look was a compact grid for the story, and round seven shows it in four states. Joe took the grid with the colours of B (D20), and a second pass made it bounded. A third pass lets a reader hold a square and see its thread of linked issues, and Joe found that it holds |
| 4 | A mark of our own | Survey is clean. Riso and Plate hold ideas that can make it ours (D17) | Round three, ready now: the marker, overprint and the project colourways, each behind a switch |
| 5 | The states between | A site shows its quality when data loads, is empty, is late or fails | Round eight showed a console in five states and a report with no host, with the move between the states. Joe took its rules: each part has its own state (D21) |
| 6 | Outside the page | Most people meet a page first as a link card or an image in Discord | The link card, the Discord image and the printed sheet in Survey |
| 7 | Between pages | A list row that opens into its own page gives a site its sense of place | Round four showed the move inside one page, and Joe took the sheet (D18). A page for each item needs a shell with more than one page, so it comes with P3 |

On 2026-12-24 Joe chose to answer D2 to D6 before another look, and answered
them on the same day
([the decisions](03-unified-architecture-plan.md#12-decisions-for-joe)). On
2026-12-25 Joe answered the last decisions and started phase 1. Joe asked for
no further look.

## How to judge them

Open [showcase.html](showcase.html) on the phone. Fifteen minutes is enough.

1. **Start with all ten.** Press View, then Ten directions. The grid shows
   every first screen. Tap one to open it. The arrows step to the next
   direction and keep the reading place.
2. **Decision page.** In each direction, time how long the pick takes to
   find. The recommended option and its reason must be on the first screen.
3. **Report page.** The first screen must show the claim and the lead
   number. Scroll once: the first chart must be readable without a pinch.
4. **Console page.** Use it with one thumb: switch a tab, filter, open a
   row, press Approve, press Undo.
5. **Switch to dark.** A direction that only inverts fails. Look for a
   dark mode that was drawn.
6. **Set Connection to Offline** in the View panel. The live block must say
   what waits and why, in words.
7. **Mark Keep or Drop.** Tap the direction's name to open the list. "Copy
   my picks" puts the shortlist on the clipboard. Paste it back to the
   session.

Two facts lower the stakes. A direction is a token file plus about 300
lines of grammar, so the choice is cheap to reverse. A single device can
move between directions: the last line of each brief names what to take
from a direction that loses.

## The ten at a glance

| # | Direction | In one line |
| --- | --- | --- |
| 01 | **Ink** | The house today, with the drift removed. Ink interface, hairlines, one hot data hue. |
| 02 | **Unigrid** | Swiss signage. A black band carries every title; strip-map steps; lettered state discs. |
| 03 | **Ulm** | A page is a product. Housing, display window, printed legends, keys. |
| 04 | **Manual** | A sheet from a workshop manual. Bands, spec rows, keyed figures, a title block. |
| 05 | **Survey** | A map sheet. Neatline frames, a red route for steps, italic notes. |
| 06 | **Broadsheet** | The data desk. Salmon newsprint, serif headlines, red-tag charts. |
| 07 | **Flight Deck** | Aviation documents and displays. Briefing strip, target bugs, checklists. |
| 08 | **Blotter** | Terminal by night, green-bar ledger by day. Monospace density. |
| 09 | **Riso** | A two-ink zine. Overprint charts, highlighter, stamps, hard offsets. |
| 10 | **Plate** | Colour is structure. Flat planes of one Wada colourway per page. |

| # | Display type | Text type | Ground | Corners | Colour stance |
| --- | --- | --- | --- | --- | --- |
| 01 | Inter | Inter | House neutral | 6 / 10 px | Ink interface, hue in data only |
| 02 | Archivo, 800, narrow | Archivo | Pure white, pure black | 0 | Ink plus Swiss red |
| 03 | Hanken Grotesk; Doto digits | Hanken Grotesk | Warm grey housing | 8 px, hard edge | One orange |
| 04 | Schibsted Grotesk, 700 | Schibsted Grotesk; mono chrome | True white sheet | 0 | One spot colour |
| 05 | Source Serif 4 | Source Sans 3; italic serif notes | Map white, blue-black ink | 2 px | Tints with fixed meaning |
| 06 | Newsreader | Newsreader; narrow Archivo labels | Salmon newsprint | 0 to 2 px | Press red on warm paper |
| 07 | B612 | B612; B612 Mono | Blue-black glass, cool paper | 2 to 4 px | One meaning per hue |
| 08 | Iosevka Charon Mono, 700 | Iosevka Charon | Warm black, ledger green-white | 0 | Ink plus terminal orange |
| 09 | Bricolage Grotesque, 800, narrow | Bricolage Grotesque; Space Mono | Paper white | 0, 2 px borders | Two inks and a highlighter |
| 10 | Fraunces | Karla | House neutral plus planes | 14 px planes | The colourway builds the page |

## Scores

One reviewer gave these scores from the pages in the showcase, at 390 px and
1360 px, in light and dark. 5 is the best score. Treat them as an opinion to
test. The showcase is the evidence.

| # | Direction | Skim | Depth | Phone | Dark | Agent-proof | Distinct | Change |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 01 | Ink | 4 | 4 | 5 | 5 | 4 | 2 | Small |
| 02 | Unigrid | 5 | 4 | 5 | 4 | 5 | 4 | Medium |
| 03 | Ulm | 4 | 3 | 5 | 5 | 3 | 5 | Medium |
| 04 | **Manual** | 3 | 5 | 4 | 4 | 5 | 4 | Small to medium |
| 05 | Survey | 3 | 4 | 4 | 4 | 3 | 5 | Large |
| 06 | Broadsheet | 5 | 4 | 4 | 4 | 4 | 4 | Large |
| 07 | Flight Deck | 5 | 4 | 4 | 5 | 4 | 5 | Large |
| 08 | Blotter | 3 | 5 | 3 | 5 | 4 | 4 | Medium |
| 09 | Riso | 5 | 2 | 4 | 4 | 2 | 5 | Large |
| 10 | Plate | 4 | 3 | 4 | 4 | 3 | 5 | Medium |

| Column | Question |
| --- | --- |
| Skim | Does a reader get the claim and the lead number in three seconds? |
| Depth | Does the page serve a reader who goes to the end: long text and dense records? |
| Phone | How good are one-thumb use and density at 390 px? |
| Dark | Does the dark theme have its own drawing? |
| Agent-proof | How hard is it for an agent to make a bad page in this grammar? |
| Distinct | Does a reader know at a glance who made the page? |
| Change | How large are the rule changes and the migration? |

The [recommendation](#recommendation) is at the end of this file.

## What each direction asks Joe to change

`docs/visuals.md` says a new palette, hue, font or corner radius needs Joe's
decision. This table lists what each direction needs. The size in the font
column is the whole direction's font payload: Latin WOFF2 files, all under
the SIL Open Font License ([FONTS.md](showcase-src/FONTS.md)). JetBrains Mono
carries code in six directions, and the size includes it.

| # | New fonts | New hues | Shape | Other rule changes |
| --- | --- | --- | --- | --- |
| 01 | JetBrains Mono replaces the system mono. 87 KiB | none | none | Focus ring becomes ink. Schibsted Grotesk leaves the artifact headings. |
| 02 | Archivo. 128 KiB | Swiss red, cobalt, green | Radius 0; 4 px rules | Inverse bands carry text. |
| 03 | Hanken Grotesk, DM Mono, Doto. 67 KiB | Jasper retuned for the grey housing | Radius 8; 2 px hard bottom edge | Warm-grey ground replaces the house ground. One orange key: a hue on a control. |
| 04 | Schibsted Grotesk ships today; JetBrains Mono is new. 85 KiB | none (Peach is listed) | Radius 0 | Ground becomes `#ffffff`. Mono chrome labels. |
| 05 | Source Sans 3, Source Serif 4. 207 KiB | Route red, map blue, woodland green | Radius 2 | Blue-tinted neutrals. Tint washes carry meaning. Spaced capitals on section kickers. |
| 06 | Newsreader, Archivo (narrow). 281 KiB | Press red, deep teal, violet | Radius 0 to 2 | Salmon ground: a warm ground was vetoed twice in other forms. Capitals on the kicker. |
| 07 | B612, B612 Mono. 71 KiB | Magenta, cyan, violet | Radius 2 to 4 | Capitals on labels. Cyan on the selection and the focus ring. The magenta measures 345° to 351°, at the edge of the hot range. |
| 08 | Iosevka Charon and its mono. 56 KiB | Terminal orange, ledger blue, violet | Radius 0; tighter spacing | Green-tinted light ground. Capitals on codes. Orange on the selection, and on the focus ring in dark. |
| 09 | Bricolage Grotesque, Space Mono. 109 KiB | Fluorescent pink, riso blue, violet | 2 px borders; hard offset shadow | Yellow highlighter ground. Stamps may sit 1.5° off level. Colour planes carry text. The primary button is pink: a hue on a control. |
| 10 | Fraunces, Karla. 216 KiB | none (all four listed colourways) | Radius 14 on planes | Colour leaves the data layer and builds structure. |

**The hue rule narrows the palettes.** The guide keeps the focal hue in the
hot range. Seven of the ten default focal hues sit between 30° and 45°.
Survey, Flight Deck and Riso move furthest, to red, magenta and pink. The
directions differ in grammar, type and neutrals more than in hue. Each grammar
can also run on a listed colourway: Ink, Manual and Plate do so in the
showcase.

## 01 Ink: the house, finished

**Thesis.** The current house language with the drift removed. Quiet by
default, one loud moment.

**Lineage.** `docs/visuals.md` house layer, the jomcgi.dev inner pages,
[Dieter Rams](../designers/dieter_rams.md), Edward Tufte.

**Type.** Inter for all text. JetBrains Mono for code and tabular facts.
Title 30 to 48 px at weight 650.

<!-- tokens:ink:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#fbfbfa` | `#101012` | The page |
| Surface | `#ffffff` | `#17171a` | Panels and controls |
| Band | `#f2f2ef` | `#1d1d21` | Header strips, wells, zebra bars |
| Ink | `#16161a` 17.4:1 | `#ededf0` 16.3:1 | Text and the interface |
| Secondary ink | `#63636b` 5.7:1 | `#a3a3ab` 7.6:1 | Labels and notes |
| Line | `#86868c` 3.5:1 | `#7c7c84` 4.6:1 | Control edges, context series |
| Hairline | `#e4e4e0` | `#2a2a2f` | Separators, gridlines |
| Focal | `#f85d2e` 3.1:1 | `#f99073` 8.4:1 | The series the claim is about |
| Comparison | `#3767cb` 5.1:1 | `#5a89e6` 5.6:1 | What the focal is measured against |
| Third | `#2f938a` 3.6:1 | `#39b7ac` 7.7:1 | One more named series |
| Select | `#16161a` 17.4:1 | `#ededf0` 16.3:1 | The current tab, row or step |
| Focus | `#16161a` 17.4:1 | `#ededf0` 16.3:1 | The focus ring |
| Inverse plane | `#0e100e` | `#0e100e` | Bands, readout glass |
| Text on inverse | `#dfe3d2` 14.6:1 | `#dfe3d2` 14.6:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 37° / 36°, comparison 263° / 263°, third 186° / 187°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:ink:end -->

**Surface, border, motion.**
- Hairlines separate content. Nothing is boxed.
- Corners 6 px on controls, 10 px on boxes. No shadow.
- The lead number sits on the dark readout glass: the one loud moment.
- State fades take 120 ms. Nothing else moves.

**Data and diagrams.**
- Jasper focal on ink context, hairline grid, round points, direct labels.
- Flow nodes are 1 px boxes. The changed node gets a 2 px focal edge and a
  10% wash.
- State marks are 10 px squares: outline, half, solid, tick, triangle, cross.

**Phone.** Strong. It is the densest quiet layout and nothing competes with
the claim. **Desktop.** Calm, with a risk: at 1360 px a report can read as
anonymous.

**Best for.** Everything, as the safe default. **Weakest at.** Character. A
reader cannot tell at a glance that Joe's factory made the page.

**Take from it.** The readout glass. The `01 02 03` parts-list numerals.

## 02 Unigrid: Swiss signage

**Thesis.** The band is the brand. A black band carries the title on every
page. Under it sit a strict grid, bold grotesk and thick rules. A page reads
at a glance, like a sign.

**Lineage.** Massimo Vignelli's Unigrid for the US National Park Service
(1977) and his New York subway signage. Josef Müller-Brockmann's grid.

**Type.** Archivo, one variable family, and JetBrains Mono for code. Title
34 to 68 px at weight 800 and 92% width, leading 1.0. Weight carries the
hierarchy; labels stay sentence case.

<!-- tokens:unigrid:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#ffffff` | `#0c0c0d` | The page |
| Surface | `#ffffff` | `#151517` | Panels and controls |
| Band | `#f1f1ee` | `#1c1c1f` | Header strips, wells, zebra bars |
| Ink | `#0b0b0c` 19.7:1 | `#f4f4f1` 17.7:1 | Text and the interface |
| Secondary ink | `#54545a` 7.5:1 | `#b0b0ae` 9.0:1 | Labels and notes |
| Line | `#808086` 3.9:1 | `#86868a` 5.4:1 | Control edges, context series |
| Hairline | `#dcdcda` | `#2c2c2f` | Separators, gridlines |
| Focal | `#d92b17` 4.9:1 | `#ff6b57` 7.0:1 | The series the claim is about |
| Comparison | `#1f5fd0` 5.8:1 | `#6f9ff5` 7.4:1 | What the focal is measured against |
| Third | `#168f5c` 4.1:1 | `#46c48f` 8.9:1 | One more named series |
| Select | `#0b0b0c` 19.7:1 | `#f4f4f1` 17.7:1 | The current tab, row or step |
| Focus | `#0b0b0c` 19.7:1 | `#f4f4f1` 17.7:1 | The focus ring |
| Inverse plane | `#0b0b0c` | `#f4f4f1` | Bands, readout glass |
| Text on inverse | `#ffffff` 19.7:1 | `#0c0c0d` 17.7:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 31° / 30°, comparison 261° / 261°, third 159° / 162°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:unigrid:end -->

**Surface, border, motion.**
- Corners 0. No shadow. Rules are 4 px, 2 px and 1 px ink.
- Each section opens with a 4 px bar. On desktop the section heads hang in a
  left rail.
- The hero and the foot are inverse bands. No motion signature.

**Data and diagrams.**
- Ink bars with the focal bar red. 3 px lines, a 2 px baseline, no grid.
- Steps and timelines are a strip map: one 4 px line with station dots.
- States and people are lettered discs. The letter carries the state, so
  colour is spare. Blocked and failed use a diamond: a stopped item has its
  own shape.
- A flow is a transit line. The changed leg is red.

**Phone.** Very strong. The band puts the claim in the top 200 px. The
strip map makes progress readable at arm's length. **Desktop.** The hanging
rail gives a depth reader a fast index. **Tradeoff.** In dark mode the band
turns paper white. It keeps the identity and costs some glare at night.

**Best for.** Reports, status, decisions, short explainers. **Weakest at.**
Dense consoles and very long reading: thick rules and large numerals cost
rows.

**Take from it.** Strip-map steps. Lettered state discs. The inverse foot
that mirrors the hero.

## 03 Ulm: the instrument

**Thesis.** A page is a product: a housing, a display window, printed
legends and keys. It extends the home-page hardware unit into a system.

**Lineage.** [Dieter Rams](../designers/dieter_rams.md) and the Braun
design department (ET 66, T 3, T 1000). The Ulm School. Teenage Engineering
as the playful heir.

**Type.** Hanken Grotesk for text and titles. DM Mono for lowercase
legends. Doto, a dot-matrix face, only for numerals in the display window.

<!-- tokens:ulm:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#eceae5` | `#171716` | The page |
| Surface | `#f8f7f3` | `#212120` | Panels and controls |
| Band | `#e2e0da` | `#111110` | Header strips, wells, zebra bars |
| Ink | `#141413` 15.3:1 | `#efeee9` 15.4:1 | Text and the interface |
| Secondary ink | `#51504b` 6.7:1 | `#aeada6` 8.0:1 | Labels and notes |
| Line | `#7f7e78` 3.4:1 | `#85847e` 4.8:1 | Control edges, context series |
| Hairline | `#d6d4cd` | `#2f2f2c` | Separators, gridlines |
| Focal | `#e25420` 3.2:1 | `#ff8a5c` 7.7:1 | The series the claim is about |
| Comparison | `#3b5fb5` 5.0:1 | `#7e9ff0` 6.9:1 | What the focal is measured against |
| Third | `#1c7f73` 4.0:1 | `#4cc2b3` 8.3:1 | One more named series |
| Select | `#141413` 15.3:1 | `#efeee9` 15.4:1 | The current tab, row or step |
| Focus | `#141413` 15.3:1 | `#efeee9` 15.4:1 | The focus ring |
| Inverse plane | `#10120f` | `#0a0b0a` | Bands, readout glass |
| Text on inverse | `#dfe3d2` 14.4:1 | `#dfe3d2` 15.1:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 38° / 42°, comparison 265° / 266°, third 183° / 184°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:ulm:end -->

**Surface, border, motion.**
- A panel holds a part that measures or moves: a chart, the stats, a table,
  a live block. Prose, steps and spec rows print on the housing.
- A panel has radius 8, a 1 px edge and a 2 px solid bottom edge. Blur is
  never used.
- Controls are keys. A press moves the key 1 px (80 ms).
- The display glass is dark in both themes.

**Data and diagrams.**
- The lead number shows in the display window in 80 px dot-matrix numerals,
  with a ruled scale, a needle at the value and a pointer at the target.
- A capacity meter is a row of dots, lit and unlit: 22 of 30 slots.
- States are indicator lights with a word. Tabs are latched keys.

**Phone.** The best touch affordance of the ten: a key looks pressable.
**Desktop.** Panels form a clear modular grid. **Tradeoff.** Panels cost
vertical space, so density is lower. The panel rule prevents a stack of
cards only while an agent follows it. A page with no lead number, such as
the explainer, has no display window.

**Best for.** Consoles, tools, decision ballots. **Weakest at.** Long
reading and dense reports.

**Take from it.** The display window. The discrete slot meter. The key
press.

## 04 Manual: the workshop sheet

**Thesis.** Every artifact is a sheet from a workshop manual: numbered
paragraphs, bands, spec rows, keyed figures and a title block. The blog's
Haynes register stops being an exception and becomes the rule.

**Lineage.** Haynes workshop manuals. Engineering title blocks. The retired
hub "sheet" language that Joe chose in 2026 and recorded in
`.impeccable.md`.

**Type.** Schibsted Grotesk for titles and text, at document scale (title
26 to 34 px, weight 700). JetBrains Mono for all chrome: band labels, spec
labels and captions.

<!-- tokens:manual:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#ffffff` | `#121214` | The page |
| Surface | `#ffffff` | `#18181b` | Panels and controls |
| Band | `#f1f1f1` | `#1f1f23` | Header strips, wells, zebra bars |
| Ink | `#131315` 18.6:1 | `#ececee` 15.9:1 | Text and the interface |
| Secondary ink | `#55555b` 7.4:1 | `#a6a6ad` 7.7:1 | Labels and notes |
| Line | `#89898f` 3.5:1 | `#808088` 4.8:1 | Control edges, context series |
| Hairline | `#e2e2e2` | `#2b2b30` | Separators, gridlines |
| Focal | `#f85c31` 3.2:1 | `#f99175` 8.3:1 | The series the claim is about |
| Comparison | `#2c82e1` 3.9:1 | `#62a4f4` 7.2:1 | What the focal is measured against |
| Third | `#9148ac` 5.6:1 | `#af6cc9` 5.2:1 | One more named series |
| Select | `#131315` 18.6:1 | `#ececee` 15.9:1 | The current tab, row or step |
| Focus | `#131315` 18.6:1 | `#ececee` 15.9:1 | The focus ring |
| Inverse plane | `#131315` | `#ececee` | Bands, readout glass |
| Text on inverse | `#ffffff` 18.6:1 | `#121214` 15.9:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 36° / 36°, comparison 254° / 254°, third 316° / 316°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:manual:end -->

**Surface, border, motion.**
- Corners 0. No shadow. Strokes run between things and never around them.
- Each section opens with a tinted band that carries its number.
- Rules end where the text ends. No motion signature.

**Data and diagrams.**
- Black marks plus one spot colour on the focal series or the changed part.
- Figures are captioned "Fig. 2" and carry numbered callouts with a
  `Key | Part` table.
- Stats are spec rows: a mono label column and the value beside it.
- The foot is a title block: source, metric, as-of and maker in ruled cells.

**Phone.** Dense and calm. A spec row holds a fact in one line where a tile
takes 130 px. **Desktop.** The best depth-reader page of the ten.
**Tradeoff.** The title stays small by design, so the first screen has less
punch than Unigrid or Broadsheet.

**Best for.** Explainers, runbooks, audits, any record. It also matches the
structure that the landing page, runbooks and Grimoire already carry.
**Weakest at.** A celebratory report; it will not shout.

**Take from it.** Bands. Spec rows. The title-block foot. Hanging section
numbers.

## 05 Survey: the map sheet

**Thesis.** A page is a map sheet: a neat frame, layered tints and a route
drawn in red. Type changes voice by meaning: upright sans for facts, italic
serif for commentary.

**Lineage.** Ordnance Survey Landranger and Explorer sheets. Swiss national
maps. Hill-walking route cards.

**Type.** Source Sans 3 for text and labels. Source Serif 4 for the title
and, in italic, for ledes, notes and chart annotations.

<!-- tokens:survey:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#fcfcfa` | `#0d1420` | The page |
| Surface | `#ffffff` | `#131c2b` | Panels and controls |
| Band | `#eef3f8` | `#18243a` | Header strips, wells, zebra bars |
| Ink | `#14181f` 17.3:1 | `#e8eef6` 15.8:1 | Text and the interface |
| Secondary ink | `#4d5663` 7.2:1 | `#a4b3c6` 8.6:1 | Labels and notes |
| Line | `#73808f` 3.9:1 | `#7f8fa6` 5.6:1 | Control edges, context series |
| Hairline | `#dbe4ee` | `#223046` | Separators, gridlines |
| Focal | `#d92e44` 4.6:1 | `#ff7384` 7.1:1 | The series the claim is about |
| Comparison | `#2a6fd1` 4.8:1 | `#6aa5f7` 7.3:1 | What the focal is measured against |
| Third | `#23804e` 4.8:1 | `#4ab47f` 7.1:1 | One more named series |
| Select | `#14181f` 17.3:1 | `#e8eef6` 15.8:1 | The current tab, row or step |
| Focus | `#14181f` 17.3:1 | `#e8eef6` 15.8:1 | The focus ring |
| Inverse plane | `#14233a` | `#e8eef6` | Bands, readout glass |
| Text on inverse | `#f2f6fb` 14.5:1 | `#0d1420` 15.8:1 | Text on that plane |

| Colourway | Focal | Comparison | Third |
| --- | --- | --- | --- |
| Jasper | `#f85d2e` 3.1:1 / `#f99073` 8.1:1 | `#3767cb` 5.2:1 / `#5a89e6` 5.4:1 | `#2f938a` 3.6:1 / `#39b7ac` 7.5:1 |
| Peach | `#f85c31` 3.1:1 / `#f99175` 8.2:1 | `#2c82e1` 3.8:1 / `#62a4f4` 7.1:1 | `#9148ac` 5.5:1 / `#af6cc9` 5.1:1 |
| Russet | `#f75c43` 3.1:1 / `#f98f7c` 8.1:1 | `#7355c3` 5.4:1 / `#9078de` 5.2:1 | `#2d938d` 3.6:1 / `#3ab7af` 7.5:1 |
| Eosine | `#f7577d` 3.1:1 / `#f98b9e` 8.1:1 | `#3269cd` 5.1:1 / `#568ae6` 5.4:1 | `#b759b3` 4.0:1 / `#d47dcf` 6.7:1 |

Each colourway cell is light / dark. All four are the listed values. Measured OKLCH hues, light / dark: focal 20° / 15°, comparison 258° / 257°, third 155° / 159°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:survey:end -->

**Surface, border, motion.**
- The hero and each figure sit in a neatline (a thin line inside a thick
  one). Corners 2 px.
- Nothing lies under data. Round one drew a 24 px grid ground under each
  figure, and Joe found that it made a chart harder to read.
- Each section carries a grid reference ("B2") that notes can cite.

**Data and diagrams.**
- The value lines are the only grid of a chart. The focal line is the red
  route.
- Steps are a route: a dashed red line through numbered waypoints.
- States are map symbols, and presence marks are pins. A boundary in a flow
  is a tinted area with a dashed edge.
- A capacity meter is a map grid: one square is one slot.

**Phone.** The route reads well as a vertical line. **Desktop.** The route
runs across the page. **Tradeoff.** The italic and tint conventions need
discipline; an agent that ignores them produces a plain page with odd
italics.

**Best for.** Explainers, journeys, trip and hike tools. **Weakest at.**
Dense consoles.

**Take from it.** The italic voice for commentary. Section grid references.

## 06 Broadsheet: the data desk

**Thesis.** Newspaper practice already solved the skimmer: headline,
standfirst, the numbers, a chart with a claim. Warm newsprint, serif
headlines, narrow labels.

**Lineage.** The Financial Times and Economist chart desks. Front pages.
Bloomberg Businessweek under Richard Turley, where
[Tracy Ma](../designers/tracy_ma.md) worked.

**Type.** Newsreader for headlines (34 to 64 px) and reading text
(17.5 px). Archivo at 75% width for kickers, chart titles and tables.

<!-- tokens:broadsheet:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#fcefe3` | `#1a1714` | The page |
| Surface | `#fff7ef` | `#231f1b` | Panels and controls |
| Band | `#f3e2d2` | `#2b2621` | Header strips, wells, zebra bars |
| Ink | `#1b1713` 15.8:1 | `#f5ebe0` 15.2:1 | Text and the interface |
| Secondary ink | `#54493f` 7.7:1 | `#b9ab9c` 8.0:1 | Labels and notes |
| Line | `#7d6f62` 4.3:1 | `#8e8173` 4.7:1 | Control edges, context series |
| Hairline | `#e6d5c4` | `#352e28` | Separators, gridlines |
| Focal | `#dd2a1b` 4.2:1 | `#ff6e5a` 6.5:1 | The series the claim is about |
| Comparison | `#0f6f8f` 5.0:1 | `#58b4d6` 7.6:1 | What the focal is measured against |
| Third | `#5a4bb0` 6.1:1 | `#a99cf3` 7.4:1 | One more named series |
| Select | `#1b1713` 15.8:1 | `#f5ebe0` 15.2:1 | The current tab, row or step |
| Focus | `#1b1713` 15.8:1 | `#f5ebe0` 15.2:1 | The focus ring |
| Inverse plane | `#1b1713` | `#f5ebe0` | Bands, readout glass |
| Text on inverse | `#fcefe3` 15.8:1 | `#1a1714` 15.2:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 30° / 30°, comparison 228° / 225°, third 286° / 290°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:broadsheet:end -->

**Surface, border, motion.**
- Salmon ground, near-black warm ink. Secondary text stays above 7:1.
- 1 px ink rules and a double rule under the hero and above the foot.
- Desktop: a story column of eight beside a sidebar of four.

**Data and diagrams.**
- Charts open with a short red tag, a bold narrow claim and an italic
  source line.
- "By the numbers" holds the stats in large serif numerals.
- Tables are markets tables: narrow type, thin rules, signed deltas.

**Phone.** The best reading text of the ten; a serif at 17.5 px carries
long explainers. **Desktop.** The sidebar keeps numbers beside the story.
**Tradeoff.** The warm ground is a stretch: Joe vetoed cream and parchment
grounds twice. This version keeps every text colour dark and strong. The
salmon is pale, and it can read as cream at thumbnail size.

**Best for.** Weekly reports, incident reviews, anything with a story.
**Weakest at.** Tool chrome; a console in newsprint looks borrowed.

**Take from it.** "By the numbers". The red-tag chart header. Serif
reading text for long pages.

## 07 Flight Deck: the checklist and the glass

**Thesis.** Aviation documents and displays are built to be read under
stress in three seconds. This direction takes the briefing strip, the
target bug, the checklist and the rule that each hue has one meaning.

**Lineage.** Airbus cockpit displays and the B612 typeface drawn for them.
Approach-plate briefing strips. Quick-reference checklists. The aviation
colour convention: magenta for the commanded target, cyan for the selected
value, green for normal, amber for caution, red for warning.

**Type.** B612 for text, titles and numbers. B612 Mono for labels, keys,
states and code. Labels in capitals, the convention for a word that is a
state.

<!-- tokens:flightdeck:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#f3f5f4` | `#0a0d10` | The page |
| Surface | `#ffffff` | `#11161b` | Panels and controls |
| Band | `#e6eaea` | `#171e25` | Header strips, wells, zebra bars |
| Ink | `#0c1116` 17.3:1 | `#e9eef2` 16.7:1 | Text and the interface |
| Secondary ink | `#46525d` 7.3:1 | `#a3b2c0` 9.0:1 | Labels and notes |
| Line | `#6b7885` 4.1:1 | `#7a8a99` 5.5:1 | Control edges, context series |
| Hairline | `#d5dbe0` | `#222b34` | Separators, gridlines |
| Focal | `#c3147e` 5.2:1 | `#ee4fb5` 6.0:1 | The series the claim is about |
| Comparison | `#0a6fa6` 5.0:1 | `#3fc8f0` 10.0:1 | What the focal is measured against |
| Third | `#6a4fd0` 5.3:1 | `#b29bf7` 8.3:1 | One more named series |
| Select | `#0a6fa6` 5.0:1 | `#3fc8f0` 10.0:1 | The current tab, row or step |
| Focus | `#0a6fa6` 5.0:1 | `#3fc8f0` 10.0:1 | The focus ring |
| Inverse plane | `#0c1116` | `#e9eef2` | Bands, readout glass |
| Text on inverse | `#e9eef2` 16.2:1 | `#0a0d10` 16.7:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 351° / 345°, comparison 241° / 222°, third 288° / 294°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:flightdeck:end -->

**Surface, border, motion.**
- Dark first. Panels with 1 px frames, corners 2 to 4 px. No glow.
- Light mode is the paper checklist: black frames on cool white.
- No motion signature.

**Data and diagrams.**
- The hero is a briefing strip: boxed fields in a fixed order.
- Each stat is a readout with a scale, the present value and a magenta
  target bug. Every number answers "compared to what?".
- Steps are a checklist with dot leaders. States are annunciators.
- Charts use axis ticks and boxed endpoint labels. In a line chart the series
  is ink and the target is magenta, so magenta always means the target.
- Tabs are page keys with the count above the name. All four fit a phone.

**Phone.** Glanceable. The briefing strip and the bugs carry a report in
one screen. **Desktop.** Dense and ordered. **Tradeoff.** It needs the
largest rule changes: capitals, and two hues on the interface. Cyan marks
both the selection and the comparison series, which strains the rule of one
meaning for each hue.

**Best for.** Consoles, live status, decisions under time pressure.
**Weakest at.** Long narrative.

**Take from it.** The target bug on every stat. The dot-leader checklist.
The agent shown as AUTO.

## 08 Blotter: the terminal and the ledger

**Thesis.** Maximum honest density for the depth reader. A trading blotter
at night, green-bar ledger paper by day. Hierarchy comes from inverse bars
and weight, never from size.

**Lineage.** The Bloomberg Terminal. Accountants' green-bar paper. `htop`.

**Type.** Iosevka Charon for everything: the mono cut for data and chrome,
the proportional cut for reading text. It is narrow: a 390 px screen holds
about 50 columns at 14 px.

<!-- tokens:blotter:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#f6f8f3` | `#0d0d0b` | The page |
| Surface | `#fcfdfb` | `#151512` | Panels and controls |
| Band | `#e5efe1` | `#1d1c18` | Header strips, wells, zebra bars |
| Ink | `#0f140e` 17.4:1 | `#ebe6da` 15.6:1 | Text and the interface |
| Secondary ink | `#455043` 7.9:1 | `#aaa392` 7.7:1 | Labels and notes |
| Line | `#788775` 3.6:1 | `#857e6e` 4.8:1 | Control edges, context series |
| Hairline | `#cfdccb` | `#2a2822` | Separators, gridlines |
| Focal | `#d9601a` 3.5:1 | `#ff9a2e` 9.2:1 | The series the claim is about |
| Comparison | `#1f55b5` 6.5:1 | `#5aa8ff` 7.9:1 | What the focal is measured against |
| Third | `#6b2d9e` 7.9:1 | `#c18cee` 7.6:1 | One more named series |
| Select | `#d9601a` 3.5:1 | `#ff9a2e` 9.2:1 | The current tab, row or step |
| Focus | `#0f140e` 17.4:1 | `#ff9a2e` 9.2:1 | The focus ring |
| Inverse plane | `#0f140e` | `#ebe6da` | Bands, readout glass |
| Text on inverse | `#f6f8f3` 17.4:1 | `#0d0d0b` 15.6:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 45° / 62°, comparison 261° / 253°, third 305° / 308°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:blotter:end -->

**Surface, border, motion.**
- Corners 0. 1 px rules, dotted for subdivisions.
- Zebra bars on every list and table.
- Spacing is tighter than the house spacing. Rows stay 44 px on a phone.

**Data and diagrams.**
- Stats are a ticker: label, value, signed delta and a sparkline.
- Tabs are a function-key bar; number keys switch them.
- States are a glyph, a three-letter code and the word.
- Charts use block bars, stepped lines and a dotted grid.
- The options of a decision stand in one matrix, on a phone too, so all
  three show at once.

**Phone.** The most rows per screen. **Desktop.** A console with no wasted
pixel. **Tradeoff.** Monospace reading text is slower for prose, and the
skimmer gets less help.

**Best for.** Consoles, queues, logs, audits. **Weakest at.** Explainers
and anything a friend reads.

**Take from it.** Ticker cells with sparklines. Function-key tabs. Zebra
bars for dense tables.

## 09 Riso: the two-ink zine

**Thesis.** Print-shop energy with rules: two inks and black, narrow heavy
heads, a highlighter, stamps and hard offset shadows. Where two series
overlap, the inks overprint, and the overlap is information.

**Lineage.** Risograph zines. The Businessweek pages of
[Tracy Ma](../designers/tracy_ma.md). The retired neobrutalist public site
and its rule: hard offsets, never blur.

**Type.** Bricolage Grotesque: title 38 to 84 px at weight 800 and 75%
width. Space Mono for labels and stamps.

<!-- tokens:riso:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#fbfaf6` | `#161514` | The page |
| Surface | `#ffffff` | `#1f1e1c` | Panels and controls |
| Band | `#f1efe8` | `#292725` | Header strips, wells, zebra bars |
| Ink | `#1b1b19` 16.5:1 | `#f6f3ea` 16.4:1 | Text and the interface |
| Secondary ink | `#55534d` 7.4:1 | `#b5b1a5` 8.5:1 | Labels and notes |
| Line | `#7d7b73` 4.1:1 | `#8a867b` 5.0:1 | Control edges, context series |
| Hairline | `#e0ddd3` | `#33312d` | Separators, gridlines |
| Focal | `#f1349f` 3.5:1 | `#ff5fb7` 6.6:1 | The series the claim is about |
| Comparison | `#2a83d8` 3.8:1 | `#4da3ff` 6.9:1 | What the focal is measured against |
| Third | `#6b3fb5` 6.7:1 | `#997bed` 5.6:1 | One more named series |
| Select | `#1b1b19` 16.5:1 | `#f6f3ea` 16.4:1 | The current tab, row or step |
| Focus | `#1b1b19` 16.5:1 | `#f6f3ea` 16.4:1 | The focus ring |
| Inverse plane | `#1b1b19` | `#f6f3ea` | Bands, readout glass |
| Text on inverse | `#fbfaf6` 16.5:1 | `#161514` 16.4:1 | Text on that plane |

Measured OKLCH hues, light / dark: focal 352° / 350°, comparison 251° / 252°, third 296° / 293°. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:riso:end -->

**Surface, border, motion.**
- 2 px ink borders. One hard offset shadow on at most three things per
  screen.
- A stamp may sit 1.5° off level. A control never rotates.
- The primary button is pink, so that its black shadow shows. It moves 3 px
  into the shadow on press (80 ms).

**Data and diagrams.**
- Paired bars overlap by a third and overprint to violet.
- Key numbers in the title sit on the yellow highlighter.
- States are small stamps with a word.

**Phone.** The loudest first screen; the claim cannot be missed.
**Desktop.** Reads as a poster. **Tradeoff.** Density is the lowest of the
ten, and agents can overdo it. The three-shadow cap needs a lint rule: a
console with four open rows breaks it today.

**Best for.** Announcements, friend-facing pages, a year-in-review.
**Weakest at.** Dense records and long reading.

**Take from it.** Overprint where series overlap. The highlighter on key
numbers.

## 10 Plate: the colour plate

**Thesis.** Colour is structure. A page takes one Wada colourway and builds
with flat planes of it: the claim on the hot plane, the lead number on the
cool plane. Planes and space separate content; there are no rules.

**Lineage.** Sanzo Wada, *A Dictionary of Color Combinations*. Botanical
plates. Penguin's colour-coded covers.

**Type.** Fraunces for titles and large numerals. Karla for text.

<!-- tokens:plate:begin -->
| Role | Light | Dark | Job |
| --- | --- | --- | --- |
| Ground | `#fbfbfa` | `#101012` | The page |
| Surface | `#ffffff` | `#17171a` | Panels and controls |
| Band | `#f2f2ef` | `#1d1d21` | Header strips, wells, zebra bars |
| Ink | `#16161a` 17.4:1 | `#ededf0` 16.3:1 | Text and the interface |
| Secondary ink | `#63636b` 5.7:1 | `#a3a3ab` 7.6:1 | Labels and notes |
| Line | `#86868c` 3.5:1 | `#7c7c84` 4.6:1 | Control edges, context series |
| Hairline | `#e4e4e0` | `#2a2a2f` | Separators, gridlines |
| Select | `#16161a` 17.4:1 | `#ededf0` 16.3:1 | The current tab, row or step |
| Focus | `#16161a` 17.4:1 | `#ededf0` 16.3:1 | The focus ring |
| Inverse plane | `#16161a` | `#ededf0` | Bands, readout glass |
| Text on inverse | `#fbfbfa` 17.4:1 | `#101012` 16.3:1 | Text on that plane |

| Colourway | Focal | Comparison | Third |
| --- | --- | --- | --- |
| Jasper | `#f85d2e` 3.1:1 / `#f99073` 8.4:1 | `#3767cb` 5.1:1 / `#5a89e6` 5.6:1 | `#2f938a` 3.6:1 / `#39b7ac` 7.7:1 |
| Peach | `#f85c31` 3.1:1 / `#f99175` 8.4:1 | `#2c82e1` 3.8:1 / `#62a4f4` 7.4:1 | `#9148ac` 5.4:1 / `#af6cc9` 5.3:1 |
| Russet | `#f75c43` 3.1:1 / `#f98f7c` 8.4:1 | `#7355c3` 5.3:1 / `#9078de` 5.4:1 | `#2d938d` 3.6:1 / `#3ab7af` 7.8:1 |
| Eosine | `#f7577d` 3.1:1 / `#f98b9e` 8.3:1 | `#3269cd` 5.0:1 / `#568ae6` 5.6:1 | `#b759b3` 4.0:1 / `#d47dcf` 6.9:1 |

Each colourway cell is light / dark. All four are the listed values. A ratio is the contrast against the ground, or against the inverse plane for its text.
<!-- tokens:plate:end -->

**Surface, border, motion.**
- No hairlines and no borders. Planes have 14 px corners; the hero plane
  is full-bleed. A 3 px ink bar marks the current tab, the secondary buttons
  and the fields.
- Sections alternate the ground and an 8% wash of the third hue.
- Each page keeps one colourway. The showcase uses all four listed ones.

**Data and diagrams.**
- A chip key under the hero names each colour and its meaning on the page.
  Every chart follows that key.
- Flat fills, wide bars, direct labels.
- Flow nodes are chips. The changed node is the focal plane.

**Phone.** A plane gives the claim a strong first screen. **Desktop.**
The warmest page of the ten. **Tradeoff.** Text on a plane needs care:
each plane has its own text colour at 4.5:1 or more. It also reverses the
rule that colour appears only in data. A plane borrows a data hue for
structure: the lead number is this week's value, and it sits on the hue that
the key gives to last week.

**Best for.** Friend-facing apps, explainers, project home pages.
**Weakest at.** Dense tables with no rules.

**Take from it.** The chip key that defines each colour once per page.

## Recommendation

Before the choice, the creative lead recommended **04 Manual** as the house
grammar. Joe chose 05 Survey ([The choice](#the-choice)).

1. **An agent cannot easily get it wrong.** The grammar is bands, spec rows,
   numbered sections and keyed figures. An agent that fills rows cannot build
   a stack of cards.
2. **It joins two families.** The audit found three visual families. The
   landing page, the runbooks, the join page and Grimoire already use a
   square-cornered technical-drawing look, and the blog's Haynes figures
   stop being an exception (decision D13 in the
   [plan](03-unified-architecture-plan.md)).
3. **It asks for the least change of the directions with character.**
   Schibsted Grotesk ships today, Peach is a listed colourway and the
   interface stays ink.
4. **It serves the depth reader best, and it stays dense on a phone.**

Its weak point is the first screen. The title stays at document scale, so a
report opens quietly. Two devices from other directions can repair that
inside the grammar. The target bug from Flight Deck gives the lead number a
comparison. The strip map from Unigrid shows progress at arm's length.

| Rank | Direction | Reason |
| --- | --- | --- |
| 1 | 04 Manual | The four reasons above |
| 2 | 02 Unigrid | The strongest first screen, with the same agent-proof score. It needs a new font, three new hues and inverse bands |
| 3 | 01 Ink | The control: almost no rule change, and no reader can tell who made the page |

The other seven stay useful as sources of one device each. Every brief ends
with a "Take from it" line.

The architecture can hold a second register later. Plate fits pages for
friends, and Flight Deck fits a console. This plan asks for one grammar
first.
