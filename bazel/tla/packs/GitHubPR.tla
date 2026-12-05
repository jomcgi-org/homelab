------------------------------ MODULE GitHubPR ------------------------------
(***************************************************************************)
(* Pack: merge gates of one GitHub pull request, bound to a head SHA.      *)
(*                                                                         *)
(* A check run and a review each read one head commit and report later.    *)
(* A push, also a force-push to an older commit, can land in between. The  *)
(* correct protocol records each result for the SHA it read, counts a      *)
(* result only for the current head, removes the PR from the merge queue   *)
(* on a push and keeps a hold across pushes. This is rule FACT-11 in       *)
(* projects/factory/INVARIANTS.yaml: a pass and an approval count only     *)
(* for the head commit they name.                                          *)
(*                                                                         *)
(* README.md lists the assumptions and the code patterns that call for     *)
(* this pack. selftest/GitHubPRSelfTest.tla model-checks it.               *)
(***************************************************************************)
\* preflight-markers: head_sha, force_push, review
EXTENDS Naturals, FiniteSets

CONSTANTS
    MaxHead,    \* head commits: SHA 1 .. MaxHead
    Bug         \* "none" or one value of PrBugs

PrBugs == {"none", "skip_auto_approval", "skip_failure", "keep_failed_queue", "skip_removal", "skip_enqueue", "check_binds_latest", "approval_binds_latest",
           "stale_queue_entry", "skip_stale_removal", "push_clears_hold", "clear_all_passes", "optional_eviction"}

Heads == 1 .. MaxHead

VARIABLES
    reviewGate,  \* reason a review may require a human
    head,       \* current head SHA of the PR branch
    running,    \* SHAs a check run reads now
    reviewing,  \* SHAs a reviewer reads now
    checked,    \* truth: SHAs a check run passed on
    reviewed,   \* truth: SHAs a reviewer read and approved
    passRec,    \* recorded: SHAs with a passing check
    approveRec, \* recorded: SHAs with an approval
    holdWanted, \* truth: a human placed a hold and did not lift it
    holdSeen,   \* recorded: the gate sees the hold
    queued,     \* SHA the merge queue holds, 0 for none
    merged      \* merged SHA, 0 while the PR is open

prVars == <<reviewGate, head, running, reviewing, checked, reviewed, passRec, approveRec,
            holdWanted, holdSeen, queued, merged>>

PrTypeOK ==
    /\ reviewGate \in {"automatic", "round-cap", "needs-human"}
    /\ head \in Heads
    /\ running \subseteq Heads
    /\ reviewing \subseteq Heads
    /\ checked \subseteq Heads
    /\ reviewed \subseteq Heads
    /\ passRec \subseteq Heads
    /\ approveRec \subseteq Heads
    /\ holdWanted \in BOOLEAN
    /\ holdSeen \in BOOLEAN
    /\ queued \in 0 .. MaxHead
    /\ merged \in 0 .. MaxHead

PrInit ==
    /\ reviewGate \in {"automatic", "round-cap", "needs-human"}
    /\ head = 1
    /\ running = {}
    /\ reviewing = {}
    /\ checked = {}
    /\ reviewed = {}
    /\ passRec = {}
    /\ approveRec = {}
    /\ holdWanted = FALSE
    /\ holdSeen = FALSE
    /\ queued = 0
    /\ merged = 0

PrOpen == merged = 0

\* A push or a force-push moves the head to any other SHA. GitHub removes
\* the PR from the merge queue. Bug stale_queue_entry keeps the entry. Bug
\* push_clears_hold rebuilds the gate state for the new head without the
\* hold.
PrPush(h) ==
    /\ PrOpen
    /\ h # head
    /\ head' = h
    /\ queued' = IF Bug \in {"stale_queue_entry", "skip_stale_removal"} THEN queued ELSE 0
    /\ holdSeen' = IF Bug = "push_clears_hold" THEN FALSE ELSE holdSeen
    /\ UNCHANGED <<reviewGate, running, reviewing, checked, reviewed, passRec, approveRec,
                   holdWanted, merged>>

\* A check run starts on the current head.
PrCheckStart ==
    /\ PrOpen
    /\ running' = running \cup {head}
    /\ UNCHANGED <<reviewGate, head, reviewing, checked, reviewed, passRec, approveRec,
                   holdWanted, holdSeen, queued, merged>>

\* The run passes and reports. The correct protocol records the pass for
\* the SHA the run read. Bug check_binds_latest records it for the head at
\* report time.
PrCheckPass(s) ==
    /\ PrOpen
    /\ s \in running
    /\ running' = running \ {s}
    /\ checked' = checked \cup {s}
    /\ passRec' = passRec \cup {IF Bug = "check_binds_latest" THEN head ELSE s}
    /\ UNCHANGED <<reviewGate, head, reviewing, reviewed, approveRec, holdWanted, holdSeen,
                   queued, merged>>

\* A reviewer opens the current head.
PrReviewStart ==
    /\ PrOpen
    /\ reviewing' = reviewing \cup {head}
    /\ UNCHANGED <<reviewGate, head, running, checked, reviewed, passRec, approveRec,
                   holdWanted, holdSeen, queued, merged>>

\* The reviewer approves. The correct protocol records the approval for
\* the SHA the reviewer read. Bug approval_binds_latest records it for the
\* head at submit time.
PrApprove(s) ==
    /\ reviewGate # "automatic" \/ Bug # "skip_auto_approval"
    /\ PrOpen
    /\ s \in reviewing
    /\ reviewing' = reviewing \ {s}
    /\ reviewed' = reviewed \cup {s}
    /\ approveRec' = approveRec \cup {IF Bug = "approval_binds_latest" THEN head ELSE s}
    /\ UNCHANGED <<reviewGate, head, running, checked, passRec, holdWanted, holdSeen,
                   queued, merged>>

\* A human places a hold. It also removes the PR from the merge queue.
PrHold ==
    /\ PrOpen
    /\ ~holdWanted
    /\ holdWanted' = TRUE
    /\ holdSeen' = TRUE
    /\ queued' = 0
    /\ UNCHANGED <<reviewGate, head, running, reviewing, checked, reviewed, passRec,
                   approveRec, merged>>

\* The human lifts the hold.
PrUnhold ==
    /\ PrOpen
    /\ holdWanted
    /\ holdWanted' = FALSE
    /\ holdSeen' = FALSE
    /\ UNCHANGED <<reviewGate, head, running, reviewing, checked, reviewed, passRec,
                   approveRec, queued, merged>>

\* The gate admits the current head to the merge queue.
PrEnqueue ==
    /\ Bug # "skip_enqueue"
    /\ PrOpen
    /\ queued = 0
    /\ head \in passRec
    /\ head \in approveRec
    /\ ~holdSeen
    /\ queued' = head
    /\ UNCHANGED <<reviewGate, head, running, reviewing, checked, reviewed, passRec,
                   approveRec, holdWanted, holdSeen, merged>>

\* The merge queue merges the branch head.
PrMerge ==
    /\ PrOpen
    /\ queued # 0
    /\ merged' = head
    /\ UNCHANGED <<reviewGate, head, running, reviewing, checked, reviewed, passRec,
                   approveRec, holdWanted, holdSeen, queued>>

PrQueueRemoval ==
    /\ Bug # "skip_removal"
    /\ (Bug # "skip_stale_removal" \/ queued = head)
    /\ PrOpen
    /\ queued # 0
    /\ queued' = 0
    /\ UNCHANGED <<reviewGate, head, running, reviewing, checked, reviewed, passRec,
                   approveRec, holdWanted, holdSeen, merged>>

PrCheckFail(s) ==
    /\ Bug # "skip_failure"
    /\ PrOpen
    /\ s \in running
    /\ running' = running \ {s}
    /\ passRec' = IF Bug = "clear_all_passes" THEN {} ELSE passRec \ {s}
    /\ IF queued = s /\ Bug = "optional_eviction"
       THEN queued' \in {0, queued}
       ELSE queued' = IF queued = s /\ Bug # "keep_failed_queue" THEN 0 ELSE queued
    /\ UNCHANGED <<reviewGate, head, reviewing, reviewed, checked, approveRec,
                   holdWanted, holdSeen, merged>>

PrNext ==
    \/ PrQueueRemoval
    \/ \E s \in Heads : PrCheckFail(s)
    \/ \E h \in Heads : PrPush(h)
    \/ PrCheckStart
    \/ \E s \in Heads : PrCheckPass(s) \/ PrApprove(s)
    \/ PrReviewStart
    \/ PrHold
    \/ PrUnhold
    \/ PrEnqueue
    \/ PrMerge

-----------------------------------------------------------------------------
(* Invariants *)

\* A recorded pass names a SHA that a check run passed on.
PassNamesItsHead == passRec \subseteq checked

\* A recorded approval names a SHA that a reviewer read.
ApprovalNamesItsHead == approveRec \subseteq reviewed

\* FACT-11: the merged SHA passed its check and has its approval.
MergedHeadGated == merged # 0 => merged \in checked /\ merged \in reviewed

\* A PR never merges while a human wants a hold.
HoldBlocksMerge == merged # 0 => ~holdWanted

HumanWait(hold, roundCapReached, needsHuman) ==
    hold \/ roundCapReached \/ needsHuman

\* Once checks pass and review has started, the reviewer owns the next step.
PrReviewPending == head \in passRec /\ head \in reviewing /\ head \notin approveRec

PrCanAdvance ==
    PrOpen /\ ~HumanWait(holdWanted,
                         PrReviewPending /\ reviewGate = "round-cap",
                         PrReviewPending /\ reviewGate = "needs-human") =>
        ENABLED (\/ head \notin passRec /\
                       (IF head \in running THEN PrCheckPass(head) ELSE PrCheckStart)
                 \/ head \notin approveRec /\ head \notin reviewing /\ PrReviewStart
                 \/ reviewGate = "automatic" /\ head \notin approveRec /\ PrApprove(head)
                 \/ PrEnqueue
                 \/ PrMerge)

QueuedHeadCanBeRemoved ==
    PrOpen /\ queued # 0 => ENABLED (PrQueueRemoval /\ head' = head /\ queued' = 0)

QueuedHeadHasPass == queued # 0 => queued \in passRec

FailedRunCanReport ==
    \A s \in running : PrOpen =>
        ENABLED (PrCheckFail(s) /\ s \notin running' /\ passRec' = passRec \ {s} /\ head' = head
                 /\ queued' = (IF queued = s THEN 0 ELSE queued))

=============================================================================
