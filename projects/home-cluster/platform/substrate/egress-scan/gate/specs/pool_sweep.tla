----------------------------- MODULE pool_sweep -----------------------------
(***************************************************************************)
(* The orphan sweep of the engine gate pool (../pool.go).                  *)
(*                                                                         *)
(* The gate hands a child to one request and records it in its served map. *)
(* The sweep reads a List of the ate API. It deletes a child that it sees  *)
(* twice with no protection, and it drops a served entry when the List     *)
(* does not name the child. The List response is a snapshot: a child that  *)
(* enters the API after it, and gets its handout before the sweep takes    *)
(* the lock, is absent from the response and still runs.                   *)
(*                                                                         *)
(* The pack SubstratePool models the map, the snapshot and the prune. This *)
(* module adds the part that deletes: the orphan mark, the second sighting *)
(* and the grace window by the clock. README.md lists the assumptions.     *)
(***************************************************************************)
EXTENDS SubstratePool

ASSUME Bug \in PoolBugs

VARIABLES
    fresh,      \* children inside SweepGrace of their handout, by the clock
    orphans,    \* children that the last sweep saw with no protection
    doomed      \* children that the sweep queued for a delete

sweepVars == <<fresh, orphans, doomed>>
vars == <<poolVars, sweepVars>>

TypeOK ==
    /\ PoolTypeOK
    /\ fresh \subseteq Children
    /\ orphans \subseteq Children
    /\ doomed \subseteq Children

Init ==
    /\ PoolInit
    /\ fresh = {}
    /\ orphans = {}
    /\ doomed = {}

\* Handout: a request gets child c. The child is in the API and in the
\* served map from this step. Path A records the handout before its Create.
\* The pool path keeps the child in the creating and waiting sets until the
\* claim, and the sweep never touches those sets.
Handout(c) ==
    /\ PoolCreate(c)
    /\ fresh' = fresh \cup {c}
    /\ UNCHANGED <<orphans, doomed>>

\* List: the sweep reads the children that the API holds now.
List ==
    /\ PoolList
    /\ UNCHANGED sweepVars

\* Sweep: under the pool lock, the sweep uses the response. A child in the
\* response with no entry inside its grace window is an orphan on the first
\* sighting and gets a delete on the second. Then the pack's prune drops
\* served entries.
Sweep ==
    /\ PoolPrune
    /\ LET seen == {c \in snapshot : c \notin young}
       IN /\ orphans' = seen \ orphans
          /\ doomed' = doomed \cup (seen \cap orphans)
    /\ UNCHANGED fresh

\* SweepGrace passes for child c. The clock and the served entry agree
\* while the entry exists. The pack holds the step back while a response
\* that does not name c is in hand (assumption G1).
GraceElapse(c) ==
    /\ c \in fresh
    /\ IF c \in young THEN PoolGraceElapse(c) ELSE UNCHANGED poolVars
    /\ fresh' = fresh \ {c}
    /\ UNCHANGED <<orphans, doomed>>

\* The child served its request and exited: the control plane deletes it.
ChildExit(c) ==
    /\ PoolChildGone(c)
    /\ UNCHANGED sweepVars

\* A delete worker runs a queued delete. A child that is gone is no error.
Delete(c) ==
    /\ c \in doomed
    /\ IF c \in exists THEN PoolChildGone(c) ELSE UNCHANGED poolVars
    /\ doomed' = doomed \ {c}
    /\ UNCHANGED <<fresh, orphans>>

Next ==
    \/ \E c \in Children :
        Handout(c) \/ GraceElapse(c) \/ ChildExit(c) \/ Delete(c)
    \/ List
    \/ Sweep

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants. NoLostChild comes from the pack. *)

\* The sweep queues no delete for a child inside SweepGrace of its handout.
NoFreshChildDoomed == doomed \cap fresh = {}

\* Non-vacuity witness, expected to be VIOLATED: the correct protocol still
\* deletes a child that outlives its grace window.
NoOldChildDoomed == doomed = {}

SweepCanAdvance ==
    /\ (Cardinality(tracked) < Size /\ Children \ used # {} =>
            ENABLED (\E c \in Children : Handout(c)))
    /\ (~listed /\ (tracked \ exists # {} \/ exists \ young # {} \/ orphans # {}) => ENABLED List)
    /\ (listed => ENABLED Sweep)
    /\ \A c \in doomed : ENABLED Delete(c)

=============================================================================
