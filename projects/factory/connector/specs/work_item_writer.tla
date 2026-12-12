--------------------------- MODULE work_item_writer ---------------------------
(***************************************************************************)
(* Connector work item, run and attempt writer protocol.                   *)
(*                                                                         *)
(* An abstract model of projects/factory/connector/dispatch (engine.go,    *)
(* liveness.go) and store.MarkIssued. It checks the first row of           *)
(* docs/agents/scheduled-agents.md "Check state machines and hostile       *)
(* parsers" over two writer epochs, two runs and two kagent sessions, with *)
(* lost and delayed replies, connector restart and reassignment.           *)
(*                                                                         *)
(* A clean TLC run proves the model, not the Go code. The Go replay test   *)
(* (dispatch/writer_replay_test.go) runs the same event sequences against  *)
(* the real engine. README.md maps each action to its code.                *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
    Runs,       \* itsaplan runs on one work item (model values)
    MaxSeq,     \* attempts recorded per run
    MaxAttempts,\* attempts recorded across all runs
    Sessions,   \* kagent sessions (contexts) available to the work item
    MaxEpoch,   \* writer epochs: MaxEpoch - 1 connector takeovers
    MaxText,    \* issue text versions: MaxText - 1 edits
    NoSession,  \* model value: no session recorded or targeted
    Bug         \* "none" or one deliberately broken protocol (README.md)

Bugs == {"none", "close_on_timeout", "expiry_without_scan",
         "rerender_retry", "no_cancel_fence", "late_send"}

ASSUME Bug \in Bugs
ASSUME MaxSeq \in Nat \ {0} /\ MaxAttempts \in Nat \ {0} /\ MaxEpoch \in Nat \ {0} /\ MaxText \in Nat \ {0}
ASSUME NoSession \notin Sessions

Attempts == Runs \X (1 .. MaxSeq)
Epochs == 1 .. MaxEpoch
AttemptStates == {"none", "sending", "ambiguous", "accepted", "closed"}
RunStates == {"idle", "dispatched", "waiting", "canceling", "closed"}

VARIABLES
    epoch,      \* writer epoch in Postgres; each takeover increments it
    alive,      \* alive[e]: the process that took epoch e still runs
    sendQ,      \* sendQ[e]: attempts process e committed as issued, not yet on the wire
    wiEpoch,    \* work item epoch; each reassignment increments it
    wiSession,  \* session recorded on the work item
    runState,   \* connector run state
    att,        \* durable delivery_attempt rows
    text,       \* current issue text version in itsaplan
    net,        \* sends in flight to kagent
    replies,    \* replies in flight to the process that sent
    task,       \* task[a]: kagent task holding a's message
    taskSess,   \* taskSess[a]: that task's session
    windowOver, \* windowOver[a]: DispatchWindow elapsed since a's sent_at
    sentLog,    \* history: every <<attempt, bytes>> put on the wire
    turnLog     \* history: the send that started each task (witness only)

VARIABLES cleanup, evidence, retrying, retired, inspected, external, replaced, admissionSafe

vars == <<epoch, alive, sendQ, wiEpoch, wiSession, runState, att, text, net,
          replies, task, taskSess, windowOver, sentLog, turnLog>>

NoAttempt == [state |-> "none", wep |-> 0, sess |-> NoSession, bytes |-> 0,
              refused |-> FALSE]

TypeOK ==
    /\ epoch \in Epochs
    /\ alive \in [Epochs -> BOOLEAN]
    /\ sendQ \in [Epochs -> SUBSET Attempts]
    /\ wiEpoch \in Nat
    /\ wiSession \in Sessions \cup {NoSession}
    /\ runState \in [Runs -> RunStates]
    /\ \A a \in Attempts :
          /\ att[a].state \in AttemptStates
          /\ att[a].sess \in Sessions \cup {NoSession}
          /\ att[a].bytes \in 0 .. MaxText
          /\ att[a].refused \in BOOLEAN
    /\ text \in 1 .. MaxText
    /\ task \in [Attempts -> {"none", "working", "done"}]
    /\ taskSess \in [Attempts -> Sessions \cup {NoSession}]
    /\ windowOver \in [Attempts -> BOOLEAN]
    /\ \A t \in turnLog : t.id \in Attempts /\ t.ep \in Epochs /\ t.afterClose \in BOOLEAN

Init ==
    /\ cleanup = [c \in Epochs |-> "absent"]
    /\ evidence = {}
    /\ retired = {}
    /\ inspected = {}
    /\ admissionSafe = TRUE
    /\ replaced = {}
    /\ external = [c \in Epochs |-> "absent"]
    /\ retrying = {}
    /\ epoch = 1
    /\ alive = [e \in Epochs |-> e = 1]
    /\ sendQ = [e \in Epochs |-> {}]
    /\ wiEpoch = 1
    /\ wiSession = NoSession
    /\ runState = [r \in Runs |-> "idle"]
    /\ att = [a \in Attempts |-> NoAttempt]
    /\ text = 1
    /\ net = {}
    /\ replies = {}
    /\ task = [a \in Attempts |-> "none"]
    /\ taskSess = [a \in Attempts |-> NoSession]
    /\ windowOver = [a \in Attempts |-> FALSE]
    /\ sentLog = {}
    /\ turnLog = {}

-----------------------------------------------------------------------------
(* Helpers *)

\* Writer.Tx: the epoch check runs on the advisory lock's connection, in the
\* same transaction as the write.
Fenced(e) == alive[e] /\ epoch = e

Open(a) == att[a].state \in {"sending", "ambiguous", "accepted"}
OpenOf(r) == {a \in Attempts : a[1] = r /\ Open(a)}
Recorded(r) == {a \in Attempts : a[1] = r /\ att[a].state # "none"}
Busy(r) == runState[r] \in {"dispatched", "waiting", "canceling"}
Canceling == \E r \in Runs : runState[r] = "canceling"

Working(s) == \E b \in Attempts : task[b] = "working" /\ taskSess[b] = s
FreeSessions == {s \in Sessions : \A b \in Attempts : taskSess[b] # s}

\* Evidence that a's execution has ended or never starts. Each disjunct
\* names the code path that relies on it.
Stopped(a) ==
    \/ att[a].state = "sending"                           \* every call definitively refused
    \/ att[a].state = "accepted" /\ task[a] = "done"      \* terminal task observed
    \/ /\ att[a].state = "ambiguous"                      \* stepCancellation not_started:
       /\ windowOver[a]                                   \*   past DispatchWindow and a
       /\ task[a] = "none"                                \*   complete scan finds no task
    \/ Bug = "expiry_without_scan"
          /\ att[a].state = "ambiguous" /\ windowOver[a]
    \/ Bug = "close_on_timeout" /\ att[a].state = "ambiguous"

\* Another run on the work item had a turn and closed: a's run replaced a
\* superseded run.
SupersededClosed(a) ==
    \E q \in Runs :
        /\ q # a[1]
        /\ runState[q] = "closed"
        /\ \E b \in Attempts : b[1] = q /\ task[b] # "none"

\* The witness record of a task that message m started: the epoch of the
\* process that sent m, and whether the superseded run had closed by then.
TurnOf(m) == [id |-> m.id, ep |-> m.to, afterClose |-> m.afterClose]

\* A closed attempt stops recording a session; a finished turn keeps it.
SessionAfterClose(a) ==
    IF att[a].wep # wiEpoch THEN wiSession
    ELSE IF att[a].state = "accepted" THEN wiSession
    ELSE NoSession

-----------------------------------------------------------------------------
(* Connector actions. Each runs in process e and commits under its epoch. *)

\* HandleClaim. A claim while another run is busy is a reassignment: the
\* work item epoch advances, the busy run gets a cancellation and the new
\* run waits for it.
Claim(e, r) ==
    /\ Fenced(e)
    /\ runState[r] = "idle"
    /\ IF \E q \in Runs : q # r /\ Busy(q)
       THEN /\ wiEpoch' = wiEpoch + 1
            /\ runState' = [q \in Runs |->
                  IF q = r THEN (IF Bug = "no_cancel_fence" THEN "dispatched" ELSE "waiting")
                  ELSE IF runState[q] \in {"dispatched", "waiting"} THEN "canceling"
                  ELSE runState[q]]
       ELSE /\ runState' = [runState EXCEPT ![r] = "dispatched"]
            /\ UNCHANGED wiEpoch
    /\ UNCHANGED <<epoch, alive, sendQ, wiSession, att, text, net, replies,
                   task, taskSess, windowOver, sentLog, turnLog>>

\* recordNext: record the next attempt, message ID and bytes before any send.
\* It continues in the recorded session, or opens a new one.
RecordNext(e, r) ==
    /\ Fenced(e)
    /\ runState[r] = "dispatched"
    /\ OpenOf(r) = {}
    /\ Cardinality(Recorded(r)) < MaxSeq
    /\ Cardinality({a \in Attempts : att[a].state # "none"}) < MaxAttempts
    /\ LET a == <<r, Cardinality(Recorded(r)) + 1>>
       IN att' = [att EXCEPT ![a] = [state |-> "sending", wep |-> wiEpoch,
                                     sess |-> wiSession, bytes |-> text,
                                     refused |-> FALSE]]
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, runState, text,
                   net, replies, task, taskSess, windowOver, sentLog, turnLog>>

\* store.MarkIssued: sending -> ambiguous under the epoch, the work item
\* epoch and no pending cancellation, committed before the call. sent_at
\* is the clock just before this commit; the send deadline and
\* DispatchWindow both count from it.
Issue(e, a) ==
    /\ Fenced(e)
    /\ att[a].state = "sending"
    /\ runState[a[1]] = "dispatched"
    /\ att[a].wep = wiEpoch
    /\ Bug = "no_cancel_fence" \/ ~Canceling
    /\ att' = [att EXCEPT ![a].state = "ambiguous"]
    /\ windowOver' = [windowOver EXCEPT ![a] = FALSE]
    /\ sendQ' = [sendQ EXCEPT ![e] = @ \cup {a}]
    /\ UNCHANGED <<epoch, alive, wiEpoch, wiSession, runState, text, net,
                   replies, task, taskSess, sentLog, turnLog>>

\* tasks.Send after the commit. Not fenced: a process that lost the lock
\* can still be inside this call. It can also stall (GC, a paused pod)
\* for any time before the request leaves; SendDeadline bounds that.
Wire(e, a) ==
    /\ alive[e]
    /\ a \in sendQ[e]
    /\ LET bytes == IF Bug = "rerender_retry" /\ att[a].refused
                    THEN text ELSE att[a].bytes
       IN /\ net' = net \cup {[id |-> a, bytes |-> bytes, sess |-> att[a].sess, to |-> e,
                                afterClose |-> SupersededClosed(a)]}
          /\ sentLog' = sentLog \cup {<<a, bytes>>}
    /\ sendQ' = [sendQ EXCEPT ![e] = @ \ {a}]
    /\ UNCHANGED <<epoch, alive, wiEpoch, wiSession, runState, att, text,
                   replies, task, taskSess, windowOver, turnLog>>

\* The sender reads kagent's answer: attach on acceptance (attach, in a
\* fenced Writer.Tx), back to sending on a definitive refusal
\* (MarkNotAccepted). MarkNotAccepted is not fenced: a process that lost
\* the lock still records kagent's refusal of its own message.
HandleReply(e, rep) ==
    /\ alive[e]
    /\ rep.ok => Fenced(e)
    /\ rep \in replies
    /\ rep.to = e
    /\ replies' = replies \ {rep}
    /\ IF att[rep.id].state # "ambiguous" THEN UNCHANGED <<att, wiSession>>
       ELSE IF rep.ok
       THEN /\ att' = [att EXCEPT ![rep.id].state = "accepted", ![rep.id].sess = rep.sess]
            /\ wiSession' = IF att[rep.id].wep = wiEpoch THEN rep.sess ELSE wiSession
       ELSE /\ att' = [att EXCEPT ![rep.id].state = "sending", ![rep.id].refused = TRUE]
            /\ UNCHANGED wiSession
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, runState, text, net, task,
                   taskSess, windowOver, sentLog, turnLog>>

\* unresolved: a read-only lookup by message ID adopts the original task.
Reconcile(e, a) ==
    /\ Fenced(e)
    /\ att[a].state = "ambiguous"
    /\ task[a] # "none"
    /\ att' = [att EXCEPT ![a].state = "accepted", ![a].sess = taskSess[a]]
    /\ wiSession' = IF att[a].wep = wiEpoch THEN taskSess[a] ELSE wiSession
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, runState, text, net, replies,
                   task, taskSess, windowOver, sentLog, turnLog>>

\* The run's open attempt ends: a finished turn, a refusal budget spent, or
\* a send that DispatchWindow and a task scan prove never started. The run
\* may record another.
CloseAttempt(e, a) ==
    /\ Fenced(e)
    /\ runState[a[1]] = "dispatched"
    /\ Open(a)
    /\ Stopped(a)
    /\ att' = [att EXCEPT ![a].state = "closed"]
    /\ wiSession' = SessionAfterClose(a)
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, runState, text, net, replies,
                   task, taskSess, windowOver, sentLog, turnLog>>

\* confirmCancel: the superseded run closes once its attempt has stopped.
ConfirmCancel(e, r) ==
    /\ Fenced(e)
    /\ runState[r] = "canceling"
    /\ \A a \in OpenOf(r) : Stopped(a)
    /\ att' = [a \in Attempts |->
                 IF a \in OpenOf(r) THEN [att[a] EXCEPT !.state = "closed"] ELSE att[a]]
    /\ runState' = [runState EXCEPT ![r] = "closed"]
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, text, net, replies,
                   task, taskSess, windowOver, sentLog, turnLog>>

\* A waiting run continues once no cancellation is pending.
Resume(e, r) ==
    /\ Fenced(e)
    /\ runState[r] = "waiting"
    /\ ~Canceling
    /\ runState' = [runState EXCEPT ![r] = "dispatched"]
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, att, text, net,
                   replies, task, taskSess, windowOver, sentLog, turnLog>>

-----------------------------------------------------------------------------
(* Environment: kagent, the network, time, restarts and itsaplan edits. *)

\* kagent saves a message. An initial message opens a new session; a
\* message ID it already holds returns the same task; a busy session
\* refuses a new task (one non-quiescent task per session).
Deliver(m) ==
    /\ m \in net
    /\ net' = net \ {m}
    /\ \/ /\ task[m.id] # "none"
          /\ replies' = replies \cup {[id |-> m.id, ok |-> TRUE, sess |-> taskSess[m.id], to |-> m.to]}
          /\ UNCHANGED <<task, taskSess, turnLog>>
       \/ /\ task[m.id] = "none"
          /\ m.sess = NoSession
          /\ \E s \in FreeSessions :
                /\ task' = [task EXCEPT ![m.id] = "working"]
                /\ taskSess' = [taskSess EXCEPT ![m.id] = s]
                /\ replies' = replies \cup {[id |-> m.id, ok |-> TRUE, sess |-> s, to |-> m.to]}
                /\ turnLog' = turnLog \cup {TurnOf(m)}
       \/ /\ task[m.id] = "none"
          /\ m.sess # NoSession
          /\ Working(m.sess)
          /\ replies' = replies \cup {[id |-> m.id, ok |-> FALSE, sess |-> m.sess, to |-> m.to]}
          /\ UNCHANGED <<task, taskSess, turnLog>>
       \/ /\ task[m.id] = "none"
          /\ m.sess # NoSession
          /\ ~Working(m.sess)
          /\ task' = [task EXCEPT ![m.id] = "working"]
          /\ taskSess' = [taskSess EXCEPT ![m.id] = m.sess]
          /\ replies' = replies \cup {[id |-> m.id, ok |-> TRUE, sess |-> m.sess, to |-> m.to]}
          /\ turnLog' = turnLog \cup {TurnOf(m)}
       \* No worker capacity, or a session that refuses every send until
       \* RevertSession: KAGENT_SEND_NOT_ACCEPTED saves no task.
       \/ /\ task[m.id] = "none"
          /\ replies' = replies \cup {[id |-> m.id, ok |-> FALSE, sess |-> m.sess, to |-> m.to]}
          /\ UNCHANGED <<task, taskSess, turnLog>>
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, runState, att,
                   text, windowOver, sentLog>>

\* The turn ends, on its own or after CancelTask or a forced delete.
Finish(a) ==
    /\ task[a] = "working"
    /\ task' = [task EXCEPT ![a] = "done"]
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, runState, att,
                   text, net, replies, taskSess, windowOver, sentLog, turnLog>>

\* A reply times out or the connection resets.
LoseReply(rep) ==
    /\ rep \in replies
    /\ replies' = replies \ {rep}
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, runState, att,
                   text, net, task, taskSess, windowOver, sentLog, turnLog>>

Queued(a) == \E e \in Epochs : a \in sendQ[e]

\* The send deadline (sent_at + CoderSendTimeout) passes. Every call for a
\* that has not reached kagent fails as ambiguous and sends nothing, in
\* every process: the deadline is a fixed time on the request's context.
\* Bug late_send has no such deadline, so a stalled call can still send.
SendDeadline(a) ==
    /\ Bug # "late_send"
    /\ att[a].state = "ambiguous"
    /\ Queued(a)
    /\ sendQ' = [e \in Epochs |-> sendQ[e] \ {a}]
    /\ UNCHANGED <<epoch, alive, wiEpoch, wiSession, runState, att, text,
                   net, replies, task, taskSess, windowOver, sentLog, turnLog>>

\* Timing assumption T1: DispatchWindow after sent_at, every copy of a
\* that reached kagent before the send deadline has had its dispatch
\* reservation end: it is a saved task or is never saved. The window is
\* longer than the send timeout, so no call is still queued (except in
\* bug late_send).
WindowElapse(a) ==
    /\ att[a].state = "ambiguous"
    /\ ~windowOver[a]
    /\ Bug = "late_send" \/ ~Queued(a)
    /\ windowOver' = [windowOver EXCEPT ![a] = TRUE]
    /\ net' = {m \in net : m.id # a}
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, runState, att,
                   text, replies, task, taskSess, sentLog, turnLog>>

\* A new connector process takes the advisory lock. The old process can
\* keep running until it observes the lost lock.
Takeover ==
    /\ epoch < MaxEpoch
    /\ epoch' = epoch + 1
    /\ alive' = [alive EXCEPT ![epoch + 1] = TRUE]
    /\ UNCHANGED <<sendQ, wiEpoch, wiSession, runState, att, text, net,
                   replies, task, taskSess, windowOver, sentLog, turnLog>>

\* A process exits and loses its memory.
Crash(e) ==
    /\ alive[e]
    /\ alive' = [alive EXCEPT ![e] = FALSE]
    /\ sendQ' = [sendQ EXCEPT ![e] = {}]
    /\ UNCHANGED <<epoch, wiEpoch, wiSession, runState, att, text, net,
                   replies, task, taskSess, windowOver, sentLog, turnLog>>

\* Someone edits the issue in itsaplan.
EditIssue ==
    /\ text < MaxText
    /\ text' = text + 1
    /\ UNCHANGED <<epoch, alive, sendQ, wiEpoch, wiSession, runState, att,
                   net, replies, task, taskSess, windowOver, sentLog, turnLog>>

WriterNext ==
    \/ \E e \in Epochs :
          \/ \E r \in Runs : Claim(e, r) \/ RecordNext(e, r) \/ ConfirmCancel(e, r) \/ Resume(e, r)
          \/ \E a \in Attempts : Issue(e, a) \/ Wire(e, a) \/ Reconcile(e, a) \/ CloseAttempt(e, a)
          \/ \E rep \in replies : HandleReply(e, rep)
          \/ Crash(e)
    \/ \E m \in net : Deliver(m)
    \/ \E a \in Attempts : Finish(a) \/ SendDeadline(a) \/ WindowElapse(a)
    \/ \E rep \in replies : LoseReply(rep)
    \/ Takeover
    \/ EditIssue

allVars == <<vars, cleanup, evidence, retrying, retired, inspected, external, replaced, admissionSafe>>
Next == WriterNext /\ UNCHANGED <<cleanup, evidence, retrying, retired, inspected, external, replaced, admissionSafe>>
Spec == Init /\ [][Next]_allVars

\* Runs and sessions are interchangeable model values. Symmetry is sound
\* for these safety invariants; no config checks liveness.
Symmetry == Permutations(Runs) \cup Permutations(Sessions)

\* The safety configs fingerprint states without the witness-only history
\* (turnLog and each message's afterClose). Neither field enables or
\* changes any action, so the view is sound for the invariants below,
\* which never read them.
SafetyView ==
    <<epoch, alive, sendQ, wiEpoch, wiSession, runState, att, text,
      {[id |-> m.id, bytes |-> m.bytes, sess |-> m.sess, to |-> m.to] : m \in net},
      replies, task, taskSess, windowOver, sentLog>>

-----------------------------------------------------------------------------
(* Invariants. README.md states each in plain English. *)

\* At most one non-quiescent writer across sessions, redelivery and epochs.
OneActiveWriter == Cardinality({a \in Attempts : task[a] = "working"}) <= 1

\* Every send has a durable attempt row committed before the call.
SendJournaled == \A s \in sentLog : att[s[1]].state # "none"

\* A retransmission keeps the attempt's message ID and bytes.
RetransmitSameBytes == \A s \in sentLog : s[2] = att[s[1]].bytes

\* A timed-out reply or an expired reservation does not prove that an
\* accepted task stopped: a closed attempt has no running task, no copy in
\* flight and no queued send.
ClosedMeansStopped ==
    \A a \in Attempts : att[a].state = "closed" =>
        /\ task[a] # "working"
        /\ \A m \in net : m.id # a
        /\ \A e \in Epochs : a \notin sendQ[e]

\* Non-vacuity witness, expected to be VIOLATED: a replacement run's send
\* started a task, and that send followed both the takeover (the process
\* of the last epoch sent it) and the superseded run's close.
NoReassignedTurnAfterTakeover ==
    ~ \E t \in turnLog : t.ep = MaxEpoch /\ t.afterClose

\* Focused probe projection. One request per caller suffices to exercise
\* the existential pending-row query across both caller identities.
CheckGuardCleanup(c) ==
    \A owner \in Epochs :
        cleanup[owner] = "absent" \/ (owner # c /\ owner \in evidence)

StartProbe(c) ==
    /\ CheckGuardCleanup(c)
    \* Observe the durable rows at dispatch, before this create overwrites its slot.
    /\ admissionSafe' = /\ cleanup[c] = "absent"
                        /\ \A o \in Epochs : cleanup[o] # "absent" => o \in evidence
    /\ c \notin retired
    /\ cleanup' = [cleanup EXCEPT ![c] = "create"]
    /\ external' = [external EXCEPT ![c] = "inFlight"]
    /\ replaced' = (replaced \ {c}) \cup {o \in evidence : cleanup[o] = "ref"}
    /\ UNCHANGED <<evidence, retrying, retired, inspected>>

SettleCreate(c) ==
    /\ external[c] = "inFlight"
    /\ external' = [external EXCEPT ![c] = "session"]
    /\ UNCHANGED <<cleanup, evidence, retrying, retired, inspected, replaced, admissionSafe>>

ResolveGuardSession(c) ==
    /\ cleanup[c] = "create"
    /\ external[c] # "inFlight"
    /\ c \notin retired
    /\ cleanup' = [cleanup EXCEPT ![c] = "session"]
    /\ UNCHANGED <<evidence, retrying, retired, inspected, external, replaced, admissionSafe>>

RecordGuardRef(c) ==
    /\ cleanup[c] = "session"
    /\ c \notin (retired \cup retrying)
    /\ cleanup' = [cleanup EXCEPT ![c] = "ref"]
    /\ external' = [external EXCEPT ![c] = "sessionAndRef"]
    /\ UNCHANGED <<evidence, retrying, retired, inspected, replaced, admissionSafe>>

RetireCaller(c) ==
    /\ cleanup[c] # "absent"
    /\ retired' = retired \cup {c}
    /\ retrying' = retrying \ {c}
    /\ UNCHANGED <<cleanup, evidence, inspected, external, replaced, admissionSafe>>

\* Controller and GitHub confirm session/runtime and ref absence after create settles.
ConfirmExternalCleanup(c) ==
    /\ c \in retired
    /\ external[c] \in {"session", "sessionAndRef"}
    /\ external' = [external EXCEPT ![c] = "absent"]
    /\ UNCHANGED <<cleanup, evidence, retrying, retired, inspected, replaced, admissionSafe>>

InspectRetirement(c) ==
    /\ c \in retired
    /\ external[c] = "absent"
    /\ inspected' = inspected \cup {c}
    /\ UNCHANGED <<cleanup, evidence, retrying, retired, external, replaced, admissionSafe>>

\* inspected represents a current row version. An owner claim invalidates it.
VerifyRetirement(c) ==
    /\ c \in inspected
    /\ evidence' = evidence \cup {c}
    /\ UNCHANGED <<cleanup, retrying, retired, inspected, external, replaced, admissionSafe>>

RetryGuardSessionCleanup(c) ==
    /\ cleanup[c] # "absent"
    /\ evidence' = evidence \ {c}
    /\ inspected' = inspected \ {c}
    /\ retired' = retired \ {c}
    /\ retrying' = retrying \cup {c}
    /\ UNCHANGED <<cleanup, external, replaced, admissionSafe>>

RecoverGuardRef(c) ==
    /\ c \in retrying
    /\ cleanup[c] = "ref"
    /\ cleanup' = [cleanup EXCEPT ![c] = "session"]
    /\ external' = [external EXCEPT ![c] = IF @ = "absent" THEN @ ELSE "session"]
    /\ UNCHANGED <<evidence, retrying, retired, inspected, replaced, admissionSafe>>

FinishGuardCleanup(c) ==
    /\ c \in retrying
    /\ cleanup[c] = "session"
    /\ cleanup' = [cleanup EXCEPT ![c] = "absent"]
    /\ external' = [external EXCEPT ![c] = "absent"]
    /\ retrying' = retrying \ {c}
    /\ UNCHANGED <<evidence, retired, inspected, replaced, admissionSafe>>

GuardNext ==
    \E c \in Epochs :
        \/ StartProbe(c)
        \/ SettleCreate(c)
        \/ ResolveGuardSession(c)
        \/ RecordGuardRef(c)
        \/ RetireCaller(c)
        \/ ConfirmExternalCleanup(c)
        \/ InspectRetirement(c)
        \/ VerifyRetirement(c)
        \/ RetryGuardSessionCleanup(c)
        \/ RecoverGuardRef(c)
        \/ FinishGuardCleanup(c)

GuardStep == GuardNext /\ UNCHANGED vars
GuardSpec == Init /\ [][GuardStep]_allVars

GuardAdmission ==
    \* Check the SQL admission decision even for callers that cannot start a probe.
    /\ \A c \in Epochs : cleanup[c] # "absent" => ~CheckGuardCleanup(c)
    /\ \A o \in evidence : o \in retired /\ external[o] = "absent"
    /\ (retrying \intersect evidence) = {}
    /\ admissionSafe

NoReplacementSweep ==
    ~ \E o \in replaced : cleanup[o] = "absent"
=============================================================================
