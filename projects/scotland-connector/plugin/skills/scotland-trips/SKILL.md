---
name: scotland-trips
description: Plan or check walks and stargazing in Scotland with the scotland MCP tools. Use when someone asks where to walk, whether a named walk or night is on, which day suits a hill, or where to see the stars anywhere in Scotland.
---

# Scottish walks and stargazing

Tools: `plan`, `check`, `light`, `outlook`, `aurora`.

Use `aurora` only when the server lists it. `check` answers each item with a verdict (`go`,
`marginal`, `no` or `unknown`) and a one-line `why` in UK local time; `plan`
lists only `go` and `marginal` options, and a day's `walk_note` or
`stargazing_note` says why it has none. Report the plan's `data.hourly_until` once.
Individual locations can have shorter coverage. Lead with the verdict and the why;
they are written to be repeated. `light` has no verdict: it gives sunrise,
sunset, twilight, golden and blue light, the moon and Milky Way windows for
photographers and stargazers. Pass `kinds` as an array for specific windows
(e.g. `["golden", "blue"]`), or omit it for all seven kinds. Set `compact` to true for shorter replies. Otherwise use the RFC3339 boundaries and nested cloud verdict. In compact replies, add `from_s`
and `until_s` as elapsed seconds to local midnight in Europe/London.
Report the day’s `cloud_why` once. Partial and absent coverage mean unknown
conditions for that window.

## plan or check

- **`plan`** for open questions: "where should I walk this weekend near
  Aviemore", "what can I do each day on Skye", "best night for stars near
  Inverness this week". It needs `lat` and `lon` for the place the person
  means, in decimal degrees; work them out yourself from the place name.
- **`check`** when the person already has a plan: "is Ben Nevis on for
  Saturday", "if not Saturday, when", "a walk in Glencoe then stars on
  Rannoch Moor on Friday". Name walks with `walk_name` (words from the
  Walkhighlands name) or a `walk_id` from an earlier plan. Several items can
  go in one call. When `match_note` is set, a word was corrected or several
  walks match: say which walk was checked and offer the `also_matched`
  alternatives.

When the person chooses a walk from a plan, `check` its `walk_id` with the same
weather limits. The answer adds the hours of the slot, the other good days and,
for a walk that is not a `go`, better ones near it. `check` does not know the
buses: for a car-free plan, keep the start times that the plan gave.

Dates are UK calendar dates (`YYYY-MM-DD`). A stargazing date is the evening
the night starts. A plan covers today and the next two days unless you pass
`from` and `to`: up to 7 days, starting up to 13 days ahead. For "this
weekend", pass that Saturday and Sunday.

## Match the weather to the person

By default a good walking hour has at most 2 mm of rain and wind at most
80 km/h, so a `go` can include drizzle. Translate what the person says into
limits on both tools:

| They say                     | Pass                      |
| ---------------------------- | ------------------------- |
| "no rain at all", "dry"      | `max_rain_mm_h: 0`        |
| "a bit of drizzle is fine"   | nothing (the default)     |
| "I don't mind getting wet"   | `max_rain_mm_h: 4`        |
| "not too windy"              | `max_wind_kmh: 40`        |
| "not cold", "above freezing" | `min_temp_c: 0` or higher |

Size and effort go on `plan` as `max_duration_h`, `min_duration_h`,
`max_length_km`, `min_length_km` and `max_ascent_m`.

For a person without a car, pass `car_free: true` to `plan`. The point is then the
place where they set out, and a wider `radius_km`, such as 60, finds more walks.
`access` gives the first direct bus there and the last one back: where and when to
get on (`from`, `leave`), and the stops and times at the walk. A walk without
`access` starts within 2 km of the point, so they can go there on foot. When
`access.from_point_km` is above 2, say how far away the first stop is. The times are
from the timetable, not live, and trains or a change of bus are not in it, so tell
the person to check both journeys.

For "which Munros are on", pass `hill_class` (`Munro`, `Munro Top`, `Corbett`,
`Graham` or `Donald`) or `hill_name` to `plan`, with `limit: 5`. More walks can fit
than the list shows, so do not call it complete. When `meta.notes` says that
matches are inferred, say that the list can also miss a walk.

## Read the answer honestly

- **`unknown`** means the hourly forecast, about two and a half days ahead,
  does not reach that day yet. Say so and offer to check again nearer the
  time; for nights, quote the clear-sky odds it gives.
- **`marginal`** names its catch in the `why` (a wet hour mid-walk, wind,
  needing to start or finish in the dark). Pass the catch on; in winter a
  long hill day is often marginal only because it needs a head torch.
- **`clear_sky_odds`** is a site's historical share of clear dark hours in
  that calendar month. Quote it as climatology; the verdict covers tonight.
- Walk weather is forecast at the walk's start; the summit is usually colder
  and windier. For hill days, suggest the Mountain Weather Information
  Service as well.
- Pass on the notes of an option. `winter_note` links the avalanche forecast for
  the area of the start, and no verdict includes avalanche danger. `road_note`
  lists planned roadworks near the start. `camping` gives the rules for a tent.
- Link each walk's `url` for the route; the connector does not carry route
  descriptions.
- Credit the sources listed in the answer's `meta` when you summarise it.

## Stargazing outlook

Use `outlook` (GET `/v1/outlook`) for seasonal planning. Compare historical CERRA totals for calendar months in an inclusive Europe/London date range of up to one year (default one year from today). Rate ranks clear-dark share among months with at least 300 dark hours. Absolute ranks total clear-dark hours. Missing climatology and weather are unknown. For spans up to seven days, local astronomy gives daily UTC intervals with sun below -12 degrees and moon below -0.833 degrees.
