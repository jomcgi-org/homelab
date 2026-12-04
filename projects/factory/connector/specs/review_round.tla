--------------------------- MODULE review_round ---------------------------
EXTENDS Naturals
CONSTANTS OutageTurns, IdleRetry
VARIABLES head, acted, state, retried, remaining, hold, rounds
vars == <<head, acted, state, retried, remaining, hold, rounds>>

\* One blocking review on head 0, with budget for another round.
\* Head 1 ends this episode. No independent feedback arrives.
Init == /\ head = 0 /\ acted = {} /\ state = "waiting"
        /\ retried = FALSE /\ remaining = OutageTurns
        /\ hold \in BOOLEAN /\ rounds = 0

\* applyReviewEvents consults ActedOn before spending a round.
Round == /\ state \in {"waiting", "parked"} /\ ~hold
         /\ head \notin acted /\ rounds < 2
         /\ acted' = acted \cup {head} /\ rounds' = rounds + 1
         /\ state' = "running" /\ UNCHANGED <<head, retried, remaining, hold>>

\* Each refused push consumes one turn of the configured outage.
NoEffect == /\ state = "running" /\ remaining > 0
            /\ remaining' = remaining - 1 /\ state' = "parked"
            /\ UNCHANGED <<head, acted, retried, hold, rounds>>

GuardUp == remaining = 0
Push == /\ state = "running" /\ GuardUp
        /\ head' = 1 /\ state' = "advanced"
        /\ UNCHANGED <<acted, retried, remaining, hold, rounds>>

\* retryIdleRound's durable once-per-head key survives an idle retry.
Retry == /\ state = "parked" /\ IdleRetry /\ ~retried /\ ~hold
         /\ retried' = TRUE /\ state' = "running"
         /\ UNCHANGED <<head, acted, remaining, hold, rounds>>

Next == Round \/ NoEffect \/ Push \/ Retry
Spec == Init /\ [][Next]_vars
ParkedPR == (state = "parked" /\ GuardUp /\ ~hold) => ENABLED (Round \/ Retry)
NoRetryPush == ~(retried /\ head = 1)
=============================================================================
