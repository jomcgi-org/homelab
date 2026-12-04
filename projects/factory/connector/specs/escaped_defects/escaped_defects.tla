-------------------------- MODULE escaped_defects --------------------------
(***************************************************************************)
(* Escaped defects of factory PRs (HOME-1520, ../../escaped-defects.md).   *)
(*                                                                         *)
(* Each original PR merges on day 0. A fix on main on a later day changes  *)
(* lines that the original added. The connector scans each original's      *)
(* window in pages: Begin persists the upper bound and picks the page     *)
(* end, Record stores the fixes of the page, Advance moves the cursor to   *)
(* the page end. A page that ends below the bound keeps the bound, and the *)
(* next page is due at once. A crash can stop a page between any two       *)
(* steps. A fix with a committer date of day d can reach main Lag days     *)
(* later, so the scan stays Lag days behind the clock.                     *)
(*                                                                         *)
(* Report is the delivery-metrics snapshot: it lists at most ListCap      *)
(* defects to judge and marks them shown. Propose is the planner's        *)
(* judgment of a listed candidate. Lapse is the end of its judgment        *)
(* window, which starts only when a snapshot shows it. AddCase is the      *)
(* replay case a coder adds for a confirmed defect. README.md lists the    *)
(* assumptions.                                                            *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS
    Origs,     \* original factory PRs, merged on day 0 of one merge week
    Keys,      \* fixed behaviours: the first Refs key of a fix
    W,         \* attribution window in days
    Lag,       \* days a commit can reach main after its committer date
    MaxFixes,  \* bound on the fixes on main
    Bug

Bugs == {"none", "no_lag", "advance_first", "page_to_bound", "no_unique_key",
         "revert_counted", "zero_open", "case_unconfirmed", "case_twice",
         "lapse_unshown"}
ASSUME Bug \in Bugs

Null == -1
MaxNow == W + Lag + 1
Days == 1 .. (W + 1)                    \* day W + 1 is after the window
Kinds == {"fix", "revert", "planned"}   \* the deterministic rules
Rules == {"candidate", "revert", "planned_follow_up"}
Defects == Origs \X Keys
\* The code lists metricsRows (10) defects. The model lists 1, so a defect
\* can wait behind the list.
ListCap == 1
Fix == [o : Origs, k : Keys, day : Days, kind : Kinds]

VARIABLES
    fixes,     \* the fix commits on main, chosen at Init
    now,       \* days since the merge
    checked,   \* checked[o]: escape_scan.checked_until
    bound,     \* bound[o]: escape_scan.scan_until; Null when unset
    from,      \* from[o]: the lower bound of the page in flight
    upto,      \* upto[o]: the end of the page in flight
    inflight,  \* inflight[o]: the step of the scan in flight
    rows,      \* rows[d]: escaped_defect rows for the defect d
    rule,      \* rule[d]: the stored rule; "none" without a row
    rowDay,    \* rowDay[d]: the stored fix's day; 0 without a row
    judged,    \* judged[d]: the planner's judgment of a candidate
    snap,      \* the last snapshot: the rate and the listed defects
    shown,     \* defects a snapshot listed: escaped_defect.shown_at is set
    cases,     \* cases[d]: replay cases in cases.json
    seeded     \* defects whose case the 2026-12-04 backfill added by hand

vars == <<fixes, now, checked, bound, from, upto, inflight, rows, rule, rowDay,
          judged, snap, shown, cases, seeded>>

TypeOK ==
    /\ fixes \subseteq Fix
    /\ now \in 0 .. MaxNow
    /\ checked \in [Origs -> 0 .. W]
    /\ bound \in [Origs -> {Null} \cup 0 .. W]
    /\ from \in [Origs -> 0 .. W]
    /\ upto \in [Origs -> 0 .. W]
    /\ inflight \in [Origs -> {"idle", "begun", "advanced", "recorded"}]
    /\ rows \in [Defects -> 0 .. 2]
    /\ rule \in [Defects -> Rules \cup {"none"}]
    /\ rowDay \in [Defects -> 0 .. (W + 1)]
    /\ judged \in [Defects -> {"pending", "proposed", "lapsed"}]
    /\ snap \in [rate : {Null} \cup 0 .. Cardinality(Defects),
                 listed : SUBSET Defects]
    /\ shown \subseteq Defects
    /\ cases \in [Defects -> 0 .. 2]
    /\ seeded \subseteq Defects

Min(a, b) == IF a < b THEN a ELSE b

\* A commit reaches main at most Lag days after its committer date.
Visible(f) == f.day + Lag <= now

\* classifyEscape: a revert stays in change failure; a fix that the
\* original names is a planned follow-up.
RuleOf(f) ==
    CASE f.kind = "revert" -> IF Bug = "revert_counted" THEN "candidate" ELSE "revert"
      [] f.kind = "planned" -> "planned_follow_up"
      [] OTHER -> "candidate"

\* The ground truth on main: the earliest fix of each defect in the window.
InWindow(d) == {f \in fixes : <<f.o, f.k>> = d /\ f.day <= W}
KindRank(k) == CASE k = "revert" -> 0 [] k = "planned" -> 1 [] OTHER -> 2
Earliest(S) == CHOOSE f \in S : \A g \in S :
                   f.day < g.day \/ (f.day = g.day /\ KindRank(f.kind) <= KindRank(g.kind))
TrueRule(d) ==
    LET f == Earliest(InWindow(d)) IN
    CASE f.kind = "revert" -> "revert"
      [] f.kind = "planned" -> "planned_follow_up"
      [] OTHER -> "candidate"

Init ==
    /\ fixes \in {S \in SUBSET Fix : Cardinality(S) <= MaxFixes}
    /\ now = 0
    /\ checked = [o \in Origs |-> 0]
    /\ bound = [o \in Origs |-> Null]
    /\ from = [o \in Origs |-> 0]
    /\ upto = [o \in Origs |-> 0]
    /\ inflight = [o \in Origs |-> "idle"]
    /\ rows = [d \in Defects |-> 0]
    /\ rule = [d \in Defects |-> "none"]
    /\ rowDay = [d \in Defects |-> 0]
    /\ judged = [d \in Defects |-> "pending"]
    /\ snap = [rate |-> Null, listed |-> {}]
    /\ shown = {}
    /\ cases = [d \in Defects |-> 0]
    /\ seeded = {}

Tick ==
    /\ now < MaxNow
    /\ now' = now + 1
    /\ UNCHANGED <<fixes, checked, bound, from, upto, inflight, rows, rule,
                   rowDay, judged, snap, shown, cases, seeded>>

\* checkEscapedDefects: pick the window and persist its upper bound. A bound
\* that a crashed scan or an earlier page persisted stays, and makes the
\* scan due at once. findEscapes ends the page at its last fix, at most
\* maxEscapeFixes after the cursor: any day up to the bound.
Begin(o) ==
    LET hi == IF Bug = "no_lag" THEN Min(now, W) ELSE Min(now - Lag, W)
        b == IF bound[o] = Null THEN hi ELSE bound[o]
    IN
    /\ inflight[o] = "idle"
    /\ checked[o] < W
    /\ IF bound[o] = Null THEN hi > checked[o] ELSE TRUE
    /\ bound' = [bound EXCEPT ![o] = b]
    /\ from' = [from EXCEPT ![o] = checked[o]]
    /\ \E e \in (checked[o] + 1) .. b : upto' = [upto EXCEPT ![o] = e]
    /\ inflight' = [inflight EXCEPT ![o] = "begun"]
    /\ UNCHANGED <<fixes, now, checked, rows, rule, rowDay, judged, snap, shown, cases, seeded>>

\* RecordEscapes: one row per defect; the earliest fix wins. Bug
\* no_unique_key inserts a row each time. Under Bug advance_first the cursor
\* already holds the page end.
Record(o) ==
    LET hi == IF Bug = "advance_first" THEN checked[o] ELSE upto[o]
        found == {f \in fixes : f.o = o /\ from[o] < f.day /\ f.day <= hi /\ Visible(f)}
        hit(d) == {f \in found : <<f.o, f.k>> = d}
        mine == {d \in Defects : d[1] = o /\ hit(d) # {}}
        first(d) == Earliest(hit(d))
        replace(d) == rows[d] = 0 \/ first(d).day < rowDay[d]
    IN
    /\ inflight[o] = IF Bug = "advance_first" THEN "advanced" ELSE "begun"
    /\ rows' = [d \in Defects |->
                  IF d \notin mine THEN rows[d]
                  ELSE IF Bug = "no_unique_key" THEN Min(rows[d] + 1, 2)
                  ELSE 1]
    /\ rule' = [d \in Defects |->
                  IF d \in mine /\ replace(d) THEN RuleOf(first(d)) ELSE rule[d]]
    /\ rowDay' = [d \in Defects |->
                    IF d \in mine /\ replace(d) THEN first(d).day ELSE rowDay[d]]
    /\ inflight' = [inflight EXCEPT ![o] = IF Bug = "advance_first" THEN "idle" ELSE "recorded"]
    /\ UNCHANGED <<fixes, now, checked, bound, from, upto, judged, snap, shown, cases, seeded>>

\* checkEscapedDefects: the cursor moves to the page end after the record,
\* in the same transaction. The bound clears only when the page reached it.
\* Bug advance_first moves the cursor before the record. Bug page_to_bound
\* moves it to the bound after a page that ended below it.
Advance(o) ==
    LET to == IF Bug = "page_to_bound" THEN bound[o] ELSE upto[o] IN
    /\ inflight[o] = IF Bug = "advance_first" THEN "begun" ELSE "recorded"
    /\ checked' = [checked EXCEPT ![o] = to]
    /\ bound' = [bound EXCEPT ![o] = IF to = @ THEN Null ELSE @]
    /\ inflight' = [inflight EXCEPT ![o] = IF Bug = "advance_first" THEN "advanced" ELSE "idle"]
    /\ UNCHANGED <<fixes, now, from, upto, rows, rule, rowDay, judged, snap, shown, cases, seeded>>

\* A connector restart drops the scan in flight. The database keeps the
\* cursor, the bound and the rows.
Crash(o) ==
    /\ inflight[o] # "idle"
    /\ inflight' = [inflight EXCEPT ![o] = "idle"]
    /\ UNCHANGED <<fixes, now, checked, bound, from, upto, rows, rule, rowDay,
                   judged, snap, shown, cases, seeded>>

IsCandidate(d) == rows[d] > 0 /\ rule[d] = "candidate"
Confirmed == {d \in Defects : IsCandidate(d) /\ judged[d] = "proposed"}

\* escapeWeekComplete: every window is fully scanned and no candidate
\* waits for judgment.
Complete ==
    /\ \A o \in Origs : checked[o] = W
    /\ \A d \in Defects : IsCandidate(d) => judged[d] # "pending"

\* The delivery-metrics snapshot. It lists up to ListCap defects with no
\* filed proposal, a defect with a case too (the seeded backfill cases need
\* their proposal), and the run marks them shown (MarkEscapesShown). The
\* code lists unshown candidates first; the model lets the list be any
\* choice. Bug zero_open reports a rate for an open window.
ToJudge == {d \in Defects : IsCandidate(d) /\ judged[d] # "proposed"}
Report ==
    \E L \in SUBSET ToJudge :
        /\ Cardinality(L) = Min(ListCap, Cardinality(ToJudge))
        /\ snap' = [rate |-> IF Complete \/ Bug = "zero_open"
                             THEN Cardinality(Confirmed) ELSE Null,
                    listed |-> L]
        /\ shown' = shown \cup L
        /\ UNCHANGED <<fixes, now, checked, bound, from, upto, inflight, rows, rule,
                       rowDay, judged, cases, seeded>>

\* The planner files a replay-case proposal for a listed defect.
Propose(d) ==
    /\ d \in snap.listed
    /\ judged[d] # "proposed"
    /\ judged' = [judged EXCEPT ![d] = "proposed"]
    /\ UNCHANGED <<fixes, now, checked, bound, from, upto, inflight, rows, rule,
                   rowDay, snap, shown, cases, seeded>>

\* EscapeJudgeWindow: a candidate with no proposal becomes unconfirmed, only
\* after a snapshot showed it. Bug lapse_unshown starts the window at the
\* scan, so a candidate behind the list lapses unseen.
Lapse(d) ==
    /\ IsCandidate(d)
    /\ judged[d] = "pending"
    /\ d \in shown \/ Bug = "lapse_unshown"
    /\ judged' = [judged EXCEPT ![d] = "lapsed"]
    /\ UNCHANGED <<fixes, now, checked, bound, from, upto, inflight, rows, rule,
                   rowDay, snap, shown, cases, seeded>>

\* The backfill of 2026-12-04 added cases for candidates before any proposal.
\* The planner still lists them and files their proposals (Report), which
\* confirms them; the coder then adds nothing, because a case exists.
Seed(d) ==
    /\ IsCandidate(d)
    /\ judged[d] # "proposed"
    /\ cases[d] = 0
    /\ cases' = [cases EXCEPT ![d] = 1]
    /\ seeded' = seeded \cup {d}
    /\ UNCHANGED <<fixes, now, checked, bound, from, upto, inflight, rows, rule,
                   rowDay, judged, snap, shown>>

\* A coder adds the case for a confirmed defect that has none, as caught or
\* missed. The coder works only from a filed proposal (README.md A5);
\* check_cases refuses a second case for one key. Bug case_unconfirmed adds
\* one from the listing alone; Bug case_twice skips the check for an
\* existing case.
AddCase(d) ==
    /\ IF Bug = "case_unconfirmed" THEN d \in snap.listed
       ELSE judged[d] = "proposed" /\ IsCandidate(d)
    /\ IF Bug = "case_twice" THEN cases[d] < 2 ELSE cases[d] = 0
    /\ cases' = [cases EXCEPT ![d] = @ + 1]
    /\ UNCHANGED <<fixes, now, checked, bound, from, upto, inflight, rows, rule,
                   rowDay, judged, snap, shown, seeded>>

Next ==
    \/ Tick
    \/ Report
    \/ \E o \in Origs : Begin(o) \/ Record(o) \/ Advance(o) \/ Crash(o)
    \/ \E d \in Defects : Propose(d) \/ Lapse(d) \/ AddCase(d) \/ Seed(d)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants *)

\* A defect has one row, however often a restart replays its scan.
OneRowPerDefect == \A d \in Defects : rows[d] <= 1

\* A complete week holds exactly the defects on main, with the rule of
\* each defect's earliest fix.
CompleteMatchesMain ==
    Complete =>
        \A d \in Defects :
            /\ (rows[d] > 0) = (InWindow(d) # {})
            /\ rows[d] > 0 => rule[d] = TrueRule(d)

\* A revert or a planned follow-up never becomes a confirmed defect.
OnlyFixesConfirmed == \A d \in Confirmed : TrueRule(d) = "candidate"

\* A rate is reported only for a complete week, so an open window is never
\* zero escapes.
RateOnlyWhenComplete == snap.rate # Null => Complete

\* A case exists only for a confirmed defect, or for a backfill case whose
\* proposal the planner has yet to file.
NoCaseWithoutConfirmed ==
    \A d \in Defects : cases[d] > 0 => d \in Confirmed \/ d \in seeded

\* A defect has at most one case.
AtMostOneCase == \A d \in Defects : cases[d] <= 1

\* An unconfirmed defect was shown to the planner: no candidate lapses
\* unseen behind the list's bound.
LapseOnlyShown == \A d \in Defects : judged[d] = "lapsed" => d \in shown

\* Non-vacuity witness, expected to be VIOLATED: a complete week reports a
\* positive rate and its defect has a case.
NoCaseInRatedWeek ==
    ~ (snap.rate # Null /\ snap.rate > 0 /\ \E d \in Defects : cases[d] = 1)
=============================================================================
