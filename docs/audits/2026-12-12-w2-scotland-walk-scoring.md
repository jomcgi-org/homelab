# How Scotland ranks a hill walk

A walk can rank first with a forecast at its start and no observations along its route. The distinction matters most for winter walks. This review follows a walk from the Hikes writer to the result a planning client receives. Chart settings below describe installation defaults. Live feed coverage was not measured.

```mermaid
flowchart LR
    H[Hikes writer] --> W[Walk snapshot]
    H --> T[Timetable summary]
    H --> R[Roadworks snapshot]
    H --> G[SEPA gauge archive]
    W --> P[Plan candidates]
    T --> P
    P --> O[Walk options]
    R --> O
    S[Season and start coordinates] --> O
    O --> M[MCP plan result]
```

The Hikes image runs the connector's `hikes-writer` binary. The chart configures monthly catalogue collection and a refresh on alternate hours. Transport and SEPA each have a separate enable setting, both false by default. Roadworks collection defaults to two runs per day. [BUILD L3–6](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/hikes/BUILD#L3-L6) [values.yaml L19–26](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/hikes/chart/values.yaml#L19-L26) [values.yaml L39–54](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/hikes/chart/values.yaml#L39-L54) [values.yaml L76–78](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/hikes/chart/values.yaml#L76-L78)

## High priority: distinguish winter guidance from forecast coverage

`winterNote` checks December through April and tests the walk start against six rectangles. The first match supplies an area name and a SAIS link. A route can enter an area after leaving a start outside the rectangle. The note carries no bulletin time, danger rating, elevation band or aspect. `walkOptionForDay` assesses weather and warnings before adding the note. Optional UKV evidence covers the checked walk's returned slot. Plan and alternatives still use walk-start weather. [trip.go L118–144](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/trip.go#L118-L144) [trip.go L297–309](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/trip.go#L297-L309) [check.go L482–484](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/check.go#L482-L484)

Label this as a seasonal area link wherever a client presents the verdict. This retains direct access to SAIS without making a claim about current slope conditions. Ingesting bulletins would require validity intervals and a way to match terrain along the route. First replay one walk inside a box in January and June, then move its start outside. Hold hourly weather fixed. Check that only the January match carries the link and that the weather verdict stays constant.

## High priority: explain which hours support the rank

`Limits` defaults to at most 2 mm rain per hour and 80 km/h wind. Relaxing either maximum requires a snapshot that includes failed hours. Otherwise the service cannot recover hours the writer omitted. `Walk.outcome` distinguishes incomplete coverage from a decided day with too few good hours. A dark shoulder, an intervening bad hour or start wind above 50 km/h can make a feasible walk marginal. [walks.go L616–652](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/walks/walks.go#L616-L652) [trip.go L367–379](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/trip.go#L367-L379) [verdict.go L14–17](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/walks/verdict.go#L14-L17) [verdict.go L49–83](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/walks/verdict.go#L49-L83)

`planWalks` filters by route attributes and distance, applies the warning screen, and retains go and marginal walks. `walkCandidate.better` compares verdict, good hours, distance and ID in order. Within the same verdict and good-hour count, `diverseWalks` can spend 10 km on variety in length, ascent or location. The third choice can use the full radius for a substantial climb. [plan.go L225–310](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/plan.go#L225-L310) [plan.go L350–405](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/plan.go#L350-L405)

Expose the good-hour count and the reason for a variety selection together in the shortlist. This costs response space but explains why a farther walk appears before a nearer peer. Replay four equal-verdict walks with one distant climb. Verify that the climb can take third place on equal hours and loses priority when its good-hour count drops.

## High priority: qualify car-free results at the stop

`transportSummary` applies weekly calendars and date exceptions across seven dates. It retains the earliest permitted arrival and latest permitted departure at the stop. Those extrema can come from different services. `Covers` checks schema, generation time and service date. With missing coverage, `planWalks` returns an unknown-timetable explanation. [transport.go L92–125](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/cmd/hikes-writer/transport.go#L92-L125) [transport.go L195–221](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/cmd/hikes-writer/transport.go#L195-L221) [access.go L24–32](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/walks/access.go#L24-L32) [plan.go L256–290](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/plan.go#L256-L290)

`accessFor` requires arrival before noon and departure from 18:00 local time. It budgets both transfers at 4 km/h and subtracts walk duration before the return. If the best spell misses the bus, `reachableSpell` tries the other spells within the available interval. This establishes a stop-level time window. It cannot establish a return journey to a caller's origin. [plan.go L592–642](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/plan.go#L592-L642)

Show the stop, times and transfer assumption beside the start window. Origin-specific routing would require trip connectivity and more timetable data. Check a fixture with a morning arrival from one town and an evening departure to another. The result should describe scheduled access at the stop without promising a round trip.

## Medium priority: preserve the distinction between gauge stage and crossing conditions

`levels` verifies the station and series against one of two configured gauges. It retains quarter-hour observations with stage in metres and a quality code. It skips null stages and rejects conflicting readings at the same time. `archiveLevels` skips existing partitions and writes nonempty observations to Parquet by UTC day and station. A partially populated partition can therefore persist across retries. [sepa.go L21–76](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/cmd/hikes-writer/sepa.go#L21-L76) [sepa.go L122–141](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/cmd/hikes-writer/sepa.go#L122-L141)

Before exposing stage in a walk result, define a crossing-to-station mapping and report observation time, quality and gaps. This requires maintained route evidence and leaves unmapped crossings unknown. Distance alone cannot establish that a gauge measures the water at a crossing. Replay a partly populated station day twice. Verify the archive contents, then check that an unmapped crossing receives no inferred condition.

## Medium priority: keep roadworks advisory and make expiry visible

`Snapshot.Match` matches a London calendar date and a 5 km circle around the start. It returns up to three activities and signals truncation. `Fresh` tests the source modification time against a 36-hour limit and rejects future timestamps. Refreshing the collection timestamp cannot extend an old export. `Plan` attaches matched works after selecting walks. A nearby closure can affect another road, while a distant closure can block the actual approach. [roadworks.go L16–21](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/roadworks/roadworks.go#L16-L21) [roadworks.go L94–138](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/roadworks/roadworks.go#L94-L138) [roadworks.go L9–32](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/roadworks.go#L9-L32) [plan.go L520–540](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/connector/plan.go#L520-L540)

Display the export time and any stale-source note beside the approach information. Computing a closure penalty would require the actual approach route. Replay four nearby activities, then advance the clock to source expiry. Check the three-entry cap, truncation flag and disappearance of expired activities. The weather ordering should stay identical.

## Low priority: shorten the path from discovery to a named check

The MCP `plan` description asks for a location and returns daily options. `check` accepts the selected walk ID and exposes hourly evidence, alternative dates and ambiguous name matches. `toolsCall` returns both JSON text and structured content on success. It distinguishes a parameter error from a temporarily unavailable forecast. `strictDecode` rejects unknown fields. [tools.go L69–81](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/mcp/tools.go#L69-L81) [tools.go L109–118](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/mcp/tools.go#L109-L118) [mcp.go L444–508](https://github.com/jomcgi-org/homelab/blob/f256ea3f427f51566b48fadf3bb52fa9ebc75d5d/projects/scotland-connector/internal/mcp/mcp.go#L444-L508)

Add a short plan-to-check example using the returned ID and the same weather limits. An example adds discovery text but reduces repeated name matching and makes the second assessment reproducible. Replay the two calls with an ambiguous walk name in the catalogue. Verify that the ID selects the original walk and that a misspelled limit returns a corrective error.
