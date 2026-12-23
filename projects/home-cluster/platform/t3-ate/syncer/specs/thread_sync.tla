----------------------------- MODULE thread_sync -----------------------------
(***************************************************************************)
(* One ATE conversation and the T3 thread that mirrors it (../syncer.go).  *)
(*                                                                         *)
(* A pass of the daemon lists the sessions and actors of the bridge and    *)
(* the threads of T3. It finds the state of the thread's actor, moves the  *)
(* thread between T3's Active and Settled sections and writes the state    *)
(* into the title. The actor, the bridge and a restart of the daemon can   *)
(* step in between two calls, and the user acts between two passes or      *)
(* while a pass imports. The module asks what a pass may conclude from a   *)
(* missing row, and what the daemon must keep in its state file so that no *)
(* transition and no choice of the user is lost. README.md lists the       *)
(* assumptions.                                                            *)
(***************************************************************************)

CONSTANT Bug    \* "none" or a broken protocol in SyncBugs

SyncBugs == {
    "none",
    "absent_is_deleted",    \* a missing row counts as a deleted actor
    "title_is_proof",       \* a title that says deleted counts as the bridge's answer
    "state_is_section",     \* each actor state counts as its own section
    "title_is_record",      \* the state in the title beats the daemon's record
    "no_write_ahead",       \* the record keeps the old state while a call is open
    "late_save",            \* a moved thread has no state in the file until the pass ends
    "failure_is_applied",   \* the record takes the new state although the call failed
    "memory_only",          \* a restart forgets the record
    "import_owned_actor",   \* only the bridge's mark tells an actor of its sessions
    "import_without_list"   \* a pass without T3's list imports all the same
}

ASSUME Bug \in SyncBugs

VARIABLES
    actor,       \* state of the actor in ATE, or "unborn"
    session,     \* the bridge session that the actor runs: "none", "listed" or,
                 \* after a restart of the bridge, "forgotten"
    titles,      \* BOOLEAN: --sync-titles
    threads,     \* T3 threads of the conversation: "actor" and "session" imports
    title,       \* actor state in the title of the "actor" thread, or "user"
    override,    \* its settledOverride in T3: "none", "settled" or "active"
    record,      \* the daemon's last applied state: "none", "unsure" or a state
    known,       \* BOOLEAN: the daemon has a record of the "session" thread
    disk,        \* record in the state file
    diskKnown,   \* known in the state file
    pc,          \* next step of the pass
    row,         \* the actor's state as the pass knows it, or "missing"
    rowOwned,    \* BOOLEAN: the bridge marked the row as its own
    sawSession,  \* BOOLEAN: the bridge listed the session in this pass
    basis,       \* ghost: section that the override was last decided for
    choice,      \* ghost: what the user did since then
    met,         \* ghost: the state file held a record of the "actor" thread
    deleted      \* ghost: the user deleted a thread with a record in the file

world == <<actor, session, titles>>
thread == <<threads, title, override>>
memory == <<record, known>>
file == <<disk, diskKnown>>
pass == <<pc, row, rowOwned, sawSession>>
ghost == <<basis, choice, met, deleted>>
vars == <<world, thread, memory, file, pass, ghost>>

States == {"running", "suspending", "suspended", "crashed", "deleting", "gone"}
Overrides == {"none", "settled", "active"}

\* The part of the sidebar that a state asks for. A crash needs the user, so
\* it is not the same as a run.
Section(s) ==
    CASE s \in {"running", "suspending"} -> "active"
      [] s = "crashed" -> "crashed"
      [] s \in {"suspended", "deleting", "gone"} -> "settled"
      [] OTHER -> "none"

\* The same question as the code answers it.
CodeSection(s) == IF Bug = "state_is_section" THEN s ELSE Section(s)
WantsSettled(s) ==
    IF Bug = "state_is_section" THEN s \in {"suspended", "gone"} ELSE Section(s) = "settled"

\* The state that the thread reflects, as far as the daemon can tell. The title
\* stands in for a record that is not there.
TitleState == IF title \in States THEN title ELSE "none"
Last ==
    IF Bug = "title_is_record"
    THEN IF TitleState # "none" THEN TitleState ELSE record
    ELSE IF record # "none" THEN record
    ELSE IF titles THEN TitleState ELSE "none"

Changed(s) == Last # "none" /\ CodeSection(Last) # CodeSection(s)
NeedSettle(s) == WantsSettled(s) /\ override # "settled" /\ (override = "none" \/ Changed(s))
NeedUnsettle(s) == ~WantsSettled(s) /\ override = "settled" /\ Changed(s)
Need(s) == NeedSettle(s) \/ NeedUnsettle(s)
Target(s) == IF WantsSettled(s) THEN "settled" ELSE "active"

TypeOK ==
    /\ actor \in States \cup {"unborn"}
    /\ session \in {"none", "listed", "forgotten"}
    /\ {titles, known, diskKnown, rowOwned, sawSession, met, deleted} \subseteq BOOLEAN
    /\ threads \subseteq {"actor", "session"}
    /\ title \in States \cup {"none", "user"}
    /\ override \in Overrides
    /\ {record, disk} \subseteq States \cup {"none", "unsure"}
    /\ pc \in {"idle", "actors", "threads", "find", "apply", "call", "rename", "import"}
    /\ row \in States \cup {"missing"}
    /\ basis \in {"none", "active", "crashed", "settled"}
    /\ choice \in {"none", "cleared", "settled", "active", "either"}

\* The conversation starts while the daemon runs, or its thread is older than
\* the state file: an earlier version, T3's session picker or a lost file. An
\* earlier version could also call a live actor deleted.
Init ==
    /\ titles \in BOOLEAN
    /\ \/ /\ actor = "unborn" /\ session \in {"none", "listed"}
          /\ threads = {} /\ title = "none" /\ override = "none"
          /\ basis = "none" /\ choice = "cleared"
       \/ /\ actor \in States /\ session = "none"
          /\ threads = {"actor"} /\ title \in {actor, "gone"} /\ override \in Overrides
          /\ basis = Section(title)
          /\ choice = (IF override = "none" THEN "cleared" ELSE override)
    /\ record = "none" /\ disk = "none"
    /\ known = FALSE /\ diskKnown = FALSE
    /\ pc = "idle" /\ row = "missing" /\ rowOwned = FALSE /\ sawSession = FALSE
    /\ met = FALSE /\ deleted = FALSE

-----------------------------------------------------------------------------
(* The world. *)

\* The calls after FindActor read neither the actor nor the session. A step
\* there equals a step after the pass.
Reading == pc \in {"idle", "actors", "threads", "find"}

ActorSteps == {
    <<"unborn", "running">>, <<"running", "suspending">>, <<"running", "suspended">>,
    <<"running", "crashed">>, <<"running", "deleting">>, <<"suspending", "suspended">>,
    <<"suspending", "running">>, <<"suspending", "crashed">>, <<"suspended", "running">>,
    <<"suspended", "deleting">>, <<"crashed", "running">>, <<"crashed", "suspended">>,
    <<"crashed", "deleting">>, <<"deleting", "gone">>
}

ActorMoves ==
    /\ Reading
    /\ \E s \in States : <<actor, s>> \in ActorSteps /\ actor' = s
    /\ UNCHANGED <<session, titles, thread, memory, file, pass, ghost>>

\* The bridge keeps its sessions in memory. The actor outlives them.
BridgeRestarts ==
    /\ Reading /\ actor # "unborn" /\ session = "listed"
    /\ session' = "forgotten"
    /\ UNCHANGED <<actor, titles, thread, memory, file, pass, ghost>>

-----------------------------------------------------------------------------
(* The user, between two passes or while a pass imports (assumption A2). *)

UserTurn == pc \in {"idle", "import"}

\* The daemon never had a record of the thread, and the title says nothing. It
\* must take the override for the user's choice.
Unmet == ~met /\ Last = "none"

\* Settle or Unsettle in the sidebar. The choice binds the daemon until a pass
\* sees the actor in another section. While a failed call leaves the record
\* open, either outcome is right.
UserClicks(v) ==
    /\ UserTurn /\ "actor" \in threads /\ override # v
    /\ override' = v
    /\ choice' = IF record = "unsure" THEN "either" ELSE v
    /\ UNCHANGED <<world, threads, title, memory, file, pass, basis, met, deleted>>

\* A message to the thread: T3 clears the override.
UserWrites ==
    /\ UserTurn /\ "actor" \in threads /\ override # "none"
    /\ override' = "none"
    /\ choice' = "cleared"
    /\ UNCHANGED <<world, threads, title, memory, file, pass, basis, met, deleted>>

UserRenames ==
    /\ UserTurn /\ "actor" \in threads /\ titles /\ title # "user"
    /\ title' = "user"
    /\ UNCHANGED <<world, threads, override, memory, file, pass, ghost>>

UserDeletes(k) ==
    /\ UserTurn /\ k \in threads
    /\ threads' = threads \ {k}
    /\ deleted' = (deleted \/ IF k = "actor" THEN met ELSE diskKnown)
    /\ IF k = "actor"
       THEN title' = "none" /\ override' = "none" /\ basis' = "none" /\ choice' = "cleared"
       ELSE UNCHANGED <<title, override, basis, choice>>
    /\ UNCHANGED <<world, memory, file, pass, met>>

-----------------------------------------------------------------------------
(* One pass of the daemon. Each call to the bridge or to T3 is one step. *)

EndPass == pc' = "idle" /\ row' = "missing" /\ rowOwned' = FALSE /\ sawSession' = FALSE

\* Save writes the whole state file.
Save(r, k) == disk' = r /\ diskKnown' = k /\ met' = (met \/ r # "none")

ListSessions ==
    /\ pc = "idle"
    /\ sawSession' = (session = "listed" /\ actor # "unborn")
    /\ pc' = "actors"
    /\ UNCHANGED <<world, thread, memory, file, ghost, row, rowOwned>>

\* The row of a live actor can be missing: its atespace failed to list, or the
\* list stopped early.
ListActors ==
    /\ pc = "actors"
    /\ row' \in ({actor} \cap (States \ {"gone"})) \cup {"missing"}
    /\ rowOwned' = (row' # "missing" /\ session = "listed")
    /\ pc' = "threads"
    /\ UNCHANGED <<world, thread, memory, file, ghost, sawSession>>

\* T3's list tells which sessions have a thread. Without it the pass ends.
ListThreads ==
    /\ pc = "threads"
    /\ \/ /\ known' = (known \/ "session" \in threads)
          /\ pc' = IF "actor" \in threads THEN "find" ELSE "import"
          /\ UNCHANGED <<row, rowOwned, sawSession>>
       \/ /\ IF Bug = "import_without_list"
             THEN pc' = "import" /\ UNCHANGED <<row, rowOwned, sawSession>>
             ELSE EndPass
          /\ UNCHANGED known
    /\ UNCHANGED <<world, thread, record, file, ghost>>

\* A missing row proves nothing: one read of the actor decides. A failed read
\* leaves the thread as it is. Only the bridge's own answer, now or in an
\* earlier pass, says that the actor is gone.
WasGone == record = "gone" \/ (Bug = "title_is_proof" /\ Last = "gone")
FindActor ==
    /\ pc = "find"
    /\ record' = IF record = "none" /\ Last = "gone" THEN record ELSE Last
    /\ \/ row # "missing" /\ pc' = "apply" /\ UNCHANGED row
       \/ /\ row = "missing" /\ pc' = "apply"
          /\ row' = (IF Bug = "absent_is_deleted" \/ WasGone THEN "gone" ELSE actor)
       \/ row = "missing" /\ pc' = "import" /\ UNCHANGED row
    /\ UNCHANGED <<world, thread, known, file, ghost, rowOwned, sawSession>>

\* Ghosts of a pass that leaves the override as it is, and of a call that took
\* effect.
Kept ==
    /\ basis' = Section(row)
    /\ choice' = CASE Unmet /\ override # "none" -> override
                   [] basis # Section(row) \/ choice = "cleared" \/ record = "unsure" -> "none"
                   [] OTHER -> choice
Moved ==
    /\ basis' = Section(row)
    /\ choice' = IF basis = Section(row) /\ choice \in {"settled", "active"} THEN choice ELSE "none"

\* The state file says "unsure" while the thread moves. A crash or a failed call
\* then makes the next pass decide again.
Apply ==
    /\ pc = "apply"
    /\ IF Need(row)
       THEN /\ IF Bug = "no_write_ahead"
               THEN UNCHANGED <<record, file, met>>
               ELSE record' = "unsure" /\ Save("unsure", known)
            /\ choice' = IF basis = Section(row) THEN choice ELSE "either"
            /\ pc' = "call"
            /\ UNCHANGED basis
       ELSE /\ record' = row /\ Save(row, known)
            /\ Kept
            /\ pc' = "rename"
    /\ UNCHANGED <<world, thread, known, row, rowOwned, sawSession, deleted>>

\* thread.settle or thread.unsettle.
T3Moves ==
    /\ pc = "call"
    /\ override' = Target(row)
    /\ record' = row
    /\ IF Bug = "late_save" THEN UNCHANGED <<file, met>> ELSE Save(row, known)
    /\ Moved
    /\ pc' = "rename"
    /\ UNCHANGED <<world, threads, title, known, row, rowOwned, sawSession, deleted>>

\* T3 refuses while a run is active, or the answer is lost before or after T3
\* moved the thread.
T3Fails ==
    /\ pc = "call"
    /\ \/ UNCHANGED <<override, basis, choice>>
       \/ override' = Target(row) /\ Moved
    /\ record' = IF Bug = "failure_is_applied" THEN row ELSE record
    /\ pc' = "rename"
    /\ UNCHANGED <<world, threads, title, known, file, row, rowOwned, sawSession, met, deleted>>

RenameThread ==
    /\ pc = "rename"
    /\ \/ titles /\ title # "user" /\ title' = row
       \/ UNCHANGED title
    /\ pc' = "import"
    /\ UNCHANGED <<world, threads, override, memory, file, row, rowOwned, sawSession, ghost>>

\* A session of the bridge is imported under its own name, never under the name
\* of its actor. The actor's name tells that it runs such a session, also after
\* the bridge forgot the session (assumption A6).
WantsSession == sawSession /\ ~known
WantsActor ==
    /\ row \in States \ {"deleting", "gone"} /\ record = "none"
    /\ IF Bug = "import_owned_actor" THEN ~rowOwned ELSE session = "none"

\* The import answers, or its answer is lost after T3 made the thread. T3 has
\* at most one thread for each native session.
ImportSession ==
    /\ pc = "import" /\ WantsSession
    /\ threads' = threads \cup {"session"}
    /\ \/ known' = TRUE /\ Save(record, TRUE) /\ UNCHANGED pass
       \/ EndPass /\ UNCHANGED <<known, file, met>>
    /\ UNCHANGED <<world, title, override, record, basis, choice, deleted>>

\* When T3 already has the thread, the answer does not tell what it shows. The
\* record takes the actor's state all the same.
ImportActor ==
    /\ pc = "import" /\ ~WantsSession /\ WantsActor
    /\ IF "actor" \in threads
       THEN record' = row /\ Save(row, known) /\ UNCHANGED <<thread, pass, basis, choice>>
       ELSE /\ threads' = threads \cup {"actor"}
            /\ title' = row /\ override' = "none"
            /\ basis' = Section(row) /\ choice' = "cleared"
            /\ \/ /\ record' = row /\ Save(row, known) /\ pc' = "apply"
                  /\ UNCHANGED <<row, rowOwned, sawSession>>
               \/ EndPass /\ UNCHANGED <<record, file, met>>
    /\ UNCHANGED <<world, known, deleted>>

\* A limit or a filter can leave a candidate out.
FinishPass ==
    /\ pc = "import"
    /\ Save(record, known)
    /\ EndPass
    /\ UNCHANGED <<world, thread, memory, basis, choice, deleted>>

\* The daemon dies at any point and starts again from the state file.
Restart ==
    /\ record' = (IF Bug = "memory_only" THEN "none" ELSE disk)
    /\ known' = (IF Bug = "memory_only" THEN FALSE ELSE diskKnown)
    /\ disk' = record' /\ diskKnown' = known'
    /\ EndPass
    /\ UNCHANGED <<world, thread, ghost>>

PassStep ==
    \/ ListActors \/ ListThreads \/ FindActor \/ Apply \/ T3Moves \/ T3Fails
    \/ RenameThread \/ ImportSession \/ ImportActor \/ FinishPass

Next ==
    \/ ActorMoves \/ BridgeRestarts
    \/ \E v \in {"settled", "active"} : UserClicks(v)
    \/ UserWrites \/ UserRenames
    \/ \E k \in {"actor", "session"} : UserDeletes(k)
    \/ ListSessions \/ PassStep \/ Restart

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants. *)

\* Only an actor that is gone counts as deleted. A title takes its state from
\* the row.
DeletedMeansGone == "gone" \in {record, disk, row} => actor = "gone"

\* The override is the user's choice since the actor entered its section, or
\* what that section asks for.
OverrideExplained ==
    "actor" \in threads =>
        /\ choice \in {"settled", "active"} => override = choice
        /\ choice = "none" => ((override = "settled") <=> (basis = "settled"))

\* One conversation has one thread.
OneThread == threads # {"actor", "session"}

\* A thread that the user deleted stays deleted, under both names.
DeletedStaysDeleted == deleted => threads = {}

\* A pass always has a next step. A thread that a failed call left in the wrong
\* section moves in the next pass.
NeverStuck ==
    /\ pc # "idle" => ENABLED PassStep
    /\ (pc = "idle" /\ "actor" \in threads /\ choice = "either")
        => ((override = "settled") <=> WantsSettled(actor)) \/ Need(actor)

\* Non-vacuity witness, expected to be VIOLATED: the daemon records that the
\* actor is gone and leaves the thread in Active, where the user put it.
NoKeptThread == ~(pc = "idle" /\ title = "gone" /\ record = "gone" /\ choice = "active")
=============================================================================
