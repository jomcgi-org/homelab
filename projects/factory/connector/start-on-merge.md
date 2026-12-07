# Start on merge

A blocker satisfies admission when it is Done, or when
its delivery merged and its only open work is the connector's Activate
follow-up ([model](specs/admission/README.md), HOME-1741). The blocker does
not change: it stays In Progress, and its activation still happens.

```
blocker Done ─────────────────────────────────────────────▶ satisfied
blocker started + only an Activate follow-up open ─┬─ no open PR names it,
  (follow-up recorded for its merged work item       no human/needs-human ─▶ satisfied
   or merged session PR)                           └─ otherwise ───────────▶ holds
blocker canceled, unmerged, or other open blockers ───────────────────────▶ holds
```

Each release logs `admission started a run before its blocker's activation`,
counts `factory_connector_admission_activation_releases_total{blocker,activation}`
and comments once on the dependent's issue.

**Why.** Coders cannot verify most activations, so dependents waited on
work that only a person or a cluster-capable agent finishes. On 2026-12-04
eight chains waited this way, and Joe chose "Start on merge"
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1741#comment-26436)).
When a dependent needs the blocker's activated live state, for example a
Done-when check of live behaviour that the blocker turns on, the
dependent's own review and its own activation step cover that check.
Admission does not.
