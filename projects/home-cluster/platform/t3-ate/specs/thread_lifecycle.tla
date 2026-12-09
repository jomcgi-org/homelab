-------------------------- MODULE thread_lifecycle --------------------------
(***************************************************************************)
(* Thread, session, turn, and tool-settlement lifecycle for t3-ate         *)
(* (../acp/server.go, ../acp/commands.go, ../bridge/service.go).           *)
(*                                                                         *)
(* One ACP thread starts unbound with a selectable allowlisted kagent      *)
(* Agent. The first prompt lazily materializes a kagent session and binds  *)
(* its agent immutably until /ate-delete unbinds the thread and rotates    *)
(* the idempotency key. During a turn, bridge execution auto-reverts a     *)
(* crashed session before sending, tracks open tool calls, rejects         *)
(* truncated SSE streams without EventDone, and settles every open tool    *)
(* call before returning to idle. README.md lists the assumptions.         *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS
    Agents,     \* non-empty set of allowlisted kagent Agent IDs
    Tools,      \* non-empty set of tool call IDs
    MaxGen,     \* bound on materialization generations (>= 2)
    Bug         \* "none" or a broken-protocol toggle in ThreadBugs

ThreadBugs == {
    "none",
    "switch_agent_while_bound",
    "reuse_create_key_after_delete",
    "silent_truncated_stream",
    "skip_tool_settlement",
    "skip_revert_on_crash"
}

ASSUME Bug \in ThreadBugs
ASSUME Agents # {}
ASSUME Tools # {}
ASSUME MaxGen \in Nat /\ MaxGen >= 2

VARIABLES
    bound,          \* BOOLEAN: session has a materialized kagentSessionID
    agent,          \* currently selected agentID on the ACP session
    boundAgent,     \* immutable agentID of the materialized kagent session, or "none"
    createGen,      \* 1..MaxGen: current createRequestID generation
    usedKeys,       \* subset of 1..MaxGen: keys already consumed by CreateSession
    kagentState,    \* "none", "ready", "suspended", "crashed", "deleted"
    turn,           \* "idle", "creating", "streaming"
    openTools,      \* subset of Tools: in-flight tool calls without terminal status
    sawDone,        \* BOOLEAN: EventDone arrived during the current turn
    lastOutcome,    \* "none", "end_turn", "cancelled", "error"
    lastTurnSawDone \* BOOLEAN: whether the most recently finished turn saw EventDone

vars == <<bound, agent, boundAgent, createGen, usedKeys, kagentState,
          turn, openTools, sawDone, lastOutcome, lastTurnSawDone>>

TypeOK ==
    /\ bound \in BOOLEAN
    /\ agent \in Agents
    /\ boundAgent \in Agents \cup {"none"}
    /\ createGen \in 1..MaxGen
    /\ usedKeys \subseteq 1..MaxGen
    /\ kagentState \in {"none", "ready", "suspended", "crashed", "deleted"}
    /\ turn \in {"idle", "creating", "streaming"}
    /\ openTools \subseteq Tools
    /\ sawDone \in BOOLEAN
    /\ lastOutcome \in {"none", "end_turn", "cancelled", "error"}
    /\ lastTurnSawDone \in BOOLEAN

\* Initial state after handleSessionNew: unbound, lazy, idle, generation 1.
Init ==
    /\ bound = FALSE
    /\ agent \in Agents
    /\ boundAgent = "none"
    /\ createGen = 1
    /\ usedKeys = {}
    /\ kagentState = "none"
    /\ turn = "idle"
    /\ openTools = {}
    /\ sawDone = FALSE
    /\ lastOutcome = "none"
    /\ lastTurnSawDone = FALSE

\* SetAgent: session/set_model or session/set_config_option changes agentID.
\* Guarded by idle turn and unbound session (unless Bug = switch_agent_while_bound).
SetAgent(a) ==
    /\ a \in Agents
    /\ turn = "idle"
    /\ IF Bug = "switch_agent_while_bound"
       THEN TRUE
       ELSE (~bound \/ agent = a)
    /\ agent' = a
    /\ UNCHANGED <<bound, boundAgent, createGen, usedKeys, kagentState,
                   turn, openTools, sawDone, lastOutcome, lastTurnSawDone>>

\* StartCreate: first prompt on an unbound thread enters lazy materialization.
StartCreate ==
    /\ ~bound
    /\ turn = "idle"
    /\ turn' = "creating"
    /\ sawDone' = FALSE
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys, kagentState,
                   openTools, lastOutcome, lastTurnSawDone>>

\* FinishCreate: CreateThread returns a kagent session and enters streaming.
\* If createGen was already used (reused idempotency key after delete),
\* kagent returns the previously deleted session instead of creating a live one.
FinishCreate ==
    /\ turn = "creating"
    /\ bound' = TRUE
    /\ boundAgent' = agent
    /\ IF createGen \in usedKeys
       THEN /\ kagentState' = "deleted"
            /\ UNCHANGED usedKeys
       ELSE /\ kagentState' = "ready"
            /\ usedKeys' = usedKeys \cup {createGen}
    /\ turn' = "streaming"
    /\ sawDone' = FALSE
    /\ UNCHANGED <<agent, createGen, openTools, lastOutcome, lastTurnSawDone>>

\* CancelDuringCreate: session/cancel arrives right as CreateThread succeeds.
\* The server records the bound session so it is not leaked, then exits cancelled.
CancelDuringCreate ==
    /\ turn = "creating"
    /\ createGen \notin usedKeys
    /\ bound' = TRUE
    /\ boundAgent' = agent
    /\ kagentState' = "ready"
    /\ usedKeys' = usedKeys \cup {createGen}
    /\ turn' = "idle"
    /\ sawDone' = FALSE
    /\ lastOutcome' = "cancelled"
    /\ lastTurnSawDone' = FALSE
    /\ UNCHANGED <<agent, createGen, openTools>>

\* StartTurn: prompt on an already-bound live session.
\* Suspended actors wake via placement retry; crashed sessions auto-revert
\* before sending unless Bug = skip_revert_on_crash.
StartTurn ==
    /\ bound
    /\ turn = "idle"
    /\ kagentState \in {"ready", "suspended", "crashed"}
    /\ turn' = "streaming"
    /\ sawDone' = FALSE
    /\ kagentState' = IF kagentState = "crashed" /\ Bug = "skip_revert_on_crash"
                      THEN "crashed"
                      ELSE "ready"
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys,
                   openTools, lastOutcome, lastTurnSawDone>>

\* EmitToolCall: an in-flight tool call opens during streaming.
EmitToolCall(t) ==
    /\ turn = "streaming"
    /\ t \in Tools
    /\ t \notin openTools
    /\ openTools' = openTools \cup {t}
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys, kagentState,
                   turn, sawDone, lastOutcome, lastTurnSawDone>>

\* EmitToolResult: a terminal tool result closes an open tool call.
EmitToolResult(t) ==
    /\ turn = "streaming"
    /\ t \in openTools
    /\ openTools' = openTools \ {t}
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys, kagentState,
                   turn, sawDone, lastOutcome, lastTurnSawDone>>

\* ReceiveDone: SSE delivers the terminal EventDone frame.
ReceiveDone ==
    /\ turn = "streaming"
    /\ ~sawDone
    /\ sawDone' = TRUE
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys, kagentState,
                   turn, openTools, lastOutcome, lastTurnSawDone>>

\* FinishTurn: stream closes cleanly after EventDone; any still-open tool calls
\* are settled before returning to idle unless Bug = skip_tool_settlement.
FinishTurn ==
    /\ turn = "streaming"
    /\ sawDone
    /\ turn' = "idle"
    /\ openTools' = IF Bug = "skip_tool_settlement" THEN openTools ELSE {}
    /\ sawDone' = FALSE
    /\ lastOutcome' = "end_turn"
    /\ lastTurnSawDone' = TRUE
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys, kagentState>>

\* StreamTruncated: SSE hits EOF without EventDone (e.g. pod restart or proxy drop).
\* Must settle open tools and return error unless Bug = silent_truncated_stream.
StreamTruncated ==
    /\ turn = "streaming"
    /\ ~sawDone
    /\ turn' = "idle"
    /\ openTools' = IF Bug = "skip_tool_settlement" THEN openTools ELSE {}
    /\ sawDone' = FALSE
    /\ lastOutcome' = IF Bug = "silent_truncated_stream" THEN "end_turn" ELSE "error"
    /\ lastTurnSawDone' = FALSE
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys, kagentState>>

\* CancelStreamingTurn: session/cancel aborts a streaming turn and settles open tools.
CancelStreamingTurn ==
    /\ turn = "streaming"
    /\ turn' = "idle"
    /\ openTools' = IF Bug = "skip_tool_settlement" THEN openTools ELSE {}
    /\ sawDone' = FALSE
    /\ lastOutcome' = "cancelled"
    /\ lastTurnSawDone' = FALSE
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys, kagentState>>

\* SuspendActor: /ate-suspend or idle timeout suspends the Substrate actor.
SuspendActor ==
    /\ bound
    /\ turn = "idle"
    /\ kagentState = "ready"
    /\ kagentState' = "suspended"
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys,
                   turn, openTools, sawDone, lastOutcome, lastTurnSawDone>>

\* CrashActor: sandbox crash or eviction transitions an idle actor to crashed.
CrashActor ==
    /\ bound
    /\ turn = "idle"
    /\ kagentState \in {"ready", "suspended"}
    /\ kagentState' = "crashed"
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys,
                   turn, openTools, sawDone, lastOutcome, lastTurnSawDone>>

\* ManualRevert: /ate-revert recovers a crashed session from its last durable snapshot.
ManualRevert ==
    /\ bound
    /\ turn = "idle"
    /\ kagentState = "crashed"
    /\ kagentState' = "ready"
    /\ UNCHANGED <<bound, agent, boundAgent, createGen, usedKeys,
                   turn, openTools, sawDone, lastOutcome, lastTurnSawDone>>

\* DeleteSession: /ate-delete deletes the kagent session, unbinds the ACP thread,
\* and rotates createGen unless Bug = reuse_create_key_after_delete.
DeleteSession ==
    /\ bound
    /\ turn = "idle"
    /\ Bug = "reuse_create_key_after_delete" \/ createGen < MaxGen
    /\ bound' = FALSE
    /\ boundAgent' = "none"
    /\ kagentState' = "deleted"
    /\ createGen' = IF Bug = "reuse_create_key_after_delete"
                    THEN createGen
                    ELSE createGen + 1
    /\ UNCHANGED <<agent, usedKeys, turn, openTools, sawDone,
                   lastOutcome, lastTurnSawDone>>

Next ==
    \/ \E a \in Agents : SetAgent(a)
    \/ \E t \in Tools : EmitToolCall(t) \/ EmitToolResult(t)
    \/ StartCreate
    \/ FinishCreate
    \/ CancelDuringCreate
    \/ StartTurn
    \/ ReceiveDone
    \/ FinishTurn
    \/ StreamTruncated
    \/ CancelStreamingTurn
    \/ SuspendActor
    \/ CrashActor
    \/ ManualRevert
    \/ DeleteSession

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Safety invariants. *)

\* While bound to a kagent session, the ACP session's selected agent never diverges.
AgentMatchesBoundSession == bound => (agent = boundAgent)

\* No turn may stream against a deleted kagent session.
NoSendToDeletedSession == (turn = "streaming") => (kagentState # "deleted")

\* No turn may stream against a crashed kagent session without reverting first.
NoStreamingOnCrashedSession == (turn = "streaming") => (kagentState # "crashed")

\* No tool call remains open after a turn returns to idle.
NoOrphanedToolCalls == (turn = "idle") => (openTools = {})

\* A turn never reports end_turn unless SSE delivered EventDone.
NoSilentTruncatedTurn == (lastOutcome = "end_turn") => lastTurnSawDone

\* Non-vacuity witness, expected to be VIOLATED under Bug = "none":
\* the correct protocol reaches a full bind -> delete -> rotate -> re-bind -> end_turn cycle.
NoReboundAfterDelete == ~(bound /\ createGen = MaxGen /\ lastOutcome = "end_turn")
=============================================================================
