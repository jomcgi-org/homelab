-------------------------- MODULE grant_lifecycle --------------------------
(***************************************************************************)
(* The life of one OAuth grant in the token broker (../broker.go).         *)
(*                                                                         *)
(* A refresh spends the grant's refresh token and gets a new one, so each  *)
(* rotation has exactly one valid token. The broker writes it to a Secret  *)
(* that other brokers and later processes read. In the model each storage  *)
(* call and provider call can fail, lose its reply or meet a crash. A      *)
(* device login and a second broker can run at the same time.              *)
(*                                                                         *)
(* A version is <<login, rotation>>. The order of versions is the order of *)
(* CompareGrantVersion (../../store/secret.go). README.md lists the        *)
(* assumptions.                                                            *)
(***************************************************************************)
EXTENDS Integers

CONSTANTS
    Brokers,        \* processes that share the Secret
    MaxLogin,       \* logins, with the first one
    MaxRotation,    \* rotations of one login
    Bug

Bugs == {
    "none",
    "rotate_unsaved",       \* rotate again while the last rotation is not durable
    "drop_unsaved",         \* forget a rotation that storage refused
    "no_writer",            \* save a refused rotation only when a request comes
    "blind_write",          \* the background writer does not compare versions
    "late_reader",          \* rotate for a caller that read the grant before the last rotation
    "rotate_winner",        \* spend the fresh token of the broker that won a race
    "latched_login",        \* never check again that a refused grant is still stored
    "login_not_retried",    \* leave a login that storage refused to an operator
    "wedged_flight",        \* a panic in the provider call keeps the flight open
    "remembered_token"      \* serve the last token without a look at storage
}

ASSUME Bug \in Bugs

None == <<0, 0>>
NoLogin == -1
Versions == (1 .. MaxLogin) \X (0 .. MaxRotation)
Newer(a, b) == a[1] > b[1] \/ (a[1] = b[1] /\ a[2] > b[2])

VARIABLES
    stored,     \* the version in the Secret
    live,       \* live[l]: the rotation of login l whose refresh token works
    dead,       \* logins that the provider revoked
    aged,       \* the stored version is due for an ordinary refresh
    pc,         \* pc[b]: the next step of the flight, or "idle"
    force,      \* force[b]: the flight must return another access token
    grant,      \* grant[b]: the version that the flight works on
    unsaved,    \* unsaved[b]: a rotation that storage did not confirm
    retry,      \* retry[b]: the rotation that the background writer holds
    refused,    \* refused[b]: the version that the provider refused
    invalid,    \* invalid[b]: the refusal was invalid_grant
    pending,    \* pending[b]: a login to save: 0, or its proposed generation
    lost,       \* ghost: a crash or a lost reply took the stored login's token
    top,        \* ghost: the newest version that was ever stored
    wasted,     \* ghost: a refresh spent the token of a grant that was not due
    stale       \* ghost: a request got a token of a replaced login

world == <<live, dead, lost>>
memory == <<unsaved, retry, refused, invalid, pending>>
ghosts == <<top, wasted, stale>>
vars == <<stored, aged, pc, force, grant, world, memory, ghosts>>

TypeOK ==
    /\ stored \in Versions /\ top \in Versions
    /\ live \in [1 .. MaxLogin -> 0 .. MaxRotation]
    /\ dead \subseteq 1 .. MaxLogin
    /\ pc \in [Brokers -> {"idle", "load", "resave", "call", "reread",
                           "confirm", "judge", "save", "wedged"}]
    /\ {aged, lost, wasted, stale} \subseteq BOOLEAN
    /\ force \in [Brokers -> BOOLEAN] /\ invalid \in [Brokers -> BOOLEAN]
    /\ \A f \in {grant, unsaved, retry, refused} :
        f \in [Brokers -> Versions \cup {None}]
    /\ pending \in [Brokers -> {NoLogin, 0} \cup 1 .. MaxLogin]

Init ==
    /\ stored = <<1, 0>> /\ top = stored
    /\ live = [l \in 1 .. MaxLogin |-> 0]
    /\ dead = {} /\ aged = FALSE
    /\ pc = [b \in Brokers |-> "idle"]
    /\ force = [b \in Brokers |-> FALSE]
    /\ grant = [b \in Brokers |-> None]
    /\ unsaved = [b \in Brokers |-> None]
    /\ retry = [b \in Brokers |-> None]
    /\ refused = [b \in Brokers |-> None]
    /\ invalid = [b \in Brokers |-> FALSE]
    /\ pending = [b \in Brokers |-> NoLogin]
    /\ lost = FALSE /\ wasted = FALSE /\ stale = FALSE

-----------------------------------------------------------------------------
(* Building blocks. *)

\* Only Load looks at force.
GoTo(b, step, v) ==
    /\ pc' = [pc EXCEPT ![b] = step]
    /\ grant' = [grant EXCEPT ![b] = v]
    /\ force' = [force EXCEPT ![b] = FALSE]

\* The flight ends and its callers get the result.
Land(b) ==
    /\ pc' = [pc EXCEPT ![b] = "idle"]
    /\ force' = [force EXCEPT ![b] = FALSE]
    /\ grant' = IF Bug = "remembered_token" THEN grant
                ELSE [grant EXCEPT ![b] = None]

\* A write with a compare: an older version never replaces a newer one.
Store(v) ==
    IF Newer(v, stored)
    THEN stored' = v /\ aged' = FALSE /\ top' = v
    ELSE UNCHANGED <<stored, aged, top>>

NoWrite == UNCHANGED <<stored, aged, top>>
Forget(f, b) == [f EXCEPT ![b] = None]

-----------------------------------------------------------------------------
(* A refresh. One flight per broker owns the grant. *)

\* A request finds the grant due, or the backend refused the access token.
\* An ordinary request can hold a copy from before the last flight.
Start(b, f) ==
    /\ pc[b] = "idle" /\ pending[b] = NoLogin
    /\ pc' = [pc EXCEPT ![b] = "load"]
    /\ force' = [force EXCEPT ![b] = f]
    /\ stale' = (stale \/ (/\ Bug = "remembered_token" /\ ~f
                           /\ grant[b] # None /\ grant[b][1] < stored[1]))
    /\ UNCHANGED <<stored, aged, grant, world, memory, top, wasted>>

\* The flight reads the Secret and decides. A rotation that storage does not
\* hold goes first: its refresh token is the only valid one.
Load(b) ==
    /\ pc[b] = "load"
    /\ LET ahead == Newer(unsaved[b], stored)
           blocked == refused[b] # None /\ ~Newer(stored, refused[b])
       IN
       /\ unsaved' = IF ahead THEN unsaved ELSE Forget(unsaved, b)
       /\ refused' = IF blocked THEN refused ELSE Forget(refused, b)
       /\ IF ahead
          THEN /\ GoTo(b, IF Bug = "rotate_unsaved" THEN "call" ELSE "resave", unsaved[b])
               /\ UNCHANGED wasted
          ELSE IF (blocked /\ ~invalid[b]) \/ (~force[b] /\ ~aged /\ Bug # "late_reader")
          THEN Land(b) /\ UNCHANGED wasted
          ELSE /\ GoTo(b, "call", stored)
               /\ wasted' = (wasted \/ (~force[b] /\ ~aged))
    /\ NoWrite
    /\ UNCHANGED <<world, retry, invalid, pending, stale>>

\* A read of the Secret fails or times out.
ReadFails(b) ==
    /\ pc[b] \in {"load", "reread"}
    /\ Land(b)
    /\ NoWrite /\ UNCHANGED <<world, memory, wasted, stale>>

\* The provider accepts the live token, spends it and makes the next one.
Spend(v) ==
    /\ v[1] \notin dead /\ v[2] = live[v[1]] /\ v[2] < MaxRotation
    /\ live' = [live EXCEPT ![v[1]] = @ + 1]

Rotate(b) ==
    /\ pc[b] \in {"call", "confirm"}
    /\ Spend(grant[b])
    /\ GoTo(b, "save", <<grant[b][1], grant[b][2] + 1>>)
    /\ NoWrite
    /\ UNCHANGED <<dead, lost, memory, wasted, stale>>

\* The provider refuses a token that was spent before, or a revoked login.
\* The broker reads the Secret again before it believes either answer.
Refuse(b) ==
    /\ pc[b] \in {"call", "confirm"}
    /\ LET l == grant[b][1] IN
       IF l \in dead THEN GoTo(b, "judge", grant[b]) /\ UNCHANGED <<refused, invalid>>
       ELSE /\ grant[b][2] # live[l]
            /\ IF pc[b] = "call"
               THEN GoTo(b, "reread", grant[b]) /\ UNCHANGED <<refused, invalid>>
               ELSE /\ Land(b)
                    /\ refused' = [refused EXCEPT ![b] = grant[b]]
                    /\ invalid' = [invalid EXCEPT ![b] = FALSE]
    /\ NoWrite
    /\ UNCHANGED <<world, unsaved, retry, pending, wasted, stale>>

\* The call fails, or its reply is lost after a rotation. Nobody has the live
\* token then, and only a login recovers the grant.
CallFails(b) ==
    /\ pc[b] \in {"call", "confirm"}
    /\ \/ UNCHANGED <<live, lost>>
       \/ Spend(grant[b]) /\ lost' = (lost \/ grant[b][1] = stored[1])
    /\ IF Bug = "wedged_flight" THEN GoTo(b, "wedged", grant[b]) ELSE Land(b)
    /\ NoWrite /\ UNCHANGED <<dead, memory, wasted, stale>>

\* After a spent token: another broker's rotation wins when it is fresh.
\* An unchanged grant gets one more call, which confirms the refusal.
Reread(b) ==
    /\ pc[b] = "reread"
    /\ IF ~Newer(stored, grant[b])
       THEN GoTo(b, "confirm", grant[b]) /\ UNCHANGED wasted
       ELSE IF ~aged /\ Bug # "rotate_winner"
       THEN Land(b) /\ UNCHANGED wasted
       ELSE GoTo(b, "confirm", stored) /\ wasted' = (wasted \/ ~aged)
    /\ NoWrite /\ UNCHANGED <<world, memory, stale>>

\* After invalid_grant: a newer stored grant wins, whatever its age.
Judge(b) ==
    /\ pc[b] = "judge"
    /\ Land(b)
    /\ \/ Newer(stored, grant[b]) /\ UNCHANGED <<refused, invalid>>
       \/ \* The Secret still holds the refused grant, or the read fails.
          /\ refused' = [refused EXCEPT ![b] = grant[b]]
          /\ invalid' = [invalid EXCEPT ![b] = TRUE]
    /\ NoWrite /\ UNCHANGED <<world, unsaved, retry, pending, wasted, stale>>

\* A status request reads the Secret again while a refusal stands.
Recheck(b) ==
    /\ refused[b] # None /\ Newer(stored, refused[b])
    /\ Bug # "latched_login" \/ ~invalid[b]
    /\ refused' = Forget(refused, b)
    /\ NoWrite
    /\ UNCHANGED <<pc, force, grant, world, unsaved, retry, invalid, pending, wasted, stale>>

-----------------------------------------------------------------------------
(* Storage of a rotation. *)

\* The write commits, or storage already holds a newer version.
Saved(b) ==
    /\ pc[b] \in {"save", "resave"}
    /\ Store(grant[b])
    /\ unsaved' = Forget(unsaved, b) /\ refused' = Forget(refused, b)
    /\ Land(b)
    /\ UNCHANGED <<world, retry, invalid, pending, wasted, stale>>

\* The write fails, or commits and loses its reply. The broker keeps the
\* rotation and gives a copy to a background writer.
SaveFails(b) ==
    /\ pc[b] \in {"save", "resave"}
    /\ NoWrite \/ Store(grant[b])
    /\ IF Bug = "drop_unsaved" \/ pc[b] = "resave" THEN UNCHANGED <<unsaved, retry>>
       ELSE /\ unsaved' = [unsaved EXCEPT ![b] = grant[b]]
            /\ retry' = IF Bug = "no_writer" THEN retry
                        ELSE [retry EXCEPT ![b] = grant[b]]
    /\ Land(b)
    /\ UNCHANGED <<world, refused, invalid, pending, wasted, stale>>

\* The background writer tries every 30 s until the version is stored or
\* replaced. A failed write changes nothing.
RetryWrite(b) ==
    /\ retry[b] # None
    /\ IF Bug = "blind_write"
       THEN /\ stored' = retry[b] /\ aged' = FALSE
            /\ top' = IF Newer(retry[b], top) THEN retry[b] ELSE top
       ELSE Store(retry[b])
    /\ retry' = Forget(retry, b)
    /\ UNCHANGED <<pc, force, grant, world, unsaved, refused, invalid, pending, wasted, stale>>

-----------------------------------------------------------------------------
(* A device login. *)

\* An operator approves a login on one broker (A3).
Approve(b) ==
    /\ stored[1] < MaxLogin /\ \A c \in Brokers : pending[c] = NoLogin
    /\ pending' = [pending EXCEPT ![b] = 0]
    /\ NoWrite
    /\ UNCHANGED <<pc, force, grant, world, unsaved, retry, refused, invalid, wasted, stale>>

\* The login waits for the flight, then proposes the generation after the
\* stored one. It keeps that generation when it tries again.
LoginSave(b) ==
    /\ pending[b] # NoLogin /\ pc[b] = "idle"
    /\ Bug # "login_not_retried" \/ pending[b] = 0
    /\ LET g == IF pending[b] = 0 THEN stored[1] + 1 ELSE pending[b] IN
       \/ /\ Store(<<g, 0>>)
          /\ pending' = [pending EXCEPT ![b] = NoLogin]
          /\ unsaved' = Forget(unsaved, b) /\ refused' = Forget(refused, b)
       \/ \* The write fails, or commits and loses its reply.
          /\ NoWrite \/ Store(<<g, 0>>)
          /\ pending' = [pending EXCEPT ![b] = g]
          /\ UNCHANGED <<unsaved, refused>>
    /\ lost' = (lost /\ stored'[1] = stored[1])
    /\ UNCHANGED <<pc, force, grant, live, dead, retry, invalid, wasted, stale>>

-----------------------------------------------------------------------------
(* The world. *)

\* The process ends. Everything in its memory is gone.
Crash(b) ==
    /\ lost' = (lost \/ \E v \in {unsaved[b], grant[b]} :
                    v[1] = stored[1] /\ Newer(v, stored))
    /\ pc' = [pc EXCEPT ![b] = "idle"] /\ force' = [force EXCEPT ![b] = FALSE]
    /\ grant' = Forget(grant, b) /\ unsaved' = Forget(unsaved, b)
    /\ retry' = Forget(retry, b) /\ refused' = Forget(refused, b)
    /\ invalid' = [invalid EXCEPT ![b] = FALSE]
    /\ pending' = [pending EXCEPT ![b] = NoLogin]
    /\ NoWrite /\ UNCHANGED <<live, dead, wasted, stale>>

\* The stored grant reaches the refresh margin or the maximum age.
Age ==
    /\ ~aged /\ aged' = TRUE
    /\ UNCHANGED <<stored, top, pc, force, grant, world, memory, wasted, stale>>

Revoke ==
    /\ stored[1] \notin dead /\ dead' = dead \cup {stored[1]}
    /\ NoWrite
    /\ UNCHANGED <<pc, force, grant, live, lost, memory, wasted, stale>>

Flight(b) ==
    \/ Load(b) \/ ReadFails(b) \/ Rotate(b) \/ Refuse(b) \/ CallFails(b)
    \/ Reread(b) \/ Judge(b) \/ Saved(b) \/ SaveFails(b)

Next ==
    \/ \E b \in Brokers :
        \/ \E f \in BOOLEAN : Start(b, f)
        \/ Flight(b) \/ Recheck(b) \/ RetryWrite(b)
        \/ Approve(b) \/ LoginSave(b) \/ Crash(b)
    \/ Age \/ Revoke

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Safety. *)

\* No write replaces a version with an older one, so a login is never undone
\* by a late rotation of the login before it.
StoredNeverGoesBack == stored = top

\* The provider gets only a refresh token that storage held. A crash can then
\* cost one rotation at most.
SpendsOnlyStoredTokens ==
    \A b \in Brokers :
        pc[b] \in {"call", "confirm"} => ~Newer(grant[b], stored)

\* The refresh token that works is in storage or in a broker's memory.
LiveTokenIsKept ==
    \/ lost \/ stored[1] \in dead
    \/ LET v == <<stored[1], live[stored[1]]>> IN
       stored = v \/ \E b \in Brokers :
            unsaved[b] = v \/ (pc[b] = "save" /\ grant[b] = v)

\* Every rotation answers a due grant or a refused access token.
NoWastedRotation == ~wasted

\* An ordinary request never gets a token of a login that storage replaced.
NoTokenOfReplacedLogin == ~stale

(* Nothing waits for ever: in each waiting state, a step of the broker that *)
(* ends the wait can run.                                                   *)

FlightEnds == \A b \in Brokers : pc[b] # "idle" => ENABLED Flight(b)

LoginEnds ==
    \A b \in Brokers : pending[b] # NoLogin /\ pc[b] = "idle" => ENABLED LoginSave(b)

RefusalEnds ==
    \A b \in Brokers :
        refused[b] # None /\ Newer(stored, refused[b]) => ENABLED Recheck(b)

RotationIsWritten ==
    \A b \in Brokers : Newer(unsaved[b], stored) => ENABLED RetryWrite(b)

-----------------------------------------------------------------------------
\* Non-vacuity witness, expected to be VIOLATED: a new login rotates while its
\* broker still writes a rotation of the login before it.
NoRecoveryAfterLogin ==
    ~(stored = <<2, 1>> /\ \E b \in Brokers : retry[b] = <<1, 1>>)
=============================================================================
