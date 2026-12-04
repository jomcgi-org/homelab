# Hikes planner controls

Inspected the production build at `5bc483516e42` in Chromium 142. The local
snapshot used the 1,619 routes with positive durations from the
[archived WalkHighlands catalogue](https://github.com/jomcgi-org/homelab/blob/165001ff1ca80bc30b17e62be70f94d83387fbc3/projects/hikes/scrape_walkhighlands/walks.db).
The snapshot publisher rendered eight route summaries. Weather timestamps
were unavailable in the archive, and map tiles were unavailable offline.

| Viewport  | Scheme | Planner import blocked               | Planner loaded, disclosure reopened |
| --------- | ------ | ------------------------------------ | ----------------------------------- |
| 390×844   | Light  | [Retry](390lightfailure.png)         | [Walks](390lightloaded.png)         |
| 390×844   | Dark   | [Retry](390darkfailure.png)          | [Walks](390darkloaded.png)          |
| 1360×900  | Light  | [Retry](1360lightfailure.png)        | [Walks](1360lightloaded.png)        |
| 1360×900  | Dark   | [Retry](1360darkfailure.png)         | [Walks](1360darkloaded.png)         |

Blocking the planner JavaScript request left the route list open. On the
phone the failure sentence wrapped and the Astryx retry button sat beside
its last words. Both fit inside the gutter. On desktop they fit on one line.
Both controls measured 44 px tall. The disclosure shared the heading's left
edge, with a visible label and chevron in both schemes. The document width
matched the viewport in all eight captures.

After allowing the request and reloading, the planner folded the summary.
Opening it again put the route links directly beneath the trigger. Keeping
those links available even when the planner fails is the most useful part
of the interaction. Repeated freshness text is the weakest part on a phone,
where it takes several lines before the first route.
