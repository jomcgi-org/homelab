------------------------- MODULE spend_conservation -------------------------
EXTENDS Naturals, FiniteSets

CONSTANT Bug
MeterBugs == {"no_jti_lock"}
ASSUME Bug \in {"none"} \cup MeterBugs

Pods == 1..2
Prefixes == {"tenant", "tenant/customer"}
JtiCap == 2
Ids == 1..2
Zero == [k \in Prefixes |-> 0]
Min(a, b) == IF a < b THEN a ELSE b

VARIABLES funded, used, outstanding, debited, claimUsed, holder, grants, conflict,
          authorized, spent, seq, epoch, closed, drained, unresolved, events,
          recorded, dispatched, finished, down, outageLimit, blocked, regressed

accounts == <<used, outstanding, debited, claimUsed>>
claim == <<holder, grants, conflict>>
reservation == <<authorized, spent, seq, epoch, closed, drained, unresolved, events>>
ledger == <<accounts, claim, reservation>>
outbox == <<recorded, dispatched, finished>>
outage == <<down, outageLimit, blocked>>
vars == <<funded, ledger, outbox, outage, regressed>>

Granted == grants[1] + grants[2]
Allocated == Cardinality(recorded)
Open == recorded \ finished

Init ==
    \* Either prefix can bind first. With four units both competing
    \* requests fit the accounts, but only one fits the signed jti.
    /\ funded \in {[k \in Prefixes |-> 4],
                   [k \in Prefixes |-> IF k = "tenant" THEN 1 ELSE 4],
                   [k \in Prefixes |-> IF k = "tenant" THEN 4 ELSE 1]}
    /\ used = Zero /\ outstanding = Zero /\ debited = Zero /\ claimUsed = 0
    /\ holder = 0 /\ grants = <<0, 0>> /\ conflict = FALSE
    /\ authorized = 0 /\ spent = 0 /\ seq = 0 /\ epoch = 1
    /\ closed = FALSE /\ drained = FALSE /\ unresolved = {} /\ events = {}
    /\ recorded = {} /\ dispatched = {} /\ finished = {}
    /\ down = FALSE /\ outageLimit = 0 /\ blocked = FALSE /\ regressed = FALSE

\* reserveAt locks the claim before it sizes the grant under both account
\* locks. In the broken transaction each pod reads a fresh, empty claim.
Reserve(p) ==
    LET unlocked == Bug = "no_jti_lock"
        room == IF unlocked THEN JtiCap ELSE JtiCap - claimUsed
        grant == Min(room, Min(funded["tenant"] - used["tenant"],
                               funded["tenant/customer"] - used["tenant/customer"]))
    IN /\ ~down /\ ~closed /\ grants[p] = 0
       /\ holder = 0 \/ unlocked
       /\ grant >= 1
       /\ holder' = p /\ grants' = [grants EXCEPT ![p] = grant]
       /\ claimUsed' = claimUsed + grant
       /\ used' = [k \in Prefixes |-> used[k] + grant]
       /\ outstanding' = [k \in Prefixes |-> outstanding[k] + grant]
       /\ UNCHANGED <<debited, conflict, reservation, outbox, outage>>

RejectOtherHolder(p) ==
    /\ ~down /\ ~closed /\ holder # 0 /\ holder # p /\ ~conflict
    /\ conflict' = TRUE
    /\ UNCHANGED <<holder, grants, accounts, reservation, outbox, outage>>

\* A final settlement and expiry both release only unapproved units.
Release ==
    /\ used' = [k \in Prefixes |-> used[k] - (Granted - authorized)]
    /\ outstanding' = [k \in Prefixes |-> outstanding[k] - Granted]
    /\ claimUsed' = claimUsed - (Granted - authorized)
    /\ closed' = TRUE

\* One completed attempt costs one unit. The cumulative spend converts
\* holds into charges. A replay of the same event batch has zero delta.
Charge ==
    LET total == Cardinality(finished)
    IN /\ debited' = [k \in Prefixes |-> debited[k] + (total - spent)]
       /\ spent' = total
       /\ events' = events \cup finished

Settle(watermark, final) ==
    /\ ~down /\ ~closed /\ epoch = 1
    /\ spent <= Cardinality(finished) /\ Cardinality(finished) <= watermark
    /\ authorized <= watermark /\ watermark <= Granted
    /\ Charge
    /\ authorized' = watermark /\ seq' = seq + 1
    /\ drained' = final /\ unresolved' = IF final THEN Open ELSE {}
    /\ IF final THEN Release ELSE UNCHANGED <<used, outstanding, claimUsed, closed>>
    /\ UNCHANGED <<claim, epoch>>

\* The broker can batch authorizations by one or two units. With MESH-10
\* zero fallback only an acknowledged watermark permits offline admission.
Admit ==
    /\ ~closed /\ Allocated < Granted
    /\ IF Allocated < authorized THEN UNCHANGED ledger
       ELSE \E step \in 1..2 : Settle(Min(Granted, Allocated + step), FALSE)
    /\ recorded' = recorded \cup {Allocated + 1}
    /\ UNCHANGED <<dispatched, finished, outage>>

Dispatch(id) ==
    /\ id \in recorded \ dispatched
    /\ dispatched' = dispatched \cup {id}
    /\ UNCHANGED <<recorded, finished, ledger, outage>>

Complete(id) ==
    /\ id \in dispatched \ finished
    /\ finished' = finished \cup {id}
    /\ UNCHANGED <<recorded, dispatched, ledger, outage>>

Flush ==
    /\ finished # events
    /\ Settle(authorized, FALSE)
    /\ UNCHANGED <<outbox, outage>>

Drain ==
    /\ holder # 0
    /\ Settle(authorized, TRUE)
    /\ UNCHANGED <<outbox, outage>>

\* Expiry fences an open lease. An explicit fence can also follow drain.
Fence ==
    /\ ~down /\ holder # 0 /\ epoch = 1
    /\ epoch' = epoch + 1
    /\ IF closed THEN UNCHANGED <<used, outstanding, claimUsed, closed>> ELSE Release
    /\ UNCHANGED <<claim, debited, authorized, spent, seq, drained, unresolved,
                   events, outbox, outage>>

\* All journal entries carry epoch 1. On a stale epoch settleAt commits
\* the usage before reporting fenced. Only a matching final settlement
\* removes resolved IDs from the ledger's unresolved_attempt_ids.
Recover ==
    /\ ~down /\ closed /\ finished # {}
    /\ Charge
    /\ unresolved' = IF epoch = 1 THEN unresolved \ finished ELSE unresolved
    /\ seq' = IF epoch = 1 /\ finished # events THEN seq + 1 ELSE seq
    /\ UNCHANGED <<used, outstanding, claimUsed, claim, authorized, epoch,
                   closed, drained, outbox, outage>>

ToggleOutage ==
    /\ down' = ~down
    /\ outageLimit' = IF down THEN 0 ELSE authorized
    /\ UNCHANGED <<blocked, ledger, outbox>>

BlockAdmission ==
    /\ down /\ ~closed /\ 0 < Allocated /\ Allocated = authorized /\ Allocated < Granted
    /\ blocked' = TRUE
    /\ UNCHANGED <<down, outageLimit, ledger, outbox>>

Step ==
    \/ \E p \in Pods : Reserve(p) \/ RejectOtherHolder(p)
    \/ Admit
    \/ \E id \in Ids : Dispatch(id) \/ Complete(id)
    \/ Flush \/ Drain \/ Fence \/ Recover
    \/ ToggleOutage \/ BlockAdmission

Next ==
    /\ Step
    /\ UNCHANGED funded
    /\ regressed' = (spent' < spent \/ authorized' < authorized \/ seq' < seq)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ funded \in [Prefixes -> 1..4] /\ used \in [Prefixes -> 0..4]
    /\ outstanding \in [Prefixes -> 0..4] /\ debited \in [Prefixes -> 0..4]
    /\ holder \in 0..2 /\ grants \in [Pods -> 0..2] /\ claimUsed \in 0..4
    /\ authorized \in 0..2 /\ spent \in 0..2 /\ seq \in 0..5 /\ epoch \in 1..2
    /\ recorded \subseteq Ids /\ dispatched \subseteq Ids /\ finished \subseteq Ids
    /\ events \subseteq Ids /\ unresolved \subseteq Ids
    /\ closed \in BOOLEAN /\ drained \in BOOLEAN /\ conflict \in BOOLEAN
    /\ down \in BOOLEAN /\ blocked \in BOOLEAN /\ outageLimit \in 0..2
    /\ regressed \in BOOLEAN

AncestorConservation ==
    \A k \in Prefixes :
        /\ used[k] <= funded[k] /\ debited[k] = spent /\ debited[k] <= used[k]
        /\ used[k] = (IF closed THEN authorized ELSE Granted)
        /\ outstanding[k] = (IF closed THEN 0 ELSE Granted)

SingleJtiCapRespected ==
    /\ claimUsed <= JtiCap /\ spent <= claimUsed
    /\ claimUsed = (IF closed THEN authorized ELSE Granted)
    /\ \A p \in Pods : grants[p] > 0 => holder = p

MonotonicWatermarks == ~regressed /\ spent <= authorized /\ authorized <= Granted
ZeroOutageOverspend == down => (Allocated <= outageLimit /\ authorized = outageLimit)

NoUnaccountedDispatch ==
    /\ dispatched \subseteq recorded /\ finished \subseteq dispatched
    /\ events \subseteq finished /\ spent = Cardinality(events)
    /\ spent + Cardinality(recorded \ events) <= authorized
    /\ unresolved \subseteq recorded
    /\ drained => (recorded \ events) \subseteq unresolved
    /\ (drained /\ epoch = 1) => unresolved = recorded \ events

\* A stale debit for an ID held at drain, after two pods contested the
\* claim and the broker rejected an unfunded call during an outage.
NoFencedRecovery ==
    ~(conflict /\ blocked /\ drained /\ epoch = 2 /\ spent > 0 /\ (events \cap unresolved) # {})
=============================================================================
