--------------------------- MODULE review_round ---------------------------
EXTENDS Naturals
CONSTANTS OutageTurns, RetryLimit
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

\* retryIdleRound's durable keys bound retries on the same head.
Retry == /\ state = "parked" /\ retries < RetryLimit /\ ~hold
         /\ retries' = retries + 1 /\ state' = "running"
         /\ UNCHANGED <<head, acted, remaining, hold, rounds>>

Next == Round \/ NoEffect \/ Push \/ Retry
Spec == Init /\ [][Next]_vars
ParkedPR == (state = "parked" /\ GuardUp /\ ~hold) => ENABLED (Round \/ Retry)
NoRetryPush == ~(retries = 2 /\ head = 1)
=============================================================================
