------------------------- MODULE session_lifecycle -------------------------
EXTENDS Naturals, FiniteSets

CONSTANT Bug
SessionBugs == {"no_handoff"}
ASSUME Bug \in {"none"} \cup SessionBugs

Nodes == 1..3
ActiveStates == {"attached", "parked"}
Redirects == {"superseded", "draining"}
Ids == {"old", "new"}
Hashes == 1..2
Empty == [id \in Ids |-> 0]
MaxHops == 3

\* The MESH-9 reply_token binds both durable actors across activations.
Token(id) == [ask_id |-> id, origin_actor_uid |-> 1, replier_actor_uid |-> 2]

VARIABLES state, epoch, forward, racing, pending, consumed,
          dest, hops, deliveries, firstHash, badResponse, movedPending, replayed

owners == <<state, epoch, forward, racing>>
mail == <<pending, consumed>>
call == <<dest, hops>>
history == <<deliveries, firstHash, badResponse, movedPending, replayed>>
vars == <<owners, mail, call, history>>

Active == {n \in Nodes : state[n] \in ActiveStates}
\* The external session_epoch precedes state rank and node name. Local
\* admission excludes a second candidate on the same node.
Rank(n) == IF state[n] = "attached" THEN 2 ELSE 1
Higher(a, b) ==
    \/ epoch[a] > epoch[b]
    \/ /\ epoch[a] = epoch[b]
       /\ Rank(a) > Rank(b) \/ (Rank(a) = Rank(b) /\ a > b)

\* Start just after two successful asks and one reply. Node 2 can attach
\* independently. Node 3 is a fresh destination for a planned drain.
Init ==
    /\ state = <<"attached", "stopped", "stopped">>
    /\ epoch = <<1, 0, 0>>
    /\ forward = <<0, 0, 0>> /\ racing = FALSE
    /\ pending = <<{"new"}, {}, {}>>
    /\ firstHash = [Empty EXCEPT !["old"] = 1]
    /\ consumed = <<firstHash, Empty, Empty>>
    /\ deliveries = [Empty EXCEPT !["old"] = 1]
    /\ dest = 0 /\ hops = MaxHops
    /\ badResponse = FALSE /\ movedPending = FALSE /\ replayed = FALSE

Attach(e) ==
    /\ epoch[2] = 0 /\ epoch[3] = 0
    /\ state' = [state EXCEPT ![2] = "attached"]
    /\ epoch' = [epoch EXCEPT ![2] = e]
    /\ racing' = TRUE
    /\ UNCHANGED <<forward, mail, call, history>>

Park(n) ==
    /\ state[n] = "attached"
    /\ state' = [state EXCEPT ![n] = "parked"]
    /\ UNCHANGED <<epoch, forward, racing, mail, call, history>>

Reattach(n, e) ==
    /\ e >= epoch[n]
    /\ state' = [state EXCEPT ![n] = "attached"]
    /\ epoch' = [epoch EXCEPT ![n] = e]
    /\ UNCHANGED <<forward, racing, mail, call, history>>

\* merge_snapshot keeps the target's hash and drops consumed IDs from
\* the combined pending map. forward clears both maps on the source.
Transfer(src, dst, mode) ==
    LET drop == mode = "draining" /\ Bug = "no_handoff"
        hashes == [id \in Ids |->
            IF drop \/ consumed[dst][id] # 0
            THEN consumed[dst][id] ELSE consumed[src][id]]
        asks == IF drop THEN pending[dst] ELSE pending[dst] \cup pending[src]
        adopted == IF mode = "draining" THEN state[src] ELSE state[dst]
    IN /\ state' = [state EXCEPT ![src] = mode, ![dst] = adopted]
       /\ forward' = [forward EXCEPT ![src] = dst]
       /\ consumed' = [consumed EXCEPT ![src] = Empty, ![dst] = hashes]
       /\ pending' = [pending EXCEPT ![src] = {},
                          ![dst] = {id \in asks : hashes[id] = 0}]
       /\ racing' = FALSE
       /\ UNCHANGED <<call, deliveries, firstHash, badResponse, replayed>>

Elect(src, dst) ==
    /\ racing /\ Higher(dst, src)
    /\ Transfer(src, dst, "superseded")
    /\ UNCHANGED <<epoch, movedPending>>

\* Freeze through adoption. A failed adoption leaves the source unchanged.
Drain(src) ==
    /\ ~racing /\ epoch[3] = 0
    /\ Transfer(src, 3, "draining")
    /\ epoch' = [epoch EXCEPT ![3] = epoch[src]]
    /\ movedPending' = ("new" \in pending[src])

Stop(n) ==
    /\ state[n] \in Redirects
    /\ state' = [state EXCEPT ![n] = "stopped"]
    /\ forward' = [forward EXCEPT ![n] = 0]
    /\ UNCHANGED <<epoch, racing, mail, call, history>>

\* The caller can hold a stale PID across election and adoption. Zero
\* also checks the last call of a longer chain at its redirect limit.
Lookup(n) ==
    /\ dest = 0 /\ ~racing
    /\ dest' = n /\ hops' \in {0, MaxHops}
    /\ UNCHANGED <<owners, mail, history>>

Forward ==
    /\ dest \in Nodes /\ state[dest] \in Redirects /\ hops > 0
    /\ dest' = forward[dest] /\ hops' = hops - 1
    /\ UNCHANGED <<owners, mail, history>>

EndCall == dest' = 0 /\ hops' = MaxHops

NotFound ==
    /\ dest \in Nodes
    /\ state[dest] = "stopped" \/ (state[dest] \in Redirects /\ hops = 0)
    /\ EndCall
    /\ UNCHANGED <<owners, mail, history>>

\* Resolve the caller, claims and payload at consumption. Only a first
\* acceptance enqueues a message. Track delivery independently of the maps.
Reply(id, hash, origin, caller) ==
    LET token == Token(id)
        valid == origin = token.origin_actor_uid /\ caller = token.replier_actor_uid
        previous == consumed[dest][token.ask_id]
        fresh == valid /\ token.ask_id \in pending[dest] /\ previous = 0
        retry == valid /\ token.ask_id \notin pending[dest] /\ previous = hash
        status == IF fresh \/ retry THEN 200 ELSE 404
        expected == IF origin = 1 /\ caller = 2 /\ firstHash[id] \in {0, hash}
                    THEN 200 ELSE 404
    IN /\ EndCall
       /\ pending' = IF fresh THEN [pending EXCEPT ![dest] = @ \ {id}] ELSE pending
       /\ consumed' = IF fresh THEN [consumed EXCEPT ![dest][id] = hash] ELSE consumed
       /\ deliveries' = IF fresh THEN [deliveries EXCEPT ![id] = @ + 1] ELSE deliveries
       /\ firstHash' = IF fresh /\ firstHash[id] = 0
                       THEN [firstHash EXCEPT ![id] = hash] ELSE firstHash
       /\ badResponse' = (badResponse \/ status # expected)
       /\ replayed' = (replayed \/
              (movedPending /\ id = "new" /\ retry /\ status = 200 /\
               state = <<"stopped", "stopped", "parked">>))
       /\ UNCHANGED <<owners, movedPending>>

Next ==
    \/ \E e \in 1..2 : Attach(e)
    \/ \E n \in Active :
           \/ Park(n) \/ Drain(n) \/ Lookup(n)
           \/ \E e \in 1..2 : Reattach(n, e)
           \/ \E other \in Active \ {n} : Elect(n, other)
    \/ \E n \in Nodes : Stop(n)
    \/ Forward \/ NotFound
    \/ /\ dest \in Active
       /\ \E id \in Ids, hash \in Hashes, origin \in 1..2, caller \in 1..2 :
              Reply(id, hash, origin, caller)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ state \in [Nodes -> ActiveStates \cup Redirects \cup {"stopped"}]
    /\ epoch \in [Nodes -> 0..2] /\ forward \in [Nodes -> 0..3]
    /\ racing \in BOOLEAN /\ dest \in 0..3 /\ hops \in 0..MaxHops
    /\ pending \in [Nodes -> SUBSET Ids] /\ consumed \in [Nodes -> [Ids -> 0..2]]
    /\ deliveries \in [Ids -> 0..2] /\ firstHash \in [Ids -> 0..2]
    /\ badResponse \in BOOLEAN /\ movedPending \in BOOLEAN /\ replayed \in BOOLEAN

SingleOwnerWhenStable == ~racing => Cardinality(Active) = 1

NoLostPendingAskOnDrain ==
    \A id \in Ids :
        \E n \in Active :
            IF deliveries[id] = 0 THEN id \in pending[n]
            ELSE consumed[n][id] = firstHash[id] /\ id \notin pending[n]

NoDuplicateReplyDelivery == \A id \in Ids : deliveries[id] <= 1
NoMismatchAccepted == ~badResponse

NoPostDrainRetry == ~(movedPending /\ replayed /\ deliveries["new"] = 1)
=============================================================================
