--------------------------- MODULE review_round ---------------------------
EXTENDS Naturals
CONSTANTS OutageTurns, RetryLimit, CapEnabled
VARIABLES head, acted, state, retries, remaining, hold, rounds
vars == <<head, acted, state, retries, remaining, hold, rounds>>

\* One required CI failure on head 0, with budget for another round.
\* A successful push may preserve or change the tree.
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
        /\ head' = 1 /\ state' \in {"same_tree", "tip_scan", "changed_tree"}
        /\ UNCHANGED <<acted, retries, remaining, hold, rounds>>

\* A counted retry uses the remaining review round.
Retry == /\ state = "parked" /\ retries < RetryLimit /\ ~hold
         /\ retries' = retries + 1 /\ state' = "running"
         /\ rounds' = rounds + 1 /\ UNCHANGED <<head, acted, remaining, hold>>

Cap == /\ state = "parked" /\ retries = 1 /\ ~hold /\ CapEnabled
       /\ state' = "capped" /\ UNCHANGED <<head, acted, retries, remaining, hold, rounds>>

\* On head 1 the same required check fails again. Its previous round
\* consumed the CI retry on head 0's tree.
ClassifyCI == /\ state \in {"same_tree", "changed_tree", "commit_failure"} /\ ~hold
              /\ IF state = "same_tree"
                    THEN /\ state' = "no_progress" /\ UNCHANGED rounds
                    ELSE /\ rounds < 2 /\ state' = "ci_round" /\ rounds' = rounds + 1
              /\ UNCHANGED <<head, acted, retries, remaining, hold>>

\* A pending same-tree scan may fail to read (stutter), find an ordinary
\* failure, or find a message failure on a verified PR commit.
ReadTipScan == /\ state = "tip_scan" /\ ~hold
               /\ state' \in {"tip_scan", "same_tree", "commit_failure"}
               /\ UNCHANGED <<head, acted, retries, remaining, hold, rounds>>

IndependentReview == /\ state = "no_progress" /\ ~hold /\ rounds < 2
                     /\ state' = "review_round" /\ rounds' = rounds + 1
                     /\ UNCHANGED <<head, acted, retries, remaining, hold>>

Next == Round \/ NoEffect \/ Push \/ Retry \/ Cap \/ ReadTipScan \/ ClassifyCI \/ IndependentReview
TreeBudget == /\ (state = "no_progress" => rounds = 1 + retries /\ (rounds < 2 => ENABLED IndependentReview))
              /\ (state \in {"ci_round", "review_round"} => rounds = 2)
Spec == Init /\ [][Next]_vars
ParkedPR == (state = "parked" /\ ~hold) => ENABLED (Round \/ Retry \/ Cap)
NoRetryPush == ~(retries = 1 /\ head = 1)
=============================================================================
