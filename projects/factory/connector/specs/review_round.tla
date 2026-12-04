--------------------------- MODULE review_round ---------------------------
EXTENDS Naturals
CONSTANTS OutageTurns, RetryLimit, CapEnabled
VARIABLES head, acted, state, retries, remaining, hold, rounds
vars == <<head, acted, state, retries, remaining, hold, rounds>>

\* One blocking review on head 0, with budget for another round.
\* Head 1 ends this episode. No independent feedback arrives.
Init == /\ head = 0 /\ acted = {} /\ state = "waiting"
        /\ retries = 0 /\ remaining = OutageTurns
        /\ hold \in BOOLEAN /\ rounds = 0

\* applyReviewEvents consults ActedOn before spending a round.
Round == /\ state \in {"waiting", "parked"} /\ ~hold
         /\ head \notin acted /\ rounds < 2
         /\ acted' = acted \cup {head} /\ rounds' = rounds + 1
         /\ state' = "running" /\ UNCHANGED <<head, retries, remaining, hold>>

\* Each refused push consumes one turn of the configured outage.
NoEffect == /\ state = "running" /\ remaining > 0
            /\ remaining' = remaining - 1 /\ state' = "parked"
            /\ UNCHANGED <<head, acted, retries, hold, rounds>>

GuardUp == remaining = 0
Push == /\ state = "running" /\ GuardUp
        /\ head' = 1 /\ state' = "advanced"
        /\ UNCHANGED <<acted, retries, remaining, hold, rounds>>

\* A counted retry uses the remaining review round.
Retry == /\ state = "parked" /\ retries < RetryLimit /\ ~hold
         /\ retries' = retries + 1 /\ state' = "running"
         /\ rounds' = rounds + 1 /\ UNCHANGED <<head, acted, remaining, hold>>

Cap == /\ state = "parked" /\ retries = 1 /\ ~hold /\ CapEnabled
       /\ state' = "capped" /\ UNCHANGED <<head, acted, retries, remaining, hold, rounds>>

Next == Round \/ NoEffect \/ Push \/ Retry \/ Cap
Spec == Init /\ [][Next]_vars
ParkedPR == (state = "parked" /\ GuardUp /\ ~hold) => ENABLED (Round \/ Retry \/ Cap)
NoRetryPush == ~(retries = 1 /\ head = 1)
=============================================================================
