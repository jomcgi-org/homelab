----------------------------- MODULE review_start -----------------------------
(* Bounded wait for a review slot (HOME-1728).

   The reviewer starts waiting heads by native issue priority, then by the
   longest wait (FACT-406). On 2026-12-04 every slot stayed busy and
   high-priority heads kept arriving, so low and medium heads with green
   CI got no review for hours. A head that has waited StarveAfter now starts
   before any fresher head, oldest wait first (Engine.prioritize, HOME-1728-1).

   The model starts after per-PR claim acquisition. A head held by a peer
   enters this queue only on a later successful retry. StarvedBounded
   measures scheduling among admitted candidates on one replica.

   The model has one slot. The queue q holds the waiting heads in order of
   arrival. Age marks the oldest head that has not yet waited StarveAfter
   as starved, so the starved heads are always a prefix of q. A finished
   high-priority head comes back as a new head of the same PR, which is the
   steady flow of new work. A finished low-priority head leaves.

   Liveness is bounded progress, as in the connector specs: over[h] counts
   the starts that went ahead of h while h was starved. With aging, only
   older starved heads go ahead, so over[h] stays below the number of
   heads (StarvedBounded). The broken protocol no_aging orders by priority
   only, and a starved low head is passed for ever. *)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    Lo,   \* low-priority PRs
    Hi,   \* high-priority PRs
    Bug   \* "none" or "no_aging"

ASSUME Lo \cap Hi = {} /\ Bug \in {"none", "no_aging"}

Heads == Lo \cup Hi
None == "none"
Cap == Cardinality(Heads)
Prio(h) == IF h \in Hi THEN 2 ELSE 1

VARIABLES q, starved, run, over, promoted
vars == <<q, starved, run, over, promoted>>

InQ(h) == \E i \in 1..Len(q) : q[i] = h
Remove(s, h) == SelectSeq(s, LAMBDA x : x # h)
\* The first head in s with the highest priority in s.
FirstBest(s) == s[CHOOSE i \in 1..Len(s) :
                    /\ \A j \in 1..Len(s) : Prio(s[j]) <= Prio(s[i])
                    /\ \A j \in 1..(i - 1) : Prio(s[j]) < Prio(s[i])]

Pick == IF Bug # "no_aging" /\ q[1] \in starved THEN q[1] ELSE FirstBest(q)

Init ==
    /\ q \in {s \in [1..Cap -> Heads] : \A i, j \in 1..Cap : i # j => s[i] # s[j]}
    /\ starved = {}
    /\ run = None
    /\ over = [h \in Heads |-> 0]
    /\ promoted = FALSE

\* Time passes: the oldest head that has not waited StarveAfter has now.
Age ==
    /\ \E i \in 1..Len(q) :
          /\ q[i] \notin starved
          /\ \A j \in 1..(i - 1) : q[j] \in starved
          /\ starved' = starved \cup {q[i]}
    /\ UNCHANGED <<q, run, over, promoted>>

\* A slot is free: the reviewer starts the first head in its order.
Start ==
    /\ run = None
    /\ Len(q) > 0
    /\ LET p == Pick IN
         /\ run' = p
         /\ q' = Remove(q, p)
         /\ starved' = starved \ {p}
         /\ over' = [h \in Heads |->
                       IF h # p /\ h \in starved /\ InQ(h)
                       THEN IF over[h] < Cap THEN over[h] + 1 ELSE Cap
                       ELSE IF h = p THEN 0 ELSE over[h]]
         /\ promoted' = (promoted \/ \E i \in 1..Len(q) : Prio(q[i]) > Prio(p))

\* The review ends. A high-priority PR comes back with a new head.
Finish ==
    /\ run # None
    /\ q' = IF run \in Hi THEN Append(q, run) ELSE q
    /\ run' = None
    /\ UNCHANGED <<starved, over, promoted>>

Next == Age \/ Start \/ Finish
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ run \in Heads \cup {None}
    /\ starved \subseteq Heads
    /\ over \in [Heads -> 0..Cap]
    /\ promoted \in BOOLEAN
    /\ \A h \in starved : InQ(h)

\* The starved heads are the oldest waiting heads.
StarvedPrefix ==
    \A i, j \in 1..Len(q) : (i < j /\ q[j] \in starved) => q[i] \in starved

\* No starved head is passed by more starts than there are other heads.
StarvedBounded == \A h \in Heads : over[h] < Cap

\* Witness: TLC must reach a start of a lower-priority head ahead of a
\* higher one, so the healer acts in the checked runs.
NoPromotion == ~promoted
================================================================================
