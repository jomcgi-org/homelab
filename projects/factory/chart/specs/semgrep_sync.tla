---------------------------- MODULE semgrep_sync ----------------------------
(***************************************************************************)
(* The INTSEC mirror of one Semgrep secret finding and its Discord alert   *)
(* (../files/semgrep_sync.py).                                             *)
(*                                                                         *)
(* A run polls Semgrep and the board, sends the alert that it still owes,  *)
(* and then writes its change to the tracker. A new secret gets an outbox  *)
(* entry before its issue. The entry goes away only when Alertmanager held *)
(* the alert past group_wait. A listing can be short, so an issue closes   *)
(* on a missing finding only when two polls, ten minutes apart, agree.     *)
(*                                                                         *)
(* Two runs can overlap. A run can be killed at any step, the disk can be  *)
(* full, the node can lose power, Alertmanager can restart, and a POST can *)
(* commit after its run gave up on it. Nothing bounds how often. README.md *)
(* lists the assumptions.                                                  *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANT Bug

Bugs == {"none", "twins_stop_run", "error_stops_run", "outage_stops_run",
         "damage_stops_run", "record_stops_run", "one_poll_closes",
         "retry_counts", "stale_record", "no_fsync", "drop_unposted",
         "fixed_stays_silent", "send_once", "confirm_early", "alert_first"}
ASSUME Bug \in Bugs

Runs == {1, 2}
Slots == {1, 2}   \* the issues of the finding, oldest first; 2 is any twin

VARIABLES
    issue,    \* issue[s]: "none", "open" or "done"
    late,     \* a POST can still commit after its run gave up on it
    entry,    \* the outbox entry that a run reads: "none", "whole" or "torn"
    disk,     \* the outbox entry that a power loss leaves
    am,       \* the alert in Alertmanager: "none", "waiting" or "held"
    out,      \* the alert reached Discord
    record,   \* the saved record: the last poll missed the finding of an open issue
    missed,   \* ghost: the last poll missed the finding
    hasty,    \* ghost: an issue closed too early on a missing finding
    run       \* run[r]: the step of a run, and what its poll showed

vars == <<issue, late, entry, disk, am, out, record, missed, hasty, run>>

Files == {"none", "whole", "torn"}
Views == {"open", "fixed", "missing"}

\* clean: nothing else touched the board during the run, and the run's own
\* writes worked. heard: Alertmanager answered it and kept its alerts.
Idle == [at |-> "idle", view |-> "missing", plan |-> "keep", mine |-> 0,
         twin |-> FALSE, clean |-> FALSE, heard |-> FALSE]

TypeOK ==
    /\ issue \in [Slots -> {"none", "open", "done"}]
    /\ late \in BOOLEAN
    /\ entry \in Files
    /\ disk \in Files
    /\ am \in {"none", "waiting", "held"}
    /\ out \in BOOLEAN
    /\ record \in BOOLEAN
    /\ missed \in BOOLEAN
    /\ hasty \in BOOLEAN
    /\ run \in [Runs ->
         [at : {"idle", "drain", "save", "post", "alert", "patch", "twins", "done"},
          view : Views,
          plan : {"create", "owed", "reopen", "close", "wait", "keep"},
          mine : 0 .. 2, twin : BOOLEAN, clean : BOOLEAN, heard : BOOLEAN]]

Open == {s \in Slots : issue[s] = "open"}
Owned == {s \in Slots : issue[s] # "none"}
Oldest(S) == CHOOSE s \in S : \A t \in S : s <= t

\* The board after a POST. A closed twin has no further effect, so its slot
\* is free again.
Created == IF issue[1] = "none" THEN [issue EXCEPT ![1] = "open"]
           ELSE [issue EXCEPT ![2] = "open"]

Init ==
    /\ issue = [s \in Slots |-> "none"]
    /\ late = FALSE
    /\ entry = "none"
    /\ disk = "none"
    /\ am = "none"
    /\ out = FALSE
    /\ record = FALSE
    /\ missed = FALSE
    /\ hasty = FALSE
    /\ run = [r \in Runs |-> Idle]

-----------------------------------------------------------------------------
(* The steps of one run *)

\* The result of a disturbed run proves nothing about the script, so the
\* model forgets what its listing said.
Dirty(q) == IF q.at = "done" THEN Idle
            ELSE [q EXCEPT !.clean = FALSE, !.heard = FALSE, !.view = "missing"]

\* A clean run ends at "done", where the invariants look at its result.
End(q) == IF q.clean THEN [q EXCEPT !.at = "done"] ELSE Idle

\* A run saw the secret open, but its issue never came. The secret is fixed by
\* now, and its entry still owes an alert.
Owes(q) == q.plan = "owed" /\ entry # "none"
           /\ Bug \notin {"fixed_stays_silent", "drop_unposted"}

\* The step after the first drain, and the step after the run's own write.
Write(q) == CASE q.plan = "create" \/ Owes(q) ->
                     [q EXCEPT !.at = "save", !.plan = "create"]
              [] q.plan \in {"reopen", "close"} -> [q EXCEPT !.at = "patch"]
              [] q.twin -> [q EXCEPT !.at = "twins"]
              [] OTHER -> End(q)
Rest(q) == IF q.twin THEN [q EXCEPT !.at = "twins"] ELSE End(q)

\* snapshot, reconcile: a run fetches a listing, reads the board, picks the
\* open, oldest issue and saves its record, all before it writes. The listing
\* can say anything. A short one misses an open finding, and the run cannot
\* tell that from a finding that is gone.
\* soon: the polls began to miss the finding less than ten minutes ago, as
\* when a failed run starts again. full: the disk has no room for the new
\* record. The old one is gone either way.
Poll(r, view, soon, full) ==
    LET missing == view = "missing" /\ Open # {}
        agreed == \/ Bug = "one_poll_closes"
                  \/ record /\ ~full /\ (~soon \/ Bug = "retry_counts")
        stops == \/ Bug = "twins_stop_run" /\ Cardinality(Owned) > 1
                 \/ Bug = "record_stops_run" /\ full
        mine == IF Open # {} THEN Oldest(Open)
                ELSE IF Owned # {} THEN Oldest(Owned) ELSE 0
        plan == CASE view = "open" /\ Owned = {} -> "create"
                  [] view = "fixed" /\ Owned = {} -> "owed"
                  [] view = "open" /\ Open = {} -> "reopen"
                  [] view = "fixed" /\ Open # {} -> "close"
                  [] missing /\ agreed -> "close"
                  [] missing -> "wait"
                  [] OTHER -> "keep"
        alone == ~late /\ \A o \in Runs \ {r} : run[o].at = "idle"
        next == [at |-> "drain", view |-> IF alone THEN view ELSE "missing",
                 plan |-> plan, mine |-> mine, twin |-> Cardinality(Open) > 1,
                 clean |-> alone, heard |-> alone]
    IN
    /\ run[r].at = "idle"
    /\ r = 1 \/ run[1].at # "idle"   \* the runs are alike
    /\ soon => missing
    /\ run' = [q \in Runs |->
                 IF q # r THEN Dirty(run[q])
                 ELSE IF stops THEN End(next) ELSE next]
    /\ record' = ((missing /\ ~full) \/ (Bug = "stale_record" /\ record))
    /\ missed' = (view = "missing")
    /\ hasty' = (hasty \/ (missing /\ plan = "close" /\ (soon \/ ~missed)))
    /\ UNCHANGED <<issue, late, entry, disk, am, out>>

\* drain, send_alert: an alert that Alertmanager held past group_wait went
\* out, so its entry goes. Any other alert goes to Alertmanager, and its
\* entry stays. A damaged entry still gives an alert.
Deliver(r, next) ==
    IF entry = "none"
    THEN /\ run' = [run EXCEPT ![r] = next]
         /\ UNCHANGED <<entry, am>>
    ELSE IF entry = "torn" /\ Bug = "damage_stops_run"
    THEN /\ run' = [run EXCEPT ![r] = End(run[r])]
         /\ UNCHANGED <<entry, am>>
    ELSE \/ LET deaf == [next EXCEPT !.heard = FALSE]
            IN /\ run' = [run EXCEPT ![r] =
                            IF Bug = "outage_stops_run" THEN End(deaf) ELSE deaf]
               /\ UNCHANGED <<entry, am>>
         \/ LET sure == am = "held" \/ (am = "waiting" /\ Bug = "confirm_early")
            IN /\ entry' = IF sure \/ Bug = "send_once" THEN "none" ELSE entry
               /\ am' = IF am = "none" THEN "waiting" ELSE am
               /\ run' = [run EXCEPT ![r] = next]

\* The first drain covers the issues that the board showed, before any write.
\* An entry without an issue stays, because its POST can still commit. The run
\* creates that issue again when its listing shows the secret, open or fixed.
Drain(r) ==
    LET q == run[r] IN
    /\ q.at = "drain"
    /\ IF q.mine > 0 THEN Deliver(r, Write(q))
       ELSE /\ run' = [run EXCEPT ![r] = Write(q)]
            /\ entry' = IF Bug = "drop_unposted" /\ q.plan # "create"
                        THEN "none" ELSE entry
            /\ UNCHANGED am
    /\ UNCHANGED <<issue, late, disk, out, record, missed, hasty>>

\* isolate: a write for another finding fails, and the run goes on.
OtherFails(r) ==
    /\ run[r].at \in {"save", "patch", "twins"}
    /\ run' = IF Bug = "error_stops_run" THEN [run EXCEPT ![r] = End(@)] ELSE run
    /\ UNCHANGED <<issue, late, entry, disk, am, out, record, missed, hasty>>

\* save: the entry is on the disk before the POST. If that fails, no POST.
SaveEntry(r) ==
    /\ run[r].at = "save"
    /\ \/ /\ entry' = "whole"
          /\ disk' = IF Bug = "no_fsync" THEN disk ELSE "whole"
          /\ am' = IF Bug = "alert_first" /\ am = "none" THEN "waiting" ELSE am
          /\ run' = [run EXCEPT ![r].at = "post"]
       \/ /\ run' = [run EXCEPT ![r] = End(Dirty(@))]
          /\ UNCHANGED <<entry, disk, am>>
    /\ UNCHANGED <<issue, late, out, record, missed, hasty>>

\* reconcile: the POST commits, commits without a reply, is refused, or is
\* still under way when the run gives up on it.
Post(r) ==
    LET lost == [run EXCEPT ![r] = End(Dirty(@))] IN
    /\ run[r].at = "post"
    /\ \/ /\ issue' = Created
          /\ run' = [run EXCEPT ![r].at = "alert"]
          /\ UNCHANGED late
       \/ issue' = Created /\ run' = lost /\ UNCHANGED late
       \/ issue' = issue /\ run' = lost /\ late' \in {late, TRUE}
    /\ UNCHANGED <<entry, disk, am, out, record, missed, hasty>>

\* reconcile: the alert of a new issue does not wait for the next run.
AlertNew(r) ==
    /\ run[r].at = "alert"
    /\ Deliver(r, End(run[r]))
    /\ UNCHANGED <<issue, late, disk, out, record, missed, hasty>>

\* reconcile: the PATCH that reopens or closes the oldest issue.
Patch(r) ==
    LET q == run[r] IN
    /\ q.at = "patch"
    /\ \/ /\ issue' = [issue EXCEPT ![q.mine] =
                         IF q.plan = "reopen" THEN "open" ELSE "done"]
          /\ run' = [run EXCEPT ![r] = Rest(q)]
       \/ issue' = issue /\ run' = [run EXCEPT ![r] = Rest(Dirty(q))]
    /\ UNCHANGED <<late, entry, disk, am, out, record, missed, hasty>>

\* reconcile: the PATCH that closes a twin.
CloseTwin(r) ==
    LET q == run[r] IN
    /\ q.at = "twins"
    /\ \/ issue' = [issue EXCEPT ![2] = "done"] /\ run' = [run EXCEPT ![r] = End(q)]
       \/ issue' = issue /\ run' = [run EXCEPT ![r] = End(Dirty(q))]
    /\ UNCHANGED <<late, entry, disk, am, out, record, missed, hasty>>

Leave(r) ==
    /\ run[r].at = "done"
    /\ run' = [run EXCEPT ![r] = Idle]
    /\ UNCHANGED <<issue, late, entry, disk, am, out, record, missed, hasty>>

-----------------------------------------------------------------------------
(* The outside *)

\* The deadline of the job, an eviction or a crash.
Kill(r) ==
    /\ run[r].at # "idle"
    /\ run' = [run EXCEPT ![r] = Idle]
    /\ UNCHANGED <<issue, late, entry, disk, am, out, record, missed, hasty>>

\* The tracker commits the POST that no run waits for, or drops it.
LatePost ==
    /\ late
    /\ late' = FALSE
    /\ issue' \in {issue, Created}
    /\ UNCHANGED <<entry, disk, am, out, record, missed, hasty, run>>

\* The runs end. A file that was never synced comes back old, new or torn.
PowerLoss ==
    /\ run' = [r \in Runs |-> Idle]
    /\ entry' \in {entry, disk}
                  \cup (IF entry = "whole" /\ disk # "whole" THEN {"torn"} ELSE {})
    /\ disk' = entry'
    /\ UNCHANGED <<issue, late, am, out, record, missed, hasty>>

\* A bad block, a hand edit, or two runs that stage the same entry at once.
Damage ==
    /\ entry = "whole"
    /\ entry' = "torn"
    /\ disk' = IF disk = "whole" THEN "torn" ELSE disk
    /\ UNCHANGED <<issue, late, am, out, record, missed, hasty, run>>

\* Alertmanager sends the alert to Discord. From then on it is old enough for
\* the script to take it as sent (README.md, A1).
GroupWait ==
    /\ am = "waiting"
    /\ am' = "held"
    /\ out' = TRUE
    /\ UNCHANGED <<issue, late, entry, disk, record, missed, hasty, run>>

\* Alertmanager keeps alerts in memory only. An alert that expires goes too.
AlertmanagerRestart ==
    /\ am # "none"
    /\ am' = "none"
    /\ run' = [r \in Runs |-> [run[r] EXCEPT !.heard = FALSE]]
    /\ UNCHANGED <<issue, late, entry, disk, out, record, missed, hasty>>

Step(r) == \/ \E v \in Views, soon, full \in BOOLEAN : Poll(r, v, soon, full)
           \/ Drain(r) \/ OtherFails(r) \/ SaveEntry(r) \/ Post(r)
           \/ AlertNew(r) \/ Patch(r) \/ CloseTwin(r) \/ Leave(r)

Next == \/ \E r \in Runs : Step(r) \/ Kill(r)
        \/ LatePost \/ PowerLoss \/ Damage \/ GroupWait \/ AlertmanagerRestart

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants *)

\* An alert names an issue that exists.
AlertNeedsIssue == am # "none" \/ out => Owned # {}

\* While an issue's alert is not out, its entry is there and survives a
\* power loss.
AlertStaysOwed == Owned # {} /\ ~out => entry # "none" /\ disk # "none"

\* An issue closes on a missing finding only when two polls, at least ten
\* minutes apart, and each poll between them miss it.
CloseNeedsTwoPolls == ~hasty

\* A clean run leaves the board as its listing says, whatever state it
\* started from and whichever writes for other findings failed. An issue that
\* it creates is open, also for a fixed secret. The next run closes that one.
CleanRunMirrors ==
    \A r \in Runs : run[r].at = "done" =>
        Cardinality(Open) =
            IF run[r].view = "open" \/ run[r].plan \in {"wait", "create"}
            THEN 1 ELSE 0

\* A clean run that Alertmanager answered leaves no alert unsent. An entry
\* without an issue owes an alert too, once a listing shows its secret.
CleanRunAlerts ==
    \A r \in Runs :
        LET owes == Owned # {} \/ (entry # "none" /\ run[r].view # "missing") IN
        run[r].at = "done" /\ run[r].heard /\ owes => out \/ am # "none"

\* A run can always start, and a run that started can take its next step.
NeverStuck == \A r \in Runs : r = 1 \/ run[r].at # "idle" => ENABLED Step(r)

\* Non-vacuity witness, expected to be VIOLATED: the alert went out, a twin
\* closed, and the other issue closed because its finding is gone.
NoFullLife ==
    ~ (out /\ entry = "none" /\ missed /\ issue = [s \in Slots |-> "done"])
=============================================================================
