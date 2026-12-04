---------------------------- MODULE review_rounds ----------------------------
(***************************************************************************)
(* The cause of each extra review and CI round of one factory PR           *)
(* (HOME-1519).                                                            *)
(*                                                                         *)
(* The coder pushes heads. The reviewer reviews the newest head and gives  *)
(* each blocking finding on a later head one class (../review/rounds.go).  *)
(* The connector records each head's review record and its CI result with  *)
(* the head's git tree. The delivery-metrics snapshot reads both           *)
(* (../../connector/store/delivery_metrics_rounds.go), and the planner     *)
(* reads the snapshot.                                                     *)
(*                                                                         *)
(* An identity in Ids stands for one finding ID and its anchor, the code   *)
(* the finding points at. heads[k].changed is the ground truth: the        *)
(* anchors that push k changed. The reviewer sees only what GitHub shows:  *)
(* the interdiff since the previous reviewed head when it can read it      *)
(* (known), a rebase, and, on demand, the diff since the first reviewed    *)
(* head. README.md lists the assumptions.                                  *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, Sequences

CONSTANTS
    Ids,        \* finding identities, each with one anchor
    MaxHeads,   \* bound on pushed heads
    MaxReviews, \* bound on reviews of one head (restart, reattach)
    Bug         \* "none", or the broken protocol a config checks

Bugs == {"none", "late_since_previous", "late_on_rebase", "no_missed",
         "rereview_append", "unknown_in_rate", "flake_any_tree"}
ASSUME Bug \in Bugs

Classes == {"persistent", "reopened", "rebase", "unknown", "new", "late", "missed"}

VARIABLES
    heads,    \* heads[k]: [tree, rebase, changed, known] of push k
    reviews,  \* reviews[k]: reviews of head k so far
    blocked,  \* blocked[k]: identities that blocked head k's first review
    ledger,   \* the recorded classes: [head, id, class, review] records
    ci,       \* ci[k]: [fail, pass], pr-checks failed or passed on head k.
              \* A failure comes before any pass on the same head.
    snapshot, \* the delivery-metrics snapshot that Measure wrote at merge
    planned   \* the planner read the snapshot

vars == <<heads, reviews, blocked, ledger, ci, snapshot, planned>>

Heads == 1 .. MaxHeads
HeadRec == [tree : Heads, rebase : BOOLEAN, changed : SUBSET Ids, known : BOOLEAN]
EmptySnapshot == [taken |-> FALSE, denom |-> {}, counted |-> {}, flakes |-> {}, real |-> {}]
\* The PR merged, and the connector took its snapshot.
Merged == snapshot.taken

TypeOK ==
    /\ heads \in Seq(HeadRec) /\ Len(heads) \in Heads
    /\ reviews \in [Heads -> 0 .. MaxReviews]
    /\ blocked \in [Heads -> SUBSET Ids]
    /\ \A e \in ledger : e.head \in Heads /\ e.id \in Ids /\ e.class \subseteq Classes
    /\ ci \in [Heads -> [fail : BOOLEAN, pass : BOOLEAN]]
    /\ snapshot.denom \subseteq Heads /\ snapshot.flakes \subseteq Heads /\ snapshot.real \subseteq Heads
    /\ planned \in BOOLEAN

Init ==
    \* The first head adds every anchor.
    /\ heads = << [tree |-> 1, rebase |-> FALSE, changed |-> Ids, known |-> TRUE] >>
    /\ reviews = [k \in Heads |-> 0]
    /\ blocked = [k \in Heads |-> {}]
    /\ ledger = {}
    /\ ci = [k \in Heads |-> [fail |-> FALSE, pass |-> FALSE]]
    /\ snapshot = EmptySnapshot
    /\ planned = FALSE

-----------------------------------------------------------------------------
(* Derived history. Only the newest head is reviewed, so the heads below   *)
(* the newest never change.                                                *)

Reviewed == {k \in 1 .. Len(heads) : reviews[k] > 0}
\* The first reviewed head is H1: the first review has no previous head.
First == IF Reviewed = {} THEN 0 ELSE CHOOSE j \in Reviewed : \A i \in Reviewed : j <= i
\* The previous reviewed head of head k, or 0.
Prev(k) == IF \E j \in Reviewed : j < k
           THEN CHOOSE j \in Reviewed : j < k /\ \A i \in Reviewed : i < k => i <= j
           ELSE 0
\* Pushes after head p, up to and including head k.
Span(p, k) == (p + 1) .. k
ChangedSince(p, k, f) == \E j \in Span(p, k) : f \in heads[j].changed
RebaseSince(p, k) == \E j \in Span(p, k) : heads[j].rebase
\* Identities an earlier review blocked and a later earlier review did not.
Cleared(k) == {f \in Ids : \E i, j \in Reviewed :
                  i < j /\ j < k /\ f \in blocked[i] /\ f \notin blocked[j]}

-----------------------------------------------------------------------------
(* The classifier (roundFacts.class). Each guard repeats the negation of   *)
(* the guards before it, as the Go switch order does, so exactly one class *)
(* applies. hist is FALSE when the previous state is missing or cannot be  *)
(* decoded.                                                                *)

Guard(c, k, f, hist) ==
    LET p == Prev(k)
        persistent == hist /\ f \in blocked[p]
        reopened == hist /\ f \notin blocked[p] /\ f \in Cleared(k)
        open == hist /\ f \notin blocked[p] /\ f \notin Cleared(k)
        rebase == RebaseSince(p, k)
        scoped == open /\ ~rebase /\ heads[k].known
        \* The diff since H1 is readable when no rebase came after H1.
        firstOK == ~RebaseSince(First, k)
        unchanged == ~ChangedSince(p, k, f)
        sinceFirst == firstOK /\ ~ChangedSince(First, k, f)
    IN CASE c = "persistent" -> persistent
         [] c = "reopened" -> reopened
         [] c = "rebase" -> open /\ rebase
         [] c = "unknown" -> ~hist \/ (open /\ ~rebase /\ ~heads[k].known)
         [] c = "new" -> scoped /\ ~unchanged
         [] c = "late" ->
              IF Bug = "late_since_previous" THEN scoped /\ unchanged
              ELSE IF Bug = "late_on_rebase" THEN open /\ heads[k].known /\ unchanged /\ ~ChangedSince(First, k, f)
              ELSE scoped /\ unchanged /\ sinceFirst
         [] c = "missed" ->
              IF Bug = "no_missed" THEN FALSE
              ELSE IF Bug = "late_since_previous" THEN FALSE
              ELSE scoped /\ unchanged /\ ~sinceFirst

Classify(k, f, hist) == {c \in Classes : Guard(c, k, f, hist)}

-----------------------------------------------------------------------------
(* Actions                                                                 *)

\* The coder pushes a new head. A head with the same tree changes no code.
\* A rebase moves the base, so its tree is new.
Push ==
    /\ Len(heads) < MaxHeads /\ ~Merged
    /\ \E rebase, known, same \in BOOLEAN, changed \in SUBSET Ids :
         /\ same => (changed = {} /\ ~rebase)
         \* GitHub reads a rebase or an empty interdiff in full.
         /\ (same \/ rebase) => known
         /\ heads' = Append(heads,
              [tree |-> IF same THEN heads[Len(heads)].tree ELSE Len(heads) + 1,
               rebase |-> rebase, changed |-> changed, known |-> known])
    /\ UNCHANGED <<reviews, blocked, ledger, ci, snapshot, planned>>

\* The reviewer completes a review of the newest head and records the class
\* of each blocking finding. A first review records no class. A review of
\* a head that already has a record keeps that record (roundRecord), so a
\* restart or reattach never counts the head twice.
Review ==
    LET k == Len(heads) IN
    /\ reviews[k] < MaxReviews /\ ~Merged
    /\ \E blocking \in SUBSET Ids, hist \in BOOLEAN :
         LET n == reviews[k] + 1
             later == First # 0 /\ First < k
             fresh == {[head |-> k, id |-> f, class |-> Classify(k, f, hist), review |-> n] : f \in blocking}
         IN /\ ~later => hist
            /\ reviews' = [reviews EXCEPT ![k] = n]
            /\ blocked' = IF reviews[k] = 0 THEN [blocked EXCEPT ![k] = blocking] ELSE blocked
            /\ ledger' = IF ~later \/ (reviews[k] > 0 /\ Bug # "rereview_append") THEN ledger
                         ELSE ledger \cup fresh
    /\ UNCHANGED <<heads, ci, snapshot, planned>>

\* pr-checks fails on the newest head (the connector records the failure
\* with the head's tree, recordCI).
CIFail ==
    LET k == Len(heads) IN
    /\ ~ci[k].fail /\ ~ci[k].pass /\ ~Merged
    /\ ci' = [ci EXCEPT ![k].fail = TRUE]
    /\ UNCHANGED <<heads, reviews, blocked, ledger, snapshot, planned>>

\* pr-checks passes on the newest head: a first run, or a rerun.
CIPass ==
    LET k == Len(heads) IN
    /\ ~ci[k].pass /\ ~Merged
    /\ ci' = [ci EXCEPT ![k].pass = TRUE]
    /\ UNCHANGED <<heads, reviews, blocked, ledger, snapshot, planned>>

\* Later reviewed heads with a record and no unknown class: the rate
\* denominator.
LaterReviewed == {k \in Reviewed : First < k}
UnknownHeads == {e.head : e \in {x \in ledger : "unknown" \in x.class}}
\* A failed head is a flake when a pass followed on the same tree.
PassAfter(j, k) == ci[j].pass /\ k <= j
Flake(k) ==
    /\ ci[k].fail
    /\ \E j \in 1 .. Len(heads) :
         /\ IF Bug = "flake_any_tree" THEN TRUE ELSE heads[j].tree = heads[k].tree
         /\ PassAfter(j, k)
\* A failed head is real when no pass came on its tree and its child head,
\* which did not rebase, changed the tree.
Real(k) ==
    /\ ci[k].fail /\ ~Flake(k)
    /\ k < Len(heads)
    /\ ~heads[k + 1].rebase /\ heads[k + 1].tree # heads[k].tree

\* The newest head passed CI and review, and the PR merges. The connector
\* then builds the delivery-metrics snapshot from the merged PR's history.
Measure ==
    LET top == Len(heads)
        denom == IF Bug = "unknown_in_rate" THEN LaterReviewed
                 ELSE LaterReviewed \ UnknownHeads
    IN /\ ~Merged /\ ci[top].pass /\ reviews[top] > 0
       /\ snapshot' = [taken |-> TRUE, denom |-> denom,
                       counted |-> {e \in ledger : e.head \in denom},
                       flakes |-> {k \in 1 .. Len(heads) : Flake(k)},
                       real |-> {k \in 1 .. Len(heads) : Real(k)}]
       /\ UNCHANGED <<heads, reviews, blocked, ledger, ci, planned>>

\* The delivery-metrics planner reads the snapshot.
Plan ==
    /\ Merged /\ ~planned
    /\ planned' = (snapshot.flakes # {} \/ snapshot.counted # {})
    /\ UNCHANGED <<heads, reviews, blocked, ledger, ci, snapshot>>

Next == Push \/ Review \/ CIFail \/ CIPass \/ Measure \/ Plan

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants                                                              *)

\* Every blocking finding on a later reviewed head has a record with
\* exactly one class.
OneClass ==
    /\ \A e \in ledger : Cardinality(e.class) = 1
    /\ \A k \in LaterReviewed : \A f \in blocked[k] : \E e \in ledger : e.head = k /\ e.id = f

\* late means that the anchor did not change since H1 and that no rebase
\* came after H1, the head itself included.
LateSound ==
    \A e \in ledger : "late" \in e.class =>
        /\ ~RebaseSince(First, e.head)
        /\ ~ChangedSince(First, e.head, e.id)

\* A re-review of one head never adds a second record of a finding.
NoDoubleCount ==
    \A e1, e2 \in ledger : (e1.head = e2.head /\ e1.id = e2.id) => e1 = e2

\* unknown enters no rate: no counted record is unknown, and no head with
\* an unknown record is in the denominator.
UnknownOutsideRates ==
    /\ \A e \in snapshot.counted : "unknown" \notin e.class
    /\ snapshot.denom \cap UnknownHeads = {}

\* A flake needs a pass on the identical tree after the failure.
FlakeSameTree ==
    \A k \in snapshot.flakes :
        \E j \in 1 .. Len(heads) : heads[j].tree = heads[k].tree /\ PassAfter(j, k)

\* Non-vacuity witnesses: TLC must reach a late class and a flake.
NoLateRecorded == \A e \in ledger : "late" \notin e.class
NoFlakeMeasured == snapshot.flakes = {}
=============================================================================
