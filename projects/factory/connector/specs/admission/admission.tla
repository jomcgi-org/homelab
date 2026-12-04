------------------------------ MODULE admission ------------------------------
(* Dependency admission with Start on merge (HOME-1741,
   dispatch/admission.go and dispatch/admission_activation.go).

   A run waits while its issue has an open blocker. A blocker whose delivery
   PR merged with an activation step pending stays In Progress, blocked by
   its Activate follow-up. Before HOME-1741 the dependent waited for that
   follow-up too, and coders cannot verify most activations: on 2026-12-04
   eight chains waited this way. Joe chose "Start on merge": such a blocker
   satisfies admission. The blocker itself does not change.

   One blocker state is a tuple of the PR, the issue column, the Activate
   follow-up and the human label:

       pr open ──Merge, no step──▶ pr merged, completed
       pr open ──Merge, step────▶ pr merged, started, follow-up open
                                     │ Activate        │ OpenPR (bounded)
                                     ▼                 ▼
                                  completed         pr open again
       any open state ──Cancel──▶ canceled
       any state ──Label──▶ human label flips (bounded)

   Pass is one admission poll of the dependent. Its reads are atomic, as
   admit reads every direct blocker again before release (assumption A1).
   Merge files the follow-up in the same step as the merge; the connector
   files it from an outbox item later, and until then the blocker has no
   open follow-up and holds the run (assumption A2).

   The model ends when the run starts: later blocker changes no longer
   affect admission.

   Liveness is bounded progress, as in session_merge.tla, so that
   everystate can check it: each Pass after which the dependent is still
   held while it is owed adds one to stall, and StartResolves bounds it.
   The dependent is owed when every blocker's PR merged, and no blocker is
   canceled or carries a human label. Weak fairness of Pass is the number of
   passes: the connector polls every held run each tick. *)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
    Blockers,    \* the dependent's direct blockers
    StallBound,  \* passes an owed dependent may stay held
    Bug          \* "none" or one value of Bugs

Bugs == {"wait_activation", "ignore_open_pr", "ignore_human"}

ASSUME StallBound \in Nat /\ Bug \in Bugs \cup {"none"}

VARIABLES
    pr,      \* per blocker: its delivery PR, "open" or "merged"
    act,     \* per blocker: its merge leaves an activation step
    col,     \* per blocker: "started", "completed" or "canceled"
    follow,  \* per blocker: Activate follow-up, "none", "open" or "completed"
    human,   \* per blocker: a human or needs-human label
    flips,   \* per blocker: label changes and reopened PRs (bounds the space)
    dep,     \* the dependent run: "held" or "started"
    unsafe,  \* history: the run started while a blocker still blocked it
    early,   \* history: the run started while a follow-up was open
    stall    \* passes the dependent stayed owed and held (capped)

vars == <<pr, act, col, follow, human, flips, dep, unsafe, early, stall>>

Init ==
    /\ pr = [b \in Blockers |-> "open"]
    /\ act \in [Blockers -> BOOLEAN]
    /\ col = [b \in Blockers |-> "started"]
    /\ follow = [b \in Blockers |-> "none"]
    /\ human \in [Blockers -> BOOLEAN]
    /\ flips = [b \in Blockers |-> 0]
    /\ dep = "held"
    /\ unsafe = FALSE
    /\ early = FALSE
    /\ stall = 0

\* What the connector reads as satisfied. Done always counts. Start on
\* merge adds a started blocker whose PR merged, whose only open work is
\* its follow-up, and which carries no human label.
MergedAwaitingActivation(b) ==
    /\ Bug # "wait_activation"
    /\ col[b] = "started"
    /\ follow[b] = "open"
    /\ (pr[b] = "merged" \/ Bug = "ignore_open_pr")
    /\ (~human[b] \/ Bug = "ignore_human")

Satisfied(b) == col[b] = "completed" \/ MergedAwaitingActivation(b)

\* What must hold the run: an open PR, a canceled blocker, or a person's
\* label on a blocker that is not Done.
Blocks(b) ==
    \/ pr[b] = "open"
    \/ col[b] = "canceled"
    \/ (human[b] /\ col[b] # "completed")

Owed ==
    /\ dep = "held"
    /\ \A b \in Blockers : pr[b] = "merged" /\ col[b] # "canceled" /\ ~human[b]

Merge(b) ==
    /\ dep = "held"
    /\ pr[b] = "open"
    /\ col[b] = "started"
    /\ pr' = [pr EXCEPT ![b] = "merged"]
    /\ IF act[b] \/ follow[b] = "open"
         THEN /\ follow' = [follow EXCEPT ![b] = "open"]
              /\ UNCHANGED col
         ELSE /\ col' = [col EXCEPT ![b] = "completed"]
              /\ UNCHANGED follow
    /\ UNCHANGED <<act, human, flips, dep, unsafe, early, stall>>

\* A person or agent completes the step; the connector completes the parent.
Activate(b) ==
    /\ dep = "held"
    /\ follow[b] = "open"
    /\ col[b] = "started"
    /\ pr[b] = "merged"
    /\ follow' = [follow EXCEPT ![b] = "completed"]
    /\ col' = [col EXCEPT ![b] = "completed"]
    /\ UNCHANGED <<pr, act, human, flips, dep, unsafe, early, stall>>

\* Someone opens another PR for a blocker that waits for its activation.
OpenPR(b) ==
    /\ dep = "held"
    /\ pr[b] = "merged"
    /\ col[b] = "started"
    /\ flips[b] < 1
    /\ pr' = [pr EXCEPT ![b] = "open"]
    /\ flips' = [flips EXCEPT ![b] = @ + 1]
    /\ UNCHANGED <<act, col, follow, human, dep, unsafe, early, stall>>

Cancel(b) ==
    /\ dep = "held"
    /\ col[b] = "started"
    /\ col' = [col EXCEPT ![b] = "canceled"]
    /\ UNCHANGED <<pr, act, follow, human, flips, dep, unsafe, early, stall>>

Label(b) ==
    /\ dep = "held"
    /\ flips[b] < 1
    /\ human' = [human EXCEPT ![b] = ~@]
    /\ flips' = [flips EXCEPT ![b] = @ + 1]
    /\ UNCHANGED <<pr, act, col, follow, dep, unsafe, early, stall>>

\* One admission poll of the held dependent.
Pass ==
    /\ dep = "held"
    /\ IF \A b \in Blockers : Satisfied(b)
         THEN /\ dep' = "started"
              /\ unsafe' = (\E b \in Blockers : Blocks(b))
              /\ early' = (\E b \in Blockers : follow[b] = "open")
              /\ stall' = 0
         ELSE /\ stall' = IF Owed THEN IF stall > StallBound THEN stall ELSE stall + 1 ELSE 0
              /\ UNCHANGED <<dep, unsafe, early>>
    /\ UNCHANGED <<pr, act, col, follow, human, flips>>

Next ==
    \/ Pass
    \/ \E b \in Blockers : Merge(b) \/ Activate(b) \/ OpenPR(b) \/ Cancel(b) \/ Label(b)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ pr \in [Blockers -> {"open", "merged"}]
    /\ act \in [Blockers -> BOOLEAN]
    /\ col \in [Blockers -> {"started", "completed", "canceled"}]
    /\ follow \in [Blockers -> {"none", "open", "completed"}]
    /\ human \in [Blockers -> BOOLEAN]
    /\ flips \in [Blockers -> 0..1]
    /\ dep \in {"held", "started"}
    /\ unsafe \in BOOLEAN
    /\ early \in BOOLEAN
    /\ stall \in 0..(StallBound + 1)

\* Safety: the run never starts while a blocker's PR is open, or a blocker
\* is canceled or human-owned and not Done.
NoUnsafeStart == ~unsafe

\* The blocker does not change: the follow-up stays until activation, and
\* a blocker completes only after its follow-up does.
BlockerUnchanged == \A b \in Blockers : col[b] = "completed" /\ act[b] => follow[b] = "completed"

\* Bounded liveness: an owed dependent starts within StallBound passes.
StartResolves == stall <= StallBound

\* Non-vacuity: TLC must reach a run that started before an activation.
NoEarlyStart == ~early

Symmetry == Permutations(Blockers)
=============================================================================
