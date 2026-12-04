----------------------------- MODULE PostgresTx -----------------------------
(***************************************************************************)
(* Pack: a PostgreSQL commit and an external RPC that must agree.          *)
(*                                                                         *)
(* One SQL transaction is atomic: a crash leaves all of its writes or      *)
(* none. A commit and an RPC are two steps, and a process can crash        *)
(* between them. The correct protocol commits the state change and a       *)
(* journal (outbox) row in one transaction. A relay sends the journal row  *)
(* with a fixed idempotency key until the receiver acknowledges it, and    *)
(* the receiver applies one key once.                                      *)
(*                                                                         *)
(* README.md lists the assumptions and the code patterns that call for     *)
(* this pack. selftest/PostgresTxSelfTest.tla model-checks it.             *)
(***************************************************************************)
\* preflight-markers: transaction, outbox, journal
EXTENDS Naturals, FiniteSets

CONSTANTS
    Ops,        \* units of work, each with one state change and one effect
    MaxSends,   \* upper bound of the finite send counter
    MaxCrashes, \* process crashes
    Bug         \* "none" or one value of TxBugs

ASSUME MaxSends \in Nat \ {0}

TxBugs == {"none", "stop_retries", "split_commit", "rpc_before_commit", "fresh_key_retry"}

VARIABLES
    dbState,    \* dbState[op]: "pending" or "done", durable
    journal,    \* journal[op]: "none", "queued" or "delivered", durable
    intent,     \* intent[op]: the process still plans to write op's journal row (memory)
    sends,      \* sends[op]: send counter, wraps after MaxSends
    wire,       \* RPC messages in flight: [op, key]
    acks,       \* acknowledgements in flight
    seenKeys,   \* idempotency keys the receiver applied
    effects,    \* effects[op]: times the receiver applied op
    crashes     \* process crashes so far

txVars == <<dbState, journal, intent, sends, wire, acks, seenKeys, effects, crashes>>

TxKeys == Ops \X (0 .. MaxSends)

TxTypeOK ==
    /\ dbState \in [Ops -> {"pending", "done"}]
    /\ journal \in [Ops -> {"none", "queued", "delivered"}]
    /\ intent \in [Ops -> BOOLEAN]
    /\ sends \in [Ops -> 0 .. MaxSends]
    /\ wire \subseteq [op : Ops, key : TxKeys]
    /\ acks \subseteq Ops
    /\ seenKeys \subseteq TxKeys
    /\ effects \in [Ops -> 0 .. MaxSends]
    /\ crashes \in 0 .. MaxCrashes

TxInit ==
    /\ dbState = [op \in Ops |-> "pending"]
    /\ journal = [op \in Ops |-> "none"]
    /\ intent = [op \in Ops |-> FALSE]
    /\ sends = [op \in Ops |-> 0]
    /\ wire = {}
    /\ acks = {}
    /\ seenKeys = {}
    /\ effects = [op \in Ops |-> 0]
    /\ crashes = 0

\* COMMIT: the state change and the journal row, in one transaction. Bug
\* split_commit commits the state change alone and keeps the journal row
\* as a plan in memory.
TxCommit(op) ==
    /\ dbState[op] = "pending"
    /\ dbState' = [dbState EXCEPT ![op] = "done"]
    /\ IF Bug = "split_commit"
       THEN /\ intent' = [intent EXCEPT ![op] = TRUE]
            /\ UNCHANGED journal
       ELSE /\ journal' = [journal EXCEPT ![op] = "queued"]
            /\ UNCHANGED intent
    /\ UNCHANGED <<sends, wire, acks, seenKeys, effects, crashes>>

\* The second transaction of a split commit writes the journal row.
TxJournalLate(op) ==
    /\ intent[op]
    /\ intent' = [intent EXCEPT ![op] = FALSE]
    /\ journal' = [journal EXCEPT ![op] = "queued"]
    /\ UNCHANGED <<dbState, sends, wire, acks, seenKeys, effects, crashes>>

\* The idempotency key of op's next send. The correct protocol stores one
\* key with the journal row. Bug fresh_key_retry makes a key for each send.
TxKey(op) == IF Bug = "fresh_key_retry" THEN <<op, sends[op] % MaxSends>> ELSE <<op, 0>>

\* The relay sends a queued journal row, again after any timeout. Bug
\* rpc_before_commit sends from the request path before the commit.
TxSend(op) ==
    /\ \/ journal[op] = "queued"
       \/ Bug = "rpc_before_commit" /\ dbState[op] = "pending"
    /\ Bug # "stop_retries" \/ sends[op] < MaxSends
    /\ sends' = [sends EXCEPT ![op] = IF @ = MaxSends THEN 0 ELSE @ + 1]
    /\ wire' = wire \cup {[op |-> op, key |-> TxKey(op)]}
    /\ UNCHANGED <<dbState, journal, intent, acks, seenKeys, effects, crashes>>

\* The receiver applies a key it did not see and acknowledges every copy.
TxReceive(m) ==
    /\ m \in wire
    /\ wire' = wire \ {m}
    /\ acks' = acks \cup {m.op}
    /\ IF m.key \in seenKeys
       THEN UNCHANGED <<seenKeys, effects>>
       ELSE /\ seenKeys' = seenKeys \cup {m.key}
            /\ effects' = [effects EXCEPT ![m.op] = @ + 1]
    /\ UNCHANGED <<dbState, journal, intent, sends, crashes>>

\* The network drops a request or an acknowledgement.
TxLoseMessage(m) ==
    /\ m \in wire
    /\ wire' = wire \ {m}
    /\ UNCHANGED <<dbState, journal, intent, sends, acks, seenKeys, effects, crashes>>

TxLoseAck(op) ==
    /\ op \in acks
    /\ acks' = acks \ {op}
    /\ UNCHANGED <<dbState, journal, intent, sends, wire, seenKeys, effects, crashes>>

\* The relay reads an acknowledgement and marks the journal row delivered.
TxAck(op) ==
    /\ op \in acks
    /\ acks' = acks \ {op}
    /\ journal' = [journal EXCEPT ![op] = IF @ = "queued" THEN "delivered" ELSE @]
    /\ UNCHANGED <<dbState, intent, sends, wire, seenKeys, effects, crashes>>

\* The process exits and loses its memory. Durable rows and messages stay.
TxCrash ==
    /\ crashes < MaxCrashes
    /\ crashes' = crashes + 1
    /\ intent' = [op \in Ops |-> FALSE]
    /\ UNCHANGED <<dbState, journal, sends, wire, acks, seenKeys, effects>>

TxNext ==
    \/ \E op \in Ops :
          \/ TxCommit(op)
          \/ TxJournalLate(op)
          \/ TxSend(op)
          \/ TxLoseAck(op)
          \/ TxAck(op)
    \/ \E m \in wire : TxReceive(m) \/ TxLoseMessage(m)
    \/ TxCrash

-----------------------------------------------------------------------------
(* Invariants *)

\* The receiver applies each op at most once, across retries.
EffectAtMostOnce == \A op \in Ops : effects[op] <= 1

\* No effect exists without its committed state change.
EffectImpliesCommitted == \A op \in Ops : effects[op] > 0 => dbState[op] = "done"

\* Safety form of "a committed op is eventually delivered": a committed op
\* has a durable journal row, or a live process still plans to write it.
\* In a violating state no process knows that the effect is owed.
CommittedHasJournal ==
    \A op \in Ops : dbState[op] = "done" => journal[op] # "none" \/ intent[op]

\* A journal row marked delivered names an effect the receiver applied.
DeliveredMeansApplied ==
    \A op \in Ops : journal[op] = "delivered" => effects[op] > 0

TxCanAdvance ==
    \A op \in Ops :
        /\ (dbState[op] = "pending" => ENABLED TxCommit(op))
        /\ (journal[op] = "queued" => ENABLED TxSend(op))
        /\ (op \in acks => ENABLED TxAck(op))

=============================================================================
