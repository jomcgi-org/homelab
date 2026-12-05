--------------------------- MODULE SubstratePool ---------------------------
(***************************************************************************)
(* Pack: a pool controller that tracks its children in a local map.        *)
(*                                                                         *)
(* The controller creates children through an API and records each one in  *)
(* memory. It prunes the map from a List of the API, so a child that is    *)
(* gone leaves the map. A List response is a snapshot: the API can accept  *)
(* a Create after it took the snapshot and before the controller uses it.  *)
(* A prune from that snapshot drops a live child from the map. The         *)
(* controller then replaces a child that still runs. The correct protocol  *)
(* keeps a child that is younger than a grace window, and the window is    *)
(* longer than the age of any snapshot in use.                             *)
(*                                                                         *)
(* README.md lists the assumptions and the code patterns that call for     *)
(* this pack. selftest/SubstratePoolSelfTest.tla model-checks it.          *)
(***************************************************************************)
\* preflight-markers: list, create, sweep, pool
EXTENDS Naturals, FiniteSets

CONSTANTS
    Children,   \* child names; the controller never reuses a name
    Size,       \* children the pool wants
    Bug         \* "none" or one value of PoolBugs

PoolBugs == {"none", "skip_prune", "skip_list", "skip_create", "prune_without_grace", "short_grace"}

VARIABLES
    exists,     \* children the API holds
    used,       \* names the controller already gave out
    tracked,    \* the controller's local map
    young,      \* tracked children inside the grace window
    listed,     \* a List response is in hand
    snapshot    \* the children in that response

poolVars == <<exists, used, tracked, young, listed, snapshot>>

PoolTypeOK ==
    /\ exists \subseteq Children
    /\ used \subseteq Children
    /\ tracked \subseteq Children
    /\ young \subseteq tracked
    /\ listed \in BOOLEAN
    /\ snapshot \subseteq Children

PoolInit ==
    /\ exists = {}
    /\ used = {}
    /\ tracked = {}
    /\ young = {}
    /\ listed = FALSE
    /\ snapshot = {}

\* Create: the API accepts a child and the controller records it. The
\* controller counts its local map, not the API, to decide.
PoolCreate(c) ==
    /\ Bug # "skip_create" \/ used = {}
    /\ c \notin used
    /\ Cardinality(tracked) < Size
    /\ exists' = exists \cup {c}
    /\ used' = used \cup {c}
    /\ tracked' = tracked \cup {c}
    /\ young' = young \cup {c}
    /\ UNCHANGED <<listed, snapshot>>

\* A child stops on its own, or another actor deletes it.
PoolChildGone(c) ==
    /\ c \in exists
    /\ exists' = exists \ {c}
    /\ UNCHANGED <<used, tracked, young, listed, snapshot>>

\* List: the API answers with the children it holds now. The controller
\* uses the response later.
PoolList ==
    /\ Bug # "skip_list"
    /\ ~listed
    /\ listed' = TRUE
    /\ snapshot' = exists
    /\ UNCHANGED <<exists, used, tracked, young>>

\* Prune: the controller drops each tracked child that the response does
\* not name. The correct protocol keeps a child inside its grace window.
\* Bug prune_without_grace drops it.
PoolPrune ==
    /\ Bug # "skip_prune"
    /\ listed
    /\ tracked' = {c \in tracked :
                     \/ c \in snapshot
                     \/ Bug # "prune_without_grace" /\ c \in young}
    /\ young' = young \cap tracked'
    /\ listed' = FALSE
    /\ snapshot' = {}
    /\ UNCHANGED <<exists, used>>

\* Timing assumption G1: the grace window is longer than the age of any
\* List response in use. A child stays young while a response that does not
\* name it is in hand. Bug short_grace ends the window at any time.
PoolGraceElapse(c) ==
    /\ c \in young
    /\ Bug = "short_grace" \/ ~listed \/ c \in snapshot
    /\ young' = young \ {c}
    /\ UNCHANGED <<exists, used, tracked, listed, snapshot>>

PoolNext ==
    \/ \E c \in Children : PoolCreate(c) \/ PoolChildGone(c) \/ PoolGraceElapse(c)
    \/ PoolList
    \/ PoolPrune

-----------------------------------------------------------------------------
(* Invariants *)

\* The controller tracks every child that the API holds.
NoLostChild == exists \subseteq tracked

\* The pool never runs more children than its size.
CapacityRespected == Cardinality(exists) <= Size

PoolCanPrune ==
    /\ (listed => ENABLED PoolPrune)
    /\ (~listed /\ tracked \ exists # {} => ENABLED PoolList)
    /\ (Cardinality(tracked) < Size /\ Children \ used # {} =>
            ENABLED (\E c \in Children : PoolCreate(c)))

=============================================================================
