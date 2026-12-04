---------------------------- MODULE session_merge ----------------------------
(* Session merge healer (HOME-1572, dispatch/session_merge.go).

   A PR that a session delivers has no work item, so the connector's
   delivery path never closes its issue. On 2026-12-03 HOME-1192 stayed open
   35 h after its PR merged, and 17 admission-held runs waited for a person.
   The healer reads merged PRs that no work item owns. A `Closes KEY` line
   closes the issue: Done with no pending activation, else a blocking
   Activate follow-up, then Done once the follow-up completes. A `Refs KEY`
   line is related-only and closes nothing.

   One Pass is one connector tick: it reads the new webhook facts, scans when
   it starts, after a merged-PR fact or every Interval passes, then delivers
   each queued (PR, issue) item. Its reads and writes are atomic, as each
   outbox attempt reads the issue again before it writes (assumption A1).
   A crash can stop an attempt after it records a started move, before or
   after the move commits. The row then shows the started move ("moving").
   The next attempt writes nothing: it skips a closed issue, and an open one
   becomes "error", which the stuck alert surfaces to a person, because the
   connector cannot tell a lost move from a person's reopen. GitHub may lose or repeat a webhook; people may take, close or
   reopen an issue, and finish or cancel a follow-up at any time.

   Liveness is bounded progress, as in session_slots.tla, so that
   everystate can check it: each pass after which an owed issue is still
   open adds one to stall[i], and MergedResolves bounds it. An owed issue
   is merged, named in a Closes line, open, owned by no person, has no open
   activation step, and its row is neither settled nor surfaced. *)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
    Issues,      \* issues, each with one merged PR
    Interval,    \* passes between periodic scans
    MaxHooks,    \* webhook deliveries per merge, duplicates included
    StallBound,  \* passes an owed issue may stay open
    Bug          \* "none" or one value of Bugs

Bugs == {"no_scan", "ignore_activation", "ignore_human", "no_dedupe", "close_related",
         "joe_any_author", "joe_protected"}

ASSUME Interval \in 1..3 /\ MaxHooks \in 1..3 /\ StallBound \in Nat /\ Bug \in Bugs \cup {"none"}

VARIABLES
    ref,      \* per issue: how its PR names it, "closes" or "related"
    act,      \* per issue: the PR leaves an activation step
    merged,   \* per issue: its PR merged
    hooks,    \* per issue: webhook facts not yet read
    human,    \* per issue: a person owns it (a human label, or a person other than Joe assigned)
    joe,      \* per issue: assigned to Joe with no delegate
    byJoe,    \* per issue: Joe's GitHub account authored its PR
    st,       \* per issue: "open" or "done"
    follow,   \* per issue: Activate follow-up, "none", "open", "completed", "canceled"
    row,      \* per issue: healer row, "none", "pending", "followup", "moving", "done", "skipped", "error"
    via,      \* per issue: the scan that queued it
    started,  \* the start scan ran
    timer,    \* passes since the last scan
    reopens,  \* per issue: a person reopened it (bounds the state space)
    moves,    \* history: healer moves to Done (capped)
    bad,      \* history: the healer wrote an issue it must not change
    stall,    \* per issue: passes it stayed owed and open (capped)
    healed    \* history: a periodic scan queued an issue the healer closed

vars == <<ref, act, merged, hooks, human, joe, byJoe, st, follow, row, via, started, timer, reopens, moves, bad, stall, healed>>

Init ==
    /\ ref \in [Issues -> {"closes", "related"}]
    /\ act \in [Issues -> BOOLEAN]
    /\ merged = [i \in Issues |-> FALSE]
    /\ hooks = [i \in Issues |-> 0]
    /\ human \in [Issues -> BOOLEAN]
    /\ joe \in [Issues -> BOOLEAN]
    /\ byJoe \in [Issues -> BOOLEAN]
    /\ st = [i \in Issues |-> "open"]
    /\ follow = [i \in Issues |-> "none"]
    /\ row = [i \in Issues |-> "none"]
    /\ via = [i \in Issues |-> "none"]
    /\ started = FALSE
    /\ timer = 0
    /\ reopens = [i \in Issues |-> 0]
    /\ moves = [i \in Issues |-> 0]
    /\ bad = {}
    /\ stall = [i \in Issues |-> 0]
    /\ healed = FALSE

Settled(i) == row[i] \in {"done", "skipped", "error"}

\* A person owns the issue: a human label, another person's assignment, or
\* Joe's assignment when someone other than Joe wrote the PR. A `Closes`
\* line on Joe's own PR is his instruction, so his assignment yields to it
\* (HOME-1706).
Guarded(i) == human[i] \/ (joe[i] /\ ~byJoe[i])

\* The healer owes this issue a close now.
Owed(i) ==
    /\ merged[i] /\ ref[i] = "closes" /\ st[i] = "open" /\ ~Guarded(i)
    /\ (~act[i] \/ follow[i] = "completed")
    /\ ~Settled(i)

-----------------------------------------------------------------------------
(* GitHub and people (environment) *)

\* The PR merges. GitHub sends its webhook, or loses it (zero facts).
Merge(i) ==
    /\ ~merged[i]
    /\ merged' = [merged EXCEPT ![i] = TRUE]
    /\ \E n \in 0..1 : hooks' = [hooks EXCEPT ![i] = n]
    /\ UNCHANGED <<ref, act, human, joe, byJoe, st, follow, row, via, started, timer, reopens, moves, bad, stall, healed>>

\* GitHub repeats a delivery, or a later PR event names the merged PR.
Repeat(i) ==
    /\ merged[i] /\ hooks[i] < MaxHooks
    /\ hooks' = [hooks EXCEPT ![i] = @ + 1]
    /\ UNCHANGED <<ref, act, merged, human, joe, byJoe, st, follow, row, via, started, timer, reopens, moves, bad, stall, healed>>

\* A person takes the issue: a human label or another person's assignment,
\* or Joe assigns it to himself with no delegate.
Take(i) ==
    /\ st[i] = "open"
    /\ \/ ~human[i] /\ human' = [human EXCEPT ![i] = TRUE] /\ UNCHANGED joe
       \/ ~joe[i] /\ joe' = [joe EXCEPT ![i] = TRUE] /\ UNCHANGED human
    /\ UNCHANGED <<byJoe, ref, act, merged, hooks, st, follow, row, via, started, timer, reopens, moves, bad, stall, healed>>

\* A person closes the issue, or reopens a closed one once.
Close(i) ==
    /\ st[i] = "open"
    /\ st' = [st EXCEPT ![i] = "done"]
    /\ UNCHANGED <<ref, act, merged, hooks, human, joe, byJoe, follow, row, via, started, timer, reopens, moves, bad, stall, healed>>

Reopen(i) ==
    /\ st[i] = "done" /\ reopens[i] = 0
    /\ st' = [st EXCEPT ![i] = "open"]
    /\ reopens' = [reopens EXCEPT ![i] = 1]
    /\ UNCHANGED <<ref, act, merged, hooks, human, joe, byJoe, follow, row, via, started, timer, moves, bad, stall, healed>>

\* Another path files an Activate follow-up that blocks the issue: a factory
\* merge with a step, or an earlier PR of the same issue.
OtherFollowup(i) ==
    /\ st[i] = "open" /\ follow[i] = "none"
    /\ follow' = [follow EXCEPT ![i] = "open"]
    /\ act' = [act EXCEPT ![i] = TRUE]
    /\ UNCHANGED <<ref, merged, hooks, human, joe, byJoe, st, row, via, started, timer, reopens, moves, bad, stall, healed>>

\* Someone finishes or cancels the Activate follow-up.
FinishFollowup(i) ==
    /\ follow[i] = "open"
    /\ \E f \in {"completed", "canceled"} : follow' = [follow EXCEPT ![i] = f]
    /\ UNCHANGED <<ref, act, merged, hooks, human, joe, byJoe, st, row, via, started, timer, reopens, moves, bad, stall, healed>>

-----------------------------------------------------------------------------
(* Connector *)

\* The scan this pass runs: at start, after a merged-PR fact, or when the
\* timer is due. Broken protocol no_scan scans only at start and on facts,
\* so a lost webhook strands the issue, as before HOME-1572 a person had to
\* close it.
Via ==
    IF ~started THEN "start"
    ELSE IF \E i \in Issues : hooks[i] > 0 THEN "webhook"
    ELSE IF timer + 1 >= Interval /\ Bug # "no_scan" THEN "periodic"
    ELSE "none"

\* The scan queues each merged PR's Closes issue once per (PR, issue). Broken
\* protocol close_related also queues a Refs issue; no_dedupe queues a
\* settled pair again.
Queues(i) ==
    /\ merged[i]
    /\ ref[i] = "closes" \/ Bug = "close_related"
    /\ row[i] = "none" \/ (Bug = "no_dedupe" /\ Settled(i))

Queued == IF Via = "none" THEN {} ELSE {i \in Issues : Queues(i)}

\* Row after the scan.
R(i) == IF i \in Queued THEN "pending" ELSE row[i]

\* The delivery guards, read in the same attempt as the write. Broken
\* protocol ignore_human skips the ownership guard; joe_any_author treats
\* Joe's assignment as session work whoever wrote the PR; joe_protected
\* treats it as a person's even on Joe's own PR, as before HOME-1706;
\* ignore_activation closes over an open activation step.
Owner(i) ==
    \/ human[i]
    \/ joe[i] /\ CASE Bug = "joe_any_author" -> FALSE
                    [] Bug = "joe_protected" -> TRUE
                    [] OTHER -> ~byJoe[i]
Skip(i) == st[i] # "open" \/ (Owner(i) /\ Bug # "ignore_human")
Blocked(i) == act[i] /\ follow[i] # "completed" /\ Bug # "ignore_activation"
Delivers(i) == R(i) \in {"pending", "followup"}
Closes(i) == Delivers(i) /\ ~Skip(i) /\ ~Blocked(i)
Files(i) == Delivers(i) /\ ~Skip(i) /\ Blocked(i) /\ follow[i] = "none"

\* A write the properties forbid: to a person's issue, to Done over an
\* open activation step, to a closed issue, or a second move. A skip of an
\* open issue that no person owns is a fault too: the PR said Closes.
Faults(i) ==
    (IF Delivers(i) /\ Skip(i) /\ st[i] = "open" /\ ~Guarded(i) THEN {"wrongskip"} ELSE {})
    \cup
    (IF Closes(i) \/ Files(i)
    THEN {f \in {"human", "pending", "backwards", "twice", "related"} :
            \/ f = "human" /\ Guarded(i)
            \/ f = "pending" /\ Closes(i) /\ act[i] /\ follow[i] # "completed"
            \/ f = "backwards" /\ st[i] # "open"
            \/ f = "twice" /\ Closes(i) /\ moves[i] >= 1
            \/ f = "related" /\ Closes(i) /\ ref[i] = "related"}
    ELSE {})

\* One connector tick. crash[i] stops a close after it records the started
\* move: "before" the move commits, or "after" it.
Moved(i, crash) == Closes(i) /\ crash[i] # "before"

Pass ==
    \E crash \in [Issues -> {"none", "before", "after"}] :
        /\ st' = [i \in Issues |-> IF Moved(i, crash) THEN "done" ELSE st[i]]
        /\ moves' = [i \in Issues |-> IF Moved(i, crash) /\ moves[i] < 2 THEN moves[i] + 1 ELSE moves[i]]
        /\ follow' = [i \in Issues |-> IF Files(i) THEN "open" ELSE follow[i]]
        /\ row' = [i \in Issues |->
                     IF R(i) = "moving" THEN (IF st[i] = "open" THEN "error" ELSE "skipped")
                     ELSE IF ~Delivers(i) THEN R(i)
                     ELSE IF Skip(i) THEN "skipped"
                     ELSE IF Closes(i) THEN (IF crash[i] = "none" THEN "done" ELSE "moving")
                     ELSE IF follow[i] = "canceled" THEN "skipped"
                     ELSE "followup"]
        /\ via' = [i \in Issues |-> IF i \in Queued THEN Via ELSE via[i]]
        /\ bad' = bad \cup UNION {Faults(i) : i \in Issues}
        /\ healed' = (healed \/ \E i \in Issues : Closes(i) /\ via'[i] = "periodic")
        /\ hooks' = [i \in Issues |-> 0]
        /\ started' = TRUE
        /\ timer' = IF Via = "none" THEN (IF timer < Interval THEN timer + 1 ELSE timer) ELSE 0
        \* Owed is read after the pass, with the primed state.
        /\ stall' = [i \in Issues |->
                       IF /\ merged[i] /\ ref[i] = "closes" /\ st'[i] = "open" /\ ~Guarded(i)
                          /\ (~act[i] \/ follow'[i] = "completed")
                          /\ row'[i] \notin {"done", "skipped", "error"}
                       THEN (IF stall[i] > StallBound THEN stall[i] ELSE stall[i] + 1)
                       ELSE 0]
        /\ UNCHANGED <<ref, act, merged, human, joe, byJoe, reopens>>

Next ==
    \/ Pass
    \/ \E i \in Issues : Merge(i) \/ Repeat(i) \/ Take(i) \/ Close(i) \/ Reopen(i) \/ OtherFollowup(i) \/ FinishFollowup(i)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Properties *)

TypeOK ==
    /\ ref \in [Issues -> {"closes", "related"}]
    /\ act \in [Issues -> BOOLEAN]
    /\ merged \in [Issues -> BOOLEAN]
    /\ hooks \in [Issues -> 0..MaxHooks]
    /\ human \in [Issues -> BOOLEAN]
    /\ joe \in [Issues -> BOOLEAN]
    /\ byJoe \in [Issues -> BOOLEAN]
    /\ st \in [Issues -> {"open", "done"}]
    /\ follow \in [Issues -> {"none", "open", "completed", "canceled"}]
    /\ row \in [Issues -> {"none", "pending", "followup", "moving", "done", "skipped", "error"}]
    /\ via \in [Issues -> {"none", "start", "webhook", "periodic"}]
    /\ timer \in 0..Interval
    /\ moves \in [Issues -> 0..2]
    /\ stall \in [Issues -> 0..(StallBound + 1)]

\* Safety: the healer never closes an issue while its activation step is
\* open, never writes an issue that a person owns, never skips an open one
\* that no person owns, never moves an issue twice or
\* back, and never closes an issue that a PR names only as related.
NoDoneWhilePending == "pending" \notin bad
HumanUnchanged == "human" \notin bad
SessionWorkCloses == "wrongskip" \notin bad
MovedOnce == "twice" \notin bad /\ "backwards" \notin bad
RelatedUnchanged == "related" \notin bad

\* Bounded liveness: a merged issue with no open activation step reaches
\* Done, or is surfaced to a person, within StallBound passes, even when its
\* webhook was lost.
MergedResolves == \A i \in Issues : stall[i] <= StallBound

\* Non-vacuity witness: a periodic scan heals a merge.
NoPeriodicHeal == ~healed

Symmetry == Permutations(Issues)
=============================================================================
