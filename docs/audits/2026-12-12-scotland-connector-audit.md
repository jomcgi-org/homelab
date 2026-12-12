# Scotland connector audit, 12 December 2026

The findings follow a plan from snapshot ingestion to HTTP revalidation. All paths below start at [projects/scotland-connector/internal on the reviewed main revision](https://github.com/jomcgi-org/homelab/tree/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal).

## High priority

### A negative transfer distance can admit a walk that misses the bus

`AccessStore.Refresh` accepts the stop map without checking distances. `accessFor` divides the distance by walking speed. A negative value moves the earliest start before arrival and extends the return deadline beyond departure. The weather spell can then fit a journey the passenger cannot make. [store/access.go L28–48](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/store/access.go#L28-L48) [connector/plan.go L592–614](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/plan.go#L592-L614)

Reject negative distances before calculating either bound. Give a stop a distance of −4000 metres, an 08:00 arrival and an 18:00 departure. Verify that `accessFor` returns no access. Keep a positive-distance case with exactly one feasible start minute. [connector/plan.go L630–642](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/plan.go#L630-L642)

## Medium priority

### An unsupported timetable version displaces a usable snapshot

Fetch errors, invalid JSON and regressive timestamps preserve the previous timetable. A newer document with an unsupported version passes the refresh checks. The store publishes it and saves its ETag. Every car-free request then fails the version check, and a subsequent 304 preserves the unusable copy. [store/access.go L28–48](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/store/access.go#L28-L48) [walks/access.go L24–32](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/walks/access.go#L24-L32) [connector/plan.go L256–259](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/plan.go#L256-L259)

Check the supported version before publishing. Load a current version 2 timetable, then return a newer version 3 document. Expect a refresh error and the original snapshot pointer. Check that the next fetch sends the version 2 ETag.

### Revalidation can retain an elapsed walking hour

At precisely 10:00, `Dataset.DayBetween` includes the 10:00 forecast. One second later it advances the cutoff to 11:00. `Service.meta` rounds both request times down to 10:00. With unchanged inputs, `Service.Plan` can therefore produce different walk options with the same ETag. [walks/walks.go L838–852](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/walks/walks.go#L838-L852) [connector/connector.go L245–252](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/connector.go#L245-L252) [connector/plan.go L537–538](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/plan.go#L537-L538) [connector/plan.go L577–581](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/plan.go#L577-L581)

Car-free plans, warning-screened plans and walks with roadworks enabled bypass conditional responses. For cacheable GETs, `Handler.respond` returns 304 when the tag matches. [httpapi/httpapi.go L340–352](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/httpapi/httpapi.go#L340-L352)

Include the effective walking cutoff in the validator for plans with walks. Freeze the snapshots and request a walk whose only viable spell starts at 10:00. Repeat one second later with the first ETag. Expect 200 and the revised options.

## Low priority

### Clock changes shift the first stargazing night

`FirstNight` selects the evening using elapsed hours. Its intended cutoff is 09:00 local time. On the spring clock change, 09:00 BST minus nine elapsed hours falls on the previous date. The default search can spend its first night on an evening that already passed. [stars/windows.go L22–28](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/stars/windows.go#L22-L28) [stars/windows.go L115–126](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/stars/windows.go#L115-L126) [stars/windows.go L135–150](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/stars/windows.go#L135-L150)

Compare the London wall clock with 09:00 and adjust the local calendar date. Test 08:59 and 09:00 on both 2026 clock-change Sundays. Expect the previous evening before the cutoff and today's evening at the cutoff.

## How the planner combines the windows

`longestRun` ranks spells by the count of good hours and keeps the earlier run on ties. `spells` allows one missing hour. A second isolated gap starts an overlapping candidate. Two consecutive missing hours split the run. [walks/walks.go L700–737](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/walks/walks.go#L700-L737)

`accessFor` requires arrival before noon and departure from 18:00 on the same local date. It rounds both transfer bounds inward. If the best spell misses those bounds, `reachableSpell` checks the overlapping hours for other spells. It retains the reachable spell with the most good hours. [connector/plan.go L275–287](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/plan.go#L275-L287) [connector/plan.go L592–628](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/connector/plan.go#L592-L628)

`Handler.respond` sends 503 for unavailable forecasts, disables caching and asks clients to retry after 30 seconds. The optional timetable store preserves its last accepted snapshot after a failed fetch. Its seven-date coverage check still limits how long callers can use it. [httpapi/httpapi.go L306–336](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/httpapi/httpapi.go#L306-L336) [store/access.go L51–58](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/store/access.go#L51-L58) [walks/access.go L24–32](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/scotland-connector/internal/walks/access.go#L24-L32)
