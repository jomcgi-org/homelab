--------------------------- MODULE K8sController ---------------------------
(***************************************************************************)
(* Pack: a Kubernetes controller that owns named child objects.            *)
(*                                                                         *)
(* The controller reads a cache that can be stale and writes to the API.   *)
(* A child name is fixed, so a new object can take the name of an old one. *)
(* The UID tells the two apart. Four hazards follow:                       *)
(*                                                                         *)
(*   - a Create from a stale List returns AlreadyExists;                   *)
(*   - an AlreadyExists object can belong to an older generation;          *)
(*   - a Delete by name from a stale cache removes the new object;         *)
(*   - Ready and Degraded written apart can contradict each other.         *)
(*                                                                         *)
(* README.md lists the assumptions and the code patterns that call for     *)
(* this pack. selftest/K8sControllerSelfTest.tla model-checks it.          *)
(***************************************************************************)
\* preflight-markers: list, create, uid, already_exists, status
EXTENDS Naturals, FiniteSets

CONSTANTS
    Names,      \* child object names (model values)
    MaxUid,     \* objects the API creates: UID 1 .. MaxUid
    MaxGen,     \* generations of the parent spec
    Bug         \* "none" or one value of CtlBugs

CtlBugs == {"none", "skip_create", "skip_status", "alias_already_exists", "delete_without_uid", "partial_status"}

VARIABLES
    gen,        \* generation of the parent spec
    obj,        \* obj[n]: UID of the API object named n, 0 for none
    objGen,     \* objGen[n]: generation that object was built for
    nextUid,    \* next UID the API gives out
    cache,      \* cache[n]: UID the controller's cache shows, 0 for none
    cacheGen,   \* cacheGen[n]: generation the cache shows for it
    adopted,    \* adopted[n]: UID the controller treats as its current child
    ready,      \* status condition Ready
    degraded    \* status condition Degraded

ctlVars == <<gen, obj, objGen, nextUid, cache, cacheGen, adopted, ready, degraded>>

CtlTypeOK ==
    /\ gen \in 1 .. MaxGen
    /\ obj \in [Names -> 0 .. MaxUid]
    /\ objGen \in [Names -> 0 .. MaxGen]
    /\ nextUid \in 1 .. MaxUid + 1
    /\ cache \in [Names -> 0 .. MaxUid]
    /\ cacheGen \in [Names -> 0 .. MaxGen]
    /\ adopted \in [Names -> 0 .. MaxUid]
    /\ ready \in BOOLEAN
    /\ degraded \in BOOLEAN

CtlInit ==
    /\ gen = 1
    /\ obj = [n \in Names |-> 0]
    /\ objGen = [n \in Names |-> 0]
    /\ nextUid = 1
    /\ cache = [n \in Names |-> 0]
    /\ cacheGen = [n \in Names |-> 0]
    /\ adopted = [n \in Names |-> 0]
    /\ ready = FALSE
    /\ degraded = FALSE

\* The controller sees every current child.
CtlHealthy == \A n \in Names : adopted[n] # 0

\* The informer cache catches up with the API for one name.
CtlSync(n) ==
    /\ cache' = [cache EXCEPT ![n] = obj[n]]
    /\ cacheGen' = [cacheGen EXCEPT ![n] = objGen[n]]
    /\ UNCHANGED <<gen, obj, objGen, nextUid, adopted, ready, degraded>>

\* Create: the controller has no current child and creates one. The API
\* makes the object, or answers AlreadyExists. The correct protocol reads
\* the object that exists and adopts it only when it belongs to the current
\* generation. Bug alias_already_exists takes AlreadyExists as success.
CtlCreate(n) ==
    /\ Bug # "skip_create" \/ gen = 1
    /\ adopted[n] = 0
    /\ IF obj[n] = 0
       THEN /\ nextUid <= MaxUid
            /\ obj' = [obj EXCEPT ![n] = nextUid]
            /\ objGen' = [objGen EXCEPT ![n] = gen]
            /\ adopted' = [adopted EXCEPT ![n] = nextUid]
            /\ nextUid' = nextUid + 1
       ELSE /\ adopted' = [adopted EXCEPT ![n] =
                  IF Bug = "alias_already_exists" \/ objGen[n] = gen
                  THEN obj[n] ELSE 0]
            /\ UNCHANGED <<obj, objGen, nextUid>>
    /\ UNCHANGED <<gen, cache, cacheGen, ready, degraded>>

\* Delete: the cache shows an object of an older generation. The correct
\* protocol sends the cached UID as a precondition, so the API refuses when
\* the name now holds another object. Bug delete_without_uid deletes by
\* name. A requeued reconcile can send the same delete again.
CtlDeleteOld(n) ==
    /\ cache[n] # 0
    /\ cacheGen[n] < gen
    /\ obj[n] # 0
    /\ Bug = "delete_without_uid" \/ obj[n] = cache[n]
    /\ obj' = [obj EXCEPT ![n] = 0]
    /\ objGen' = [objGen EXCEPT ![n] = 0]
    /\ adopted' = [adopted EXCEPT ![n] = IF @ = cache[n] THEN 0 ELSE @]
    /\ UNCHANGED <<gen, nextUid, cache, cacheGen, ready, degraded>>

\* The parent spec changes after the rollout reports Ready and not
\* Degraded. No child of the old generation is current.
CtlBumpGen ==
    /\ gen < MaxGen
    /\ ready
    /\ ~degraded
    /\ gen' = gen + 1
    /\ adopted' = [n \in Names |-> 0]
    /\ UNCHANGED <<obj, objGen, nextUid, cache, cacheGen, ready, degraded>>

\* Status: the correct protocol writes both conditions in one update.
CtlStatus ==
    /\ Bug # "skip_status" \/ ~CtlHealthy
    /\ Bug # "partial_status"
    /\ ready' = CtlHealthy
    /\ degraded' = ~CtlHealthy
    /\ UNCHANGED <<gen, obj, objGen, nextUid, cache, cacheGen, adopted>>

\* Bug partial_status: one code path writes Ready, another sets Degraded
\* and no path clears it.
CtlStatusReadyOnly ==
    /\ Bug = "partial_status"
    /\ ready' = CtlHealthy
    /\ UNCHANGED <<gen, obj, objGen, nextUid, cache, cacheGen, adopted, degraded>>

CtlStatusDegradedOnly ==
    /\ Bug = "partial_status"
    /\ ~CtlHealthy
    /\ degraded' = TRUE
    /\ UNCHANGED <<gen, obj, objGen, nextUid, cache, cacheGen, adopted, ready>>

CtlNext ==
    \/ \E n \in Names : CtlSync(n) \/ CtlCreate(n) \/ CtlDeleteOld(n)
    \/ CtlBumpGen
    \/ CtlStatus
    \/ CtlStatusReadyOnly
    \/ CtlStatusDegradedOnly

-----------------------------------------------------------------------------
(* Invariants *)

\* The child the controller treats as current is the API object of that
\* name, and it belongs to the current generation.
AdoptedIsCurrent ==
    \A n \in Names : adopted[n] # 0 => obj[n] = adopted[n] /\ objGen[n] = gen

\* Ready and Degraded never hold together.
StatusConsistent == ~(ready /\ degraded)

CtlCanReconcile ==
    /\ (ready # CtlHealthy \/ degraded = CtlHealthy) => ENABLED CtlStatus
    /\ \A n \in Names : adopted[n] = 0 /\ (obj[n] # 0 \/ nextUid <= MaxUid) =>
           ENABLED (<<CtlCreate(n) \/ CtlDeleteOld(n) \/ CtlSync(n)>>_ctlVars)

=============================================================================
