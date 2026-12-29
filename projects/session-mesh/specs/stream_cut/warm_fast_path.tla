--------------------------- MODULE warm_fast_path ---------------------------
EXTENDS Naturals, Sequences, FiniteSets

CONSTANT Bug
WarmBugs == {"stale_policy"}
ASSUME Bug \in {"none"} \cup WarmBugs

Ids == 1..2
Scopes == {"route", "principal"}
Pair(p) == [route |-> 1, principal |-> p]
Pairs == {Pair(1), Pair(2)}
Matches(scope, pair) ==
    IF scope = "route" THEN pair.route = 1 ELSE pair.principal = 1

Lease(e) == <<"lease", e>>
RouteUpsert(r, e) == <<"route", r, e>>
PolicyUpdate(v, pairs) == <<"policy", [ver |-> v, allowedPairs |-> pairs]>>
Tombstone(scope) == <<"tombstone", scope>>
Expire == <<"expire">>
Disconnect == <<"disconnect">>
Upsert == RouteUpsert(1, 1)
InitialPolicy == PolicyUpdate(1, Pairs)[2]
Reload == PolicyUpdate(2, {Pair(2)})
Revokes == {Tombstone(s) : s \in Scopes}
Messages == {Lease(1), Lease(2), Upsert, Reload, Expire, Disconnect} \cup Revokes

VARIABLES sent, chan, lost,
          envoyRoutes, envoyPolicy, envoyTombstones, envoyLeaseAlive, envoyLeaseEpoch,
          scan, remaining, policyCuts, warmBeforeReload,
          grant, usedJtis, epoch, cold, registered, admitted, cut, closed

wire == <<sent, chan, lost>>
snapshot == <<envoyRoutes, envoyPolicy, envoyTombstones, envoyLeaseAlive, envoyLeaseEpoch>>
scanner == <<scan, remaining, policyCuts, warmBeforeReload>>
workers == <<grant, usedJtis, epoch, cold, registered, admitted, cut, closed>>
vars == <<wire, snapshot, scanner, workers>>

\* Each slot opens once. Warm workers request different principals. Both
\* workers can present the same signed ext_authz grant for principal 1.
Started == {i \in Ids : epoch[i] # 0}
Opening == Started \ (admitted \cup cut \cup closed)
Forwarding == admitted \ (cut \cup closed)
Request(i) == IF i \in cold THEN Pair(1) ELSE Pair(i)
Handle(i) == IF i \in cold THEN 3 ELSE i
Revoked(pair) == \E t \in envoyTombstones : Matches(t.scope, pair)
DeniedAtSource(pair) ==
    \/ Reload \in sent /\ pair \notin Reload[2].allowedPairs
    \/ \E s \in Scopes : Tombstone(s) \in sent /\ Matches(s, pair)

Init ==
    /\ sent = {} /\ chan = <<>> /\ lost = FALSE
    /\ envoyRoutes = <<0>> /\ envoyPolicy = InitialPolicy /\ envoyTombstones = {}
    /\ envoyLeaseAlive = FALSE /\ envoyLeaseEpoch = 0
    /\ scan = "idle" /\ remaining = {} /\ policyCuts = {} /\ warmBeforeReload = {}
    /\ grant = [jti |-> 0, grantEpoch |-> 0, issuedAt |-> 0]
    /\ usedJtis = {} /\ epoch = <<0, 0>> /\ cold = {}
    /\ registered = {} /\ admitted = {} /\ cut = {} /\ closed = {}

\* One connection, one upsert, at most one change of each kind in either
\* order. An explicit expiry can be followed by a higher lease epoch.
Send(m) ==
    /\ ~lost /\ m \notin sent /\ Disconnect \notin sent
    /\ CASE Expire \in sent -> m = Lease(2)
         [] Lease(1) \notin sent -> m = Lease(1)
         [] Upsert \notin sent -> m = Upsert
         [] OTHER -> m \in {Reload, Expire, Disconnect}
                     \/ (m \in Revokes /\ sent \cap Revokes = {})
    /\ sent' = sent \cup {m} /\ chan' = Append(chan, m)
    /\ UNCHANGED <<lost, snapshot, scanner, workers>>

\* The deadline thread can end a lease even in the middle of a scan.
EndLease ==
    /\ envoyLeaseAlive' = FALSE
    /\ cut' = cut \cup registered /\ registered' = {}
    /\ UNCHANGED <<envoyRoutes, envoyPolicy, envoyTombstones, envoyLeaseEpoch,
                   scanner, grant, usedJtis, epoch, cold, admitted, closed>>

Lapse == envoyLeaseAlive /\ EndLease /\ UNCHANGED wire

\* A socket failure may discard commands that a FIFO disconnect would follow.
SocketLoss ==
    /\ ~lost /\ Len(chan) > 0
    /\ lost' = TRUE /\ chan' = <<>> /\ UNCHANGED sent
    /\ EndLease

ApplyLease(e) ==
    /\ envoyLeaseAlive' = TRUE /\ envoyLeaseEpoch' = e
    /\ UNCHANGED <<envoyRoutes, envoyPolicy, envoyTombstones, scanner, workers>>

ApplyRoute(r, e) ==
    /\ envoyRoutes' = [envoyRoutes EXCEPT ![r] = e]
    /\ UNCHANGED <<envoyPolicy, envoyTombstones, envoyLeaseAlive, envoyLeaseEpoch,
                   scanner, workers>>

\* Publish first. A scan can pass a slot before its worker inserts a row.
Publish(m) ==
    /\ scan' = m[1] /\ remaining' = Ids
    /\ IF m[1] = "policy"
       THEN /\ envoyPolicy' = m[2] /\ warmBeforeReload' = Forwarding \ cold
            /\ UNCHANGED envoyTombstones
       ELSE /\ envoyTombstones' = envoyTombstones \cup
                    {[scope |-> m[2], at |-> Cardinality(sent) - Len(chan) + 1]}
            /\ UNCHANGED <<envoyPolicy, warmBeforeReload>>
    /\ UNCHANGED <<envoyLeaseAlive, envoyLeaseEpoch, envoyRoutes, policyCuts, workers>>

Deliver ==
    /\ scan = "idle" /\ Len(chan) > 0
    /\ chan' = Tail(chan) /\ UNCHANGED <<sent, lost>>
    /\ LET m == Head(chan)
       IN CASE m[1] = "lease" -> ApplyLease(m[2])
            [] m[1] = "route" -> ApplyRoute(m[2], m[3])
            [] m \in {Expire, Disconnect} -> EndLease
            [] OTHER -> Publish(m)

ScanSlot(i) ==
    LET matches == IF scan = "policy" THEN Request(i) \notin envoyPolicy.allowedPairs
                   ELSE Revoked(Request(i))
        victims == IF matches THEN registered \cap {i} ELSE {}
    IN /\ remaining' = remaining \ {i}
       /\ scan' = IF remaining = {i} THEN "idle" ELSE scan
       /\ registered' = registered \ victims /\ cut' = cut \cup victims
       /\ policyCuts' = IF scan = "policy" THEN policyCuts \cup victims ELSE policyCuts
       /\ UNCHANGED <<wire, snapshot, warmBeforeReload, grant, usedJtis, epoch,
                      cold, admitted, closed>>

AdvanceControl == Deliver \/ \E i \in remaining : ScanSlot(i)

RouteHit == envoyRoutes[1] = 1
BeginWarmOpen(i) ==
    /\ envoyLeaseAlive /\ RouteHit
    /\ epoch' = [epoch EXCEPT ![i] = envoyLeaseEpoch]
    /\ IF Bug = "stale_policy"
       THEN Pair(i) \in envoyPolicy.allowedPairs /\ UNCHANGED registered
       ELSE registered' = registered \cup {i}
    /\ UNCHANGED <<wire, snapshot, scanner, grant, usedJtis, cold, admitted, cut, closed>>

Current(i) == envoyLeaseAlive /\ epoch[i] = envoyLeaseEpoch

FinishWarmAdmit(i) ==
    /\ Current(i) /\ RouteHit /\ ~Revoked(Pair(i))
    /\ IF Bug = "stale_policy"
       THEN registered' = registered \cup {i}
       ELSE /\ i \in registered /\ Pair(i) \in envoyPolicy.allowedPairs
            /\ UNCHANGED registered
    /\ admitted' = admitted \cup {i}
    /\ UNCHANGED <<wire, snapshot, scanner, grant, usedJtis, epoch, cold, cut, closed>>

\* The grant response travels separately from chan. Logical timestamps are
\* positions in BEAM's send order. A signature binds all three claims.
ExtAuthz ==
    /\ ~RouteHit /\ envoyLeaseAlive /\ grant.jti = 0
    /\ ~DeniedAtSource(Pair(1)) /\ sent \cap {Expire, Disconnect} = {}
    /\ grant' = [jti |-> 1, grantEpoch |-> 1, issuedAt |-> Cardinality(sent)]
    /\ UNCHANGED <<wire, snapshot, scanner, usedJtis, epoch, cold, registered,
                   admitted, cut, closed>>

Redeem(i) ==
    /\ grant.jti # 0 /\ grant.jti \notin usedJtis
    /\ envoyLeaseAlive /\ grant.grantEpoch = envoyLeaseEpoch
    /\ usedJtis' = usedJtis \cup {grant.jti} /\ cold' = cold \cup {i}
    /\ epoch' = [epoch EXCEPT ![i] = grant.grantEpoch]
    /\ registered' = registered \cup {i}
    /\ UNCHANGED <<wire, snapshot, scanner, grant, admitted, cut, closed>>

FinishColdAdmit(i) ==
    /\ i \in registered /\ Current(i) /\ Request(i) \in envoyPolicy.allowedPairs
    /\ ~(\E t \in envoyTombstones :
            Matches(t.scope, Request(i)) /\ grant.issuedAt <= t.at)
    /\ admitted' = admitted \cup {i}
    /\ UNCHANGED <<wire, snapshot, scanner, grant, usedJtis, epoch, cold,
                   registered, cut, closed>>

Drop(i) ==
    /\ registered' = registered \ {i} /\ closed' = closed \cup {i}
    /\ UNCHANGED <<wire, snapshot, scanner, grant, usedJtis, epoch, cold, admitted, cut>>

Next ==
    \/ \E m \in Messages : Send(m)
    \/ AdvanceControl \/ Lapse \/ SocketLoss \/ ExtAuthz
    \/ \E i \in Ids \ Started : BeginWarmOpen(i) \/ Redeem(i)
    \/ \E i \in Opening \ cold : FinishWarmAdmit(i)
    \/ \E i \in Opening \cap cold : FinishColdAdmit(i)
    \/ \E i \in registered : Drop(i)

Spec == Init /\ [][Next]_vars /\ WF_vars(AdvanceControl)

TypeOK ==
    /\ sent \subseteq Messages /\ chan \in Seq(Messages) /\ lost \in BOOLEAN
    /\ envoyRoutes \in [1..1 -> 0..1] /\ envoyPolicy \in {InitialPolicy, Reload[2]}
    /\ envoyTombstones \subseteq [scope : Scopes, at : 3..4]
    /\ envoyLeaseAlive \in BOOLEAN /\ envoyLeaseEpoch \in 0..2
    /\ scan \in {"idle", "policy", "tombstone"} /\ remaining \subseteq Ids
    /\ (scan = "idle") = (remaining = {})
    /\ policyCuts \subseteq cut /\ warmBeforeReload \subseteq admitted
    /\ grant \in [jti : 0..1, grantEpoch : 0..1, issuedAt : 0..2]
    /\ usedJtis \subseteq {1} /\ epoch \in [Ids -> 0..2] /\ cold \subseteq Started
    /\ registered \subseteq Started /\ admitted \subseteq Started
    /\ cut \subseteq Started /\ closed \subseteq Started
    /\ Forwarding \subseteq registered

NoZombieAfterAppliedTombstone ==
    scan # "tombstone" => \A i \in Forwarding : ~Revoked(Request(i))

NoZombieAfterAppliedPolicy ==
    /\ scan # "policy" => \A i \in Forwarding : Request(i) \in envoyPolicy.allowedPairs
    /\ \A i \in policyCuts : Request(i) \notin Reload[2].allowedPairs

NoZombieAfterLeaseEnd == \A i \in Forwarding : Current(i)

LookupHandle(h) ==
    {i \in registered : Handle(i) = h /\ i \in admitted /\ Current(i)
                       /\ ~Revoked(Request(i)) /\ Request(i) \in envoyPolicy.allowedPairs}

NoStaleChargeHandle ==
    \A h \in 1..3 :
        LookupHandle(h) = {i \in Forwarding : Handle(i) = h /\ envoyLeaseAlive
                             /\ epoch[i] = envoyLeaseEpoch /\ ~Revoked(Request(i))
                             /\ Request(i) \in envoyPolicy.allowedPairs}

NoGrantReplay ==
    Cardinality({grant.jti : i \in admitted \cap cold}) = Cardinality(admitted \cap cold)

\* This includes streams admitted during delivery lag. Only the FIFO reader
\* and its scan need progress. Losing the socket or lease cuts immediately.
BoundedRevocation ==
    \A i \in Ids : (i \in Forwarding /\ DeniedAtSource(Request(i))) ~> (i \notin Forwarding)

NoSelectiveWarmReload ==
    ~(warmBeforeReload = Ids /\ scan = "idle" /\ 1 \in policyCuts /\ 2 \in LookupHandle(2))
=============================================================================
