-------------------------- MODULE stdio_transport --------------------------
(***************************************************************************)
(* The stdio transport of t3-ate-acp (../transport.go, ../server.go).      *)
(*                                                                         *)
(* One reader takes the client's frames. It answers local requests, stops  *)
(* prompts for a cancel, and puts each call of a session behind the calls  *)
(* before it. A call waits for the bridge, which may never answer. All     *)
(* output goes through one outbox to one writer, and the client may stop   *)
(* reading stdout for ever. A running prompt can also ask the client, for  *)
(* the MCP tools of T3 Code, and the client may never answer. README.md    *)
(* lists the assumptions.                                                  *)
(*                                                                         *)
(* The model has no fairness. "Never stuck" is a state predicate: while    *)
(* something waits, a step that ends the wait is enabled, and that step    *)
(* needs neither the bridge nor the client.                                *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS
    MaxUpdates,  \* updates that the prompt can stream
    UpdateRoom,  \* a stream waits while the outbox holds this many frames
    Bug          \* "none" or a broken protocol in TransportBugs

TransportBugs == {
    "none",
    "bridge_call_on_reader",
    "reader_writes",
    "reply_to_notification",
    "reply_to_answer",
    "prompt_waits_for_client",
    "cancel_misses_waiting_prompt",
    "replies_overtake_updates",
    "eof_waits_for_turn",
    "exit_waits_for_stdout"
}

ASSUME Bug \in TransportBugs
ASSUME MaxUpdates \in Nat /\ UpdateRoom \in Nat \ {0}

\* The frames of the client. "init" needs no bridge. "load" and "prompt" are
\* calls of one session. "cancel" stops that session's prompt. "note" is a
\* request method without an ID. "answer" is the response to an "ask".
Requests == {"init", "load", "prompt"}
Frames == Requests \cup {"cancel", "note", "answer"}

VARIABLES
    unsent,   \* frames that the client can still send, each once
    stdin,    \* the sent frame that the reader did not take, or "empty"
    eof,      \* the client closed stdin
    term,     \* SIGTERM arrived
    blocked,  \* the client does not read stdout any more
    reader,   \* "free", or the request that holds the reader
    waiting,  \* calls of the session behind another call, oldest first
    call,     \* [Requests -> "none", "waiting", "running", "answered"]
    stopped,  \* the client stopped the prompt: a cancel after it, or EOF
    ended,    \* the prompt's context ended
    updates,  \* count of updates that the prompt streamed
    asked,    \* the request of the prompt to the client: "none", "pending", "done"
    outbox,   \* frames for stdout, oldest first: "update", "ask" or the answered frame
    replies,  \* [Frames -> count of replies]
    late,     \* stdout got an update after the reply to its prompt
    phase     \* "serve", "drain" (after EOF), "stop" or "exited"

vars == <<unsent, stdin, eof, term, blocked, reader, waiting, call, stopped,
          ended, updates, asked, outbox, replies, late, phase>>

client == <<unsent, eof, term, blocked>>

TypeOK ==
    /\ unsent \subseteq Frames
    /\ stdin \in {"empty"} \cup Frames
    /\ {eof, term, blocked, stopped, ended, late} \subseteq BOOLEAN
    /\ reader \in {"free"} \cup Requests
    /\ waiting \in Seq({"load", "prompt"})
    /\ call \in [Requests -> {"none", "waiting", "running", "answered"}]
    /\ updates \in 0..MaxUpdates
    /\ asked \in {"none", "pending", "done"}
    /\ outbox \in Seq({"update", "ask", "note", "answer"} \cup Requests)
    /\ replies \in [Frames -> 0..2]
    /\ phase \in {"serve", "drain", "stop", "exited"}

Init ==
    /\ unsent = Frames
    /\ stdin = "empty"
    /\ eof = FALSE
    /\ term = FALSE
    /\ blocked = FALSE
    /\ reader = "free"
    /\ waiting = <<>>
    /\ call = [r \in Requests |-> "none"]
    /\ stopped = FALSE
    /\ ended = FALSE
    /\ updates = 0
    /\ asked = "none"
    /\ outbox = <<>>
    /\ replies = [f \in Frames |-> 0]
    /\ late = FALSE
    /\ phase = "serve"

-----------------------------------------------------------------------------
(* The client and the signal. None of these steps has to happen. *)

\* One frame in the pipe is enough: the frames behind it change nothing.
\* The client answers a request that it read, also after the prompt ended.
Send(f) ==
    /\ f \in unsent
    /\ f = "answer" =>
        asked = "pending" /\ \A i \in 1..Len(outbox) : outbox[i] # "ask"
    /\ ~eof
    /\ stdin = "empty"
    /\ unsent' = unsent \ {f}
    /\ stdin' = f
    /\ UNCHANGED <<eof, term, blocked, reader, waiting, call, stopped, ended,
                   updates, outbox, replies, asked, late, phase>>

CloseStdin ==
    /\ ~eof
    /\ eof' = TRUE
    /\ UNCHANGED <<unsent, stdin, term, blocked, reader, waiting, call,
                   stopped, ended, updates, outbox, replies, asked, late,
                   phase>>

Terminate ==
    /\ ~term
    /\ term' = TRUE
    /\ UNCHANGED <<unsent, stdin, eof, blocked, reader, waiting, call,
                   stopped, ended, updates, outbox, replies, asked, late,
                   phase>>

BlockStdout ==
    /\ ~blocked
    /\ blocked' = TRUE
    /\ UNCHANGED <<unsent, stdin, eof, term, reader, waiting, call, stopped,
                   ended, updates, outbox, replies, asked, late, phase>>

-----------------------------------------------------------------------------
(* The reader. *)

Reply(f) ==
    /\ outbox' = Append(outbox, f)
    /\ replies' = [replies EXCEPT ![f] = @ + 1]

CanRead == phase = "serve" /\ reader = "free" /\ stdin # "empty"

\* initialize, authenticate and refused frames.
\* Bug reader_writes: the reader writes to stdout itself.
ReadLocal ==
    /\ CanRead
    /\ stdin = "init"
    /\ stdin' = "empty"
    /\ call' = [call EXCEPT !["init"] = "answered"]
    /\ Reply("init")
    /\ reader' = IF Bug = "reader_writes" /\ blocked THEN "init" ELSE "free"
    /\ UNCHANGED <<client, waiting, stopped, ended, updates, asked, late,
                   phase>>

ReadNotification ==
    /\ CanRead
    /\ stdin = "note"
    /\ stdin' = "empty"
    /\ IF Bug = "reply_to_notification"
       THEN Reply("note")
       ELSE UNCHANGED <<outbox, replies>>
    /\ UNCHANGED <<client, reader, waiting, call, stopped, ended, updates,
                   asked, late, phase>>

\* The reader gives a response to the call that waits for it, and never answers
\* it. Bug reply_to_answer: the reader takes it for a request with no method.
ReadAnswer ==
    /\ CanRead
    /\ stdin = "answer"
    /\ stdin' = "empty"
    /\ asked' = "done"
    /\ IF Bug = "reply_to_answer"
       THEN Reply("answer")
       ELSE UNCHANGED <<outbox, replies>>
    /\ UNCHANGED <<client, reader, waiting, call, stopped, ended, updates,
                   late, phase>>

\* Bug bridge_call_on_reader: the reader makes the bridge calls of a load.
ReadCall ==
    /\ CanRead
    /\ stdin \in {"load", "prompt"}
    /\ stdin' = "empty"
    /\ IF Bug = "bridge_call_on_reader" /\ stdin = "load"
       THEN /\ reader' = "load"
            /\ call' = [call EXCEPT !["load"] = "running"]
            /\ UNCHANGED waiting
       ELSE /\ waiting' = Append(waiting, stdin)
            /\ call' = [call EXCEPT ![stdin] = "waiting"]
            /\ UNCHANGED reader
    /\ UNCHANGED <<client, stopped, ended, updates, outbox, replies, asked,
                   late, phase>>

\* A waiting prompt is answered at once, because the call before it may hang.
\* A running prompt loses its context.
StopPrompt ==
    CASE call["prompt"] = "waiting" /\ Bug # "cancel_misses_waiting_prompt" ->
            /\ waiting' = SelectSeq(waiting, LAMBDA c : c # "prompt")
            /\ call' = [call EXCEPT !["prompt"] = "answered"]
            /\ Reply("prompt")
            /\ stopped' = TRUE
            /\ UNCHANGED ended
      [] call["prompt"] = "waiting" /\ Bug = "cancel_misses_waiting_prompt" ->
            /\ stopped' = TRUE
            /\ UNCHANGED <<waiting, call, outbox, replies, ended>>
      [] call["prompt"] = "running" ->
            /\ stopped' = TRUE
            /\ ended' = TRUE
            /\ UNCHANGED <<waiting, call, outbox, replies>>
      [] OTHER ->
            UNCHANGED <<waiting, call, outbox, replies, stopped, ended>>

ReadCancel ==
    /\ CanRead
    /\ stdin = "cancel"
    /\ stdin' = "empty"
    /\ StopPrompt
    /\ UNCHANGED <<client, reader, updates, asked, late, phase>>

\* EOF stops every prompt. Other calls get a grace period.
ReadEOF ==
    /\ phase = "serve"
    /\ reader = "free"
    /\ stdin = "empty"
    /\ eof
    /\ phase' = "drain"
    /\ IF Bug = "eof_waits_for_turn"
       THEN UNCHANGED <<waiting, call, outbox, replies, stopped, ended>>
       ELSE StopPrompt
    /\ UNCHANGED <<client, stdin, reader, updates, asked, late>>

-----------------------------------------------------------------------------
(* The calls of the session. *)

\* The next call starts when the load before it ended. A running prompt does
\* not hold the calls behind it.
StartCall ==
    /\ waiting # <<>>
    /\ call["load"] # "running"
    /\ phase # "exited"
    /\ waiting' = Tail(waiting)
    /\ call' = [call EXCEPT ![Head(waiting)] = "running"]
    /\ UNCHANGED <<client, stdin, reader, stopped, ended, updates, outbox,
                   replies, asked, late, phase>>

\* The bridge sends an event. Without room in the outbox, the stream waits. A
\* stopped prompt closes its open tools, and these updates never wait.
StreamUpdate ==
    /\ call["prompt"] = "running"
    /\ phase # "exited"
    /\ updates < MaxUpdates
    /\ Len(outbox) < UpdateRoom \/ ended \/ phase = "stop"
    /\ updates' = updates + 1
    /\ outbox' = Append(outbox, "update")
    /\ UNCHANGED <<client, stdin, reader, waiting, call, stopped, ended,
                   replies, asked, late, phase>>

\* An event of the turn asks for a tool of the client. The stream goes on, and
\* the request does not wait for room.
AskClient ==
    /\ call["prompt"] = "running"
    /\ phase # "exited"
    /\ asked = "none"
    /\ asked' = "pending"
    /\ outbox' = Append(outbox, "ask")
    /\ UNCHANGED <<client, stdin, reader, waiting, call, stopped, ended,
                   updates, replies, late, phase>>

Finish(r) ==
    /\ call' = [call EXCEPT ![r] = "answered"]
    /\ Reply(r)
    /\ reader' = IF reader = r THEN "free" ELSE reader
    /\ UNCHANGED <<client, stdin, waiting, stopped, ended, updates, asked,
                   late, phase>>

BridgeAnswers(r) ==
    /\ call[r] = "running"
    /\ phase # "exited"
    /\ Finish(r)

\* A stopped prompt answers without the bridge and without the client.
\* Bug prompt_waits_for_client: the end of the turn waits for the "answer".
EndStoppedPrompt ==
    /\ call["prompt"] = "running"
    /\ ended
    /\ Bug = "prompt_waits_for_client" => asked # "pending"
    /\ phase # "exited"
    /\ Finish("prompt")

\* The server context ended, so each bridge call returns.
AbortCall(r) ==
    /\ call[r] = "running"
    /\ phase = "stop"
    /\ Finish(r)

-----------------------------------------------------------------------------
(* The writer. *)

Written(f) == replies[f] > 0 /\ \A i \in 1..Len(outbox) : outbox[i] # f

Without(s, i) == SubSeq(s, 1, i - 1) \o SubSeq(s, i + 1, Len(s))

\* Bug replies_overtake_updates: the writer takes replies first.
NextOut ==
    IF Bug = "replies_overtake_updates"
       /\ \E i \in 1..Len(outbox) : outbox[i] # "update"
    THEN CHOOSE i \in 1..Len(outbox) :
            /\ outbox[i] # "update"
            /\ \A j \in 1..(i - 1) : outbox[j] = "update"
    ELSE 1

WriteFrame ==
    /\ outbox # <<>>
    /\ ~blocked
    /\ phase # "exited"
    /\ outbox' = Without(outbox, NextOut)
    /\ late' = (late \/ (outbox[NextOut] = "update" /\ Written("prompt")))
    /\ reader' = IF reader = outbox[NextOut] THEN "free" ELSE reader
    /\ UNCHANGED <<client, stdin, waiting, call, stopped, ended, updates,
                   asked, replies, phase>>

-----------------------------------------------------------------------------
(* The end of Serve. *)

CallsEnded == waiting = <<>> /\ \A r \in Requests : call[r] # "running"

\* The calls ended, or the grace period is over. Bug eof_waits_for_turn: Serve
\* waits for each call.
EndGrace ==
    /\ phase = "drain"
    /\ Bug = "eof_waits_for_turn" => CallsEnded
    /\ phase' = "stop"
    /\ UNCHANGED <<client, stdin, reader, waiting, call, stopped, ended,
                   updates, outbox, replies, asked, late>>

SeeTerm ==
    /\ term
    /\ phase \in {"serve", "drain"}
    /\ reader = "free"
    /\ phase' = "stop"
    /\ UNCHANGED <<client, stdin, reader, waiting, call, stopped, ended,
                   updates, outbox, replies, asked, late>>

\* Everything is written, or the flush limit is over, which needs a client that
\* does not read (A5). Bug exit_waits_for_stdout: Serve waits for the writer.
Exit ==
    /\ phase = "stop"
    /\ \/ CallsEnded /\ outbox = <<>>
       \/ blocked /\ Bug # "exit_waits_for_stdout"
    /\ phase' = "exited"
    /\ UNCHANGED <<client, stdin, reader, waiting, call, stopped, ended,
                   updates, outbox, replies, asked, late>>

-----------------------------------------------------------------------------

ReadStep ==
    ReadLocal \/ ReadNotification \/ ReadCall \/ ReadCancel \/ ReadAnswer

\* The steps that need neither the bridge nor the client. Each one makes the
\* remaining work smaller, so an enabled step in each state means an exit.
OwnStep ==
    \/ ReadStep
    \/ ReadEOF
    \/ StartCall
    \/ EndStoppedPrompt
    \/ \E r \in Requests : AbortCall(r)
    \/ WriteFrame
    \/ EndGrace
    \/ SeeTerm
    \/ Exit

Next ==
    \/ \E f \in Frames : Send(f)
    \/ CloseStdin
    \/ Terminate
    \/ BlockStdout
    \/ StreamUpdate
    \/ AskClient
    \/ \E r \in Requests : BridgeAnswers(r)
    \/ OwnStep

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Safety invariants. *)

\* A sent frame, also a cancel, never waits for the bridge or for stdout.
ReaderNeverWaits ==
    (phase = "serve" /\ stdin # "empty") => ENABLED ReadStep

\* After a cancel or EOF, the prompt can end in each of its states.
StopEndsPrompt ==
    (/\ stopped \/ phase = "drain"
     /\ call["prompt"] \in {"waiting", "running"}
     /\ phase # "exited")
        => ENABLED EndStoppedPrompt

\* After EOF or SIGTERM the process can always go on to its exit.
ExitNeverWaits == ((eof \/ term) /\ phase # "exited") => ENABLED OwnStep

\* Each request gets one reply, and a notification or an answer gets none.
OneReply ==
    /\ \A f \in Frames \ Requests : replies[f] = 0
    /\ \A r \in Requests : replies[r] = (IF call[r] = "answered" THEN 1 ELSE 0)

\* No update of a prompt reaches the client after the reply to the prompt.
NoLateUpdate == ~late

\* A client that reads gets the reply to each request that the reader took.
NothingLost ==
    (phase = "exited" /\ ~blocked) =>
        /\ outbox = <<>>
        /\ \A r \in Requests : call[r] \in {"none", "answered"}

\* Non-vacuity witness, expected to be VIOLATED under Bug = "none": the client
\* stops a prompt that waits behind a load, and the process ends with a full
\* outbox that nobody reads.
NoExitUnderPressure ==
    ~(phase = "exited" /\ blocked /\ stopped /\ Len(outbox) > UpdateRoom)
=============================================================================
