----------------------------- MODULE stream_cut -----------------------------
EXTENDS Naturals, FiniteSets

CONSTANT Bug
StreamBugs == {"read_before_write"}
ASSUME Bug \in {"none"} \cup StreamBugs

Ids == 1..2
Handles == 1..2
Scopes == {"route", "principal", "tenant"}

\* Either worker can present any grant, including the other worker's jti.
\* Grants 1 and 3 collide on handle. Actor 1 also exists in tenant 2.
Grant(e, t, r, p, h) ==
    [grantEpoch |-> e, tenant |-> t, route |-> r, principal |-> p, handle |-> h]
Grants == <<Grant(1, 1, 1, 1, 1), Grant(1, 1, 2, 1, 2),
            Grant(1, 1, 2, 2, 1), Grant(1, 2, 3, 1, 2),
            Grant(2, 1, 1, 1, 1), Grant(3, 1, 1, 1, 1)>>
Jtis == DOMAIN Grants

VARIABLES leaseAlive, leaseEpoch, tombstone, scan,
          jti, usedJtis, registered, admitted, cut, closed

control == <<leaseAlive, leaseEpoch, tombstone, scan>>
workers == <<jti, usedJtis, registered, admitted, cut, closed>>
vars == <<control, workers>>

\* Stream IDs never repeat. Keep admission history even after drop or cut.
Started == {i \in Ids : jti[i] # 0}
Opening == Started \ (admitted \cup cut \cup closed)
Forwarding == admitted \ (cut \cup closed)
Row(i) == Grants[jti[i]]
Owners(h) == {i \in registered : Row(i).handle = h}

\* Each scope targets key 1 in tenant 1. Route IDs are globally unique.
Revoked(g) ==
    \/ tombstone = "route" /\ g.route = 1
    \/ tombstone = "principal" /\ g.tenant = 1 /\ g.principal = 1
    \/ tombstone = "tenant" /\ g.tenant = 1

Init ==
    /\ leaseAlive = FALSE /\ leaseEpoch = 0
    /\ tombstone = "none" /\ scan = "none"
    /\ jti = <<0, 0>> /\ usedJtis = {}
    /\ registered = {} /\ admitted = {} /\ cut = {} /\ closed = {}

\* The listener serializes changes. Workers run between publication and scan.
\* A deadline can lapse before the listener handles a renewal or an expiry.
Lapse ==
    /\ scan = "none" /\ leaseAlive /\ leaseEpoch = 1
    /\ leaseAlive' = FALSE
    /\ UNCHANGED <<leaseEpoch, tombstone, scan, workers>>

RenewLease ==
    /\ scan = "none" /\ ~leaseAlive /\ leaseEpoch < 3
    /\ leaseEpoch' = leaseEpoch + 1 /\ scan' = "renew"
    /\ UNCHANGED <<leaseAlive, tombstone, workers>>

ExpireLease ==
    /\ scan = "none" /\ leaseEpoch > 0
    /\ leaseAlive \/ leaseEpoch = 1
    /\ leaseAlive' = FALSE /\ leaseEpoch' = leaseEpoch + 1
    /\ scan' = "expire"
    /\ UNCHANGED <<tombstone, workers>>

RevokeAndCut(scope) ==
    /\ scan = "none" /\ tombstone = "none"
    /\ tombstone' = scope /\ scan' = "revoke"
    /\ UNCHANGED <<leaseAlive, leaseEpoch, workers>>

FinishScan ==
    LET victims == IF scan = "revoke"
                   THEN {i \in registered : Revoked(Row(i))} ELSE registered
    IN /\ scan # "none"
       /\ registered' = registered \ victims /\ cut' = cut \cup victims
       /\ leaseAlive' = (leaseAlive \/ scan = "renew")
       /\ scan' = "none"
       /\ UNCHANGED <<leaseEpoch, tombstone, jti, usedJtis, admitted, closed>>

\* The grant's immutable epoch now records the worker's pre-insert read.
\* The broken worker checks authority here and delays the insert until finish.
BeginOpen(i, token) ==
    LET g == Grants[token]
    IN /\ leaseAlive /\ g.grantEpoch = leaseEpoch
       /\ token \notin usedJtis /\ Owners(g.handle) = {}
       /\ jti' = [jti EXCEPT ![i] = token]
       /\ usedJtis' = usedJtis \cup {token}
       /\ IF Bug = "read_before_write"
          THEN ~Revoked(g) /\ UNCHANGED registered
          ELSE registered' = registered \cup {i}
       /\ UNCHANGED <<control, admitted, cut, closed>>

Allowed(i) ==
    leaseAlive /\ Row(i).grantEpoch = leaseEpoch /\ ~Revoked(Row(i))

FinishAdmit(i) ==
    /\ IF Bug = "read_before_write"
       THEN /\ Owners(Row(i).handle) = {}
            /\ registered' = registered \cup {i}
       ELSE Allowed(i) /\ UNCHANGED registered
    /\ admitted' = admitted \cup {i}
    /\ UNCHANGED <<control, jti, usedJtis, cut, closed>>

\* A late drop takes only its own ID, even if a new stream owns the handle.
DropStream(i) ==
    /\ registered' = registered \ {i} /\ closed' = closed \cup {i}
    /\ UNCHANGED <<control, jti, usedJtis, admitted, cut>>

Abandon(i) ==
    /\ i \in registered /\ ~Allowed(i)
    /\ DropStream(i)

\* Evaluate the read at every state, including the gap before a scan.
LookupHandle(h) == {i \in Owners(h) : leaseAlive /\ ~Revoked(Row(i))}

Next ==
    \/ Lapse \/ RenewLease \/ ExpireLease \/ FinishScan
    \/ \E scope \in Scopes : RevokeAndCut(scope)
    \/ \E i \in Ids \ Started, token \in Jtis : BeginOpen(i, token)
    \/ \E i \in Opening : FinishAdmit(i) \/ Abandon(i)
    \/ \E i \in Started \ closed : DropStream(i)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ leaseAlive \in BOOLEAN /\ leaseEpoch \in 0..4
    /\ tombstone \in Scopes \cup {"none"}
    /\ scan \in {"none", "expire", "renew", "revoke"}
    /\ jti \in [Ids -> Jtis \cup {0}] /\ usedJtis \subseteq Jtis
    /\ registered \subseteq Started /\ admitted \subseteq Started
    /\ cut \subseteq Started /\ closed \subseteq Started
    /\ Forwarding \subseteq registered

NoZombieAfterLeaseExpiry ==
    scan \notin {"expire", "renew"} =>
        \A i \in Forwarding : Row(i).grantEpoch = leaseEpoch

NoZombieAfterRevoke ==
    scan # "revoke" => \A i \in Forwarding : ~Revoked(Row(i))

NoGrantReplay ==
    Cardinality({jti[i] : i \in admitted}) = Cardinality(admitted)

\* Compare the lookup with stream history independently of the registry.
NoStaleChargeHandle ==
    \A h \in Handles :
        LookupHandle(h) = {i \in Started \ (closed \cup cut) :
                               Row(i).handle = h /\ Allowed(i)}

UniqueActiveHandle == \A h \in Handles : Cardinality(Owners(h)) <= 1

\* Expire an admitted stream and reuse its handle under a fresh grant.
NoReopenAfterCut ==
    ~(\E old \in admitted \cap cut, new \in Forwarding :
        /\ Row(old).grantEpoch = 1 /\ Row(new).grantEpoch = 3
        /\ Row(old).handle = Row(new).handle /\ new \in LookupHandle(Row(new).handle))
=============================================================================
