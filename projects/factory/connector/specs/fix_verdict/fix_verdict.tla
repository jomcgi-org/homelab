----------------------------- MODULE fix_verdict -----------------------------
(***************************************************************************)
(* The verdict of each delivery-metrics fix (HOME-1522,                    *)
(* ../../fix-verdicts.md).                                                 *)
(*                                                                         *)
(* A planner run files a fix with a fingerprint, a metric and a cause. The *)
(* fix merges, Argo CD deploys it, and the connector verifies the          *)
(* deployment. The window starts at that deployment and lasts W ticks, or  *)
(* up to MaxW ticks while it has too few merged PRs. After the window ends *)
(* and settles, a poll classifies the fix and a conditional update writes  *)
(* the verdict once. Side exits: a stop or a revert before rollout drops   *)
(* the fix with no verdict; a revert in the window rejects it; another     *)
(* fix to the same metric that rolls out between this fix's baseline and   *)
(* its window end makes it inconclusive.                                   *)
(*                                                                         *)
(* All fixes move the same metric. The fixes in Shared share one          *)
(* fingerprint, so the filing rules apply to them; each other fix has its  *)
(* own fingerprint and can confound the rest.                              *)
(* Time is a tick counter. The metric itself is not modelled: a poll       *)
(* reads it as "moved" or "flat", and two polls can read it differently.   *)
(* README.md lists the assumptions.                                        *)
(***************************************************************************)
EXTENDS Integers

CONSTANTS
    Fixes,              \* the fixes, model values
    Shared,             \* the fixes that share one fingerprint
    Causes,             \* the causes a proposal can name
    Pollers,            \* connector processes that poll at the same time
    W,                  \* the default window, from rollout
    MaxW,               \* the longest window
    Lag,                \* the revert scan's delay: the settle time
    MinSample,          \* merged PRs a measured verdict needs
    MaxTime,            \* bound on the clock
    Bug                 \* "none", or the broken protocol to check

FP(f) == IF f \in Shared THEN "shared" ELSE f

None == -1
NoPoll == [fix |-> "none", v |-> "", we |-> None]

FixBugs == {"early_verdict", "skip_rollout", "merge_start", "reopen", "blind_write",
            "no_pending_check", "no_cause_check", "ignore_revert", "ignore_supersede",
            "unsettled_peer", "no_sample_check"}

ASSUME Bug \in FixBugs \cup {"none"}
ASSUME Shared \subseteq Fixes
ASSUME W >= 1 /\ MaxW >= W /\ Lag >= 0 /\ MinSample >= 1

States == {"idle", "filed", "merged", "observing", "decided", "dropped"}
Verdicts == {"accepted", "rejected", "inconclusive"}
Times == None .. MaxTime + MaxW + Lag

VARIABLES
    now,          \* the clock
    seq,          \* orders filings and verdicts
    st,           \* st[f]: the fix_verdict state; idle before filing
    cause,        \* the cause filed with f
    filedAt,      \* the baseline's end: the filing time
    filedSeq,
    mergedAt,
    deployedAt,   \* Argo CD's first deployment that holds the fix
    rolloutAt,    \* the verified rollout: the window start
    windowEnd,
    revertedAt,   \* when the fix PR's revert landed
    sample,       \* merged PRs seen in the window, capped at MinSample
    verdict,      \* "" until written
    firstVerdict, \* history: the first verdict written
    decidedAt,
    decidedSeq,
    writes,       \* history: the verdict writes of f
    poll          \* poll[p]: a classification read but not yet written

vars == <<now, seq, st, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt,
          windowEnd, revertedAt, sample, verdict, firstVerdict, decidedAt,
          decidedSeq, writes, poll>>

TypeOK ==
    /\ now \in 0 .. MaxTime
    /\ st \in [Fixes -> States]
    /\ cause \in [Fixes -> Causes \cup {"-"}]
    /\ verdict \in [Fixes -> Verdicts \cup {""}]
    /\ firstVerdict \in [Fixes -> Verdicts \cup {""}]
    /\ sample \in [Fixes -> 0 .. MinSample]
    /\ writes \in [Fixes -> 0 .. 3]
    /\ \A p \in Pollers : poll[p] = NoPoll \/ poll[p].fix \in Fixes

Init ==
    /\ now = 0
    /\ seq = 0
    /\ st = [f \in Fixes |-> "idle"]
    /\ cause = [f \in Fixes |-> "-"]
    /\ filedAt = [f \in Fixes |-> None]
    /\ filedSeq = [f \in Fixes |-> None]
    /\ mergedAt = [f \in Fixes |-> None]
    /\ deployedAt = [f \in Fixes |-> None]
    /\ rolloutAt = [f \in Fixes |-> None]
    /\ windowEnd = [f \in Fixes |-> None]
    /\ revertedAt = [f \in Fixes |-> None]
    /\ sample = [f \in Fixes |-> 0]
    /\ verdict = [f \in Fixes |-> ""]
    /\ firstVerdict = [f \in Fixes |-> ""]
    /\ decidedAt = [f \in Fixes |-> None]
    /\ decidedSeq = [f \in Fixes |-> None]
    /\ writes = [f \in Fixes |-> 0]
    /\ poll = [p \in Pollers |-> NoPoll]

-----------------------------------------------------------------------------
(* Derived facts, as readFixFacts reads them.                              *)

Pending(f) == st[f] \in {"filed", "merged", "observing"}

RevertedIn(f) ==
    /\ revertedAt[f] # None
    /\ rolloutAt[f] # None
    /\ rolloutAt[f] <= revertedAt[f]
    /\ revertedAt[f] < windowEnd[f]

\* Another fix to the metric rolled out between f's baseline and its window end.
Superseded(f) ==
    \E g \in Fixes \ {f} :
        /\ rolloutAt[g] # None
        /\ filedAt[f] <= rolloutAt[g]
        /\ rolloutAt[g] < windowEnd[f]

NeedsExtend(f) ==
    /\ ~RevertedIn(f)
    /\ ~Superseded(f)
    /\ sample[f] < MinSample
    /\ windowEnd[f] - rolloutAt[f] < MaxW

\* The window has ended, the revert scan has passed its end, and no other
\* fix that merged before its end still waits for a verified rollout.
Settled(f) ==
    /\ now >= windowEnd[f] + Lag
    /\ \/ Bug = "unsettled_peer"
       \/ \A g \in Fixes \ {f} : ~(st[g] = "merged" /\ mergedAt[g] < windowEnd[f])

\* planner.ClassifyFix: revert, then a confounding fix, then the sample.
Classify(f, reading) ==
    IF RevertedIn(f) /\ Bug # "ignore_revert" THEN "rejected"
    ELSE IF Superseded(f) /\ Bug # "ignore_supersede" THEN "inconclusive"
    ELSE IF sample[f] < MinSample /\ Bug # "no_sample_check" THEN "inconclusive"
    ELSE IF reading = "moved" THEN "accepted"
    ELSE "rejected"

-----------------------------------------------------------------------------
(* Filing: preparePlannerResult with FixAdmission.Admits.                  *)

File(f) ==
    /\ st[f] = "idle"
    /\ \E c \in Causes :
        /\ \/ Bug = "no_pending_check"
           \/ \A g \in Fixes \ {f} : FP(g) = FP(f) => ~Pending(g)
        /\ \/ Bug = "no_cause_check"
           \/ \A g \in Fixes \ {f} : (FP(g) = FP(f) /\ verdict[g] = "rejected") => cause[g] # c
        /\ st' = [st EXCEPT ![f] = "filed"]
        /\ cause' = [cause EXCEPT ![f] = c]
        /\ filedAt' = [filedAt EXCEPT ![f] = now]
        /\ filedSeq' = [filedSeq EXCEPT ![f] = seq]
        /\ seq' = seq + 1
    /\ UNCHANGED <<now, mergedAt, deployedAt, rolloutAt, windowEnd, revertedAt, sample,
                   verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

(* The delivery and the cluster: the environment.                          *)

Merge(f) ==
    /\ st[f] = "filed"
    /\ st' = [st EXCEPT ![f] = "merged"]
    /\ mergedAt' = [mergedAt EXCEPT ![f] = now]
    /\ UNCHANGED <<now, seq, cause, filedAt, filedSeq, deployedAt, rolloutAt, windowEnd,
                   revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

\* advanceFiledFix: the issue closed with no merge. No verdict.
Stop(f) ==
    /\ st[f] = "filed"
    /\ st' = [st EXCEPT ![f] = "dropped"]
    /\ UNCHANGED <<now, seq, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt, windowEnd,
                   revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

\* verifyFixRollout: a revert before the verified rollout. No verdict.
RevertBeforeRollout(f) ==
    /\ st[f] = "merged"
    /\ st' = [st EXCEPT ![f] = "dropped"]
    /\ UNCHANGED <<now, seq, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt, windowEnd,
                   revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

\* Argo CD syncs a revision and a chart that hold the merge.
Deploy(f) ==
    /\ st[f] = "merged"
    /\ deployedAt[f] = None
    /\ now > mergedAt[f]
    /\ deployedAt' = [deployedAt EXCEPT ![f] = now]
    /\ UNCHANGED <<now, seq, st, cause, filedAt, filedSeq, mergedAt, rolloutAt, windowEnd,
                   revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

\* A revert lands; the scan records it up to Lag ticks late, with its time.
Revert(f) ==
    /\ st[f] \in {"observing", "decided"}
    /\ revertedAt[f] = None
    /\ \E d \in 0 .. Lag :
        /\ now - d >= rolloutAt[f]
        /\ revertedAt' = [revertedAt EXCEPT ![f] = now - d]
    /\ UNCHANGED <<now, seq, st, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt,
                   windowEnd, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

\* A PR merges inside f's window.
Traffic(f) ==
    /\ st[f] = "observing"
    /\ now < windowEnd[f]
    /\ sample[f] < MinSample
    /\ sample' = [sample EXCEPT ![f] = @ + 1]
    /\ UNCHANGED <<now, seq, st, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt,
                   windowEnd, revertedAt, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

Tick ==
    /\ now < MaxTime
    /\ now' = now + 1
    /\ UNCHANGED <<seq, st, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt, windowEnd,
                   revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

(* The verdict step: stepFixVerdicts.                                      *)

\* verifyFixRollout: the window starts at the first deployment that holds
\* the merge.
Verify(f) ==
    /\ st[f] = "merged"
    /\ deployedAt[f] # None \/ Bug = "skip_rollout"
    /\ LET start == CASE Bug = "merge_start" -> mergedAt[f]
                      [] deployedAt[f] = None -> now
                      [] OTHER -> deployedAt[f]
       IN /\ rolloutAt' = [rolloutAt EXCEPT ![f] = start]
          /\ windowEnd' = [windowEnd EXCEPT ![f] = start + W]
    /\ st' = [st EXCEPT ![f] = "observing"]
    /\ UNCHANGED <<now, seq, cause, filedAt, filedSeq, mergedAt, deployedAt, revertedAt, sample,
                   verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

\* decideFix: a window with too few merged PRs grows by one tick.
Extend(f) ==
    /\ st[f] = "observing"
    /\ verdict[f] = ""
    /\ Settled(f)
    /\ NeedsExtend(f)
    /\ windowEnd' = [windowEnd EXCEPT ![f] = @ + 1]
    /\ UNCHANGED <<now, seq, st, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt,
                   revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes, poll>>

\* decideFix: a poll reads the facts and classifies f. It writes nothing.
Compute(p, f) ==
    /\ poll[p] = NoPoll
    /\ \/ st[f] = "observing" /\ verdict[f] = ""
       \/ Bug = "reopen" /\ st[f] = "decided"
    /\ Bug = "early_verdict" \/ Settled(f)
    /\ ~NeedsExtend(f)
    /\ \E reading \in {"moved", "flat"} :
        poll' = [poll EXCEPT ![p] = [fix |-> f, v |-> Classify(f, reading), we |-> windowEnd[f]]]
    /\ UNCHANGED <<now, seq, st, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt,
                   windowEnd, revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes>>

\* writeFixVerdict: UPDATE ... WHERE state='observing' AND verdict IS NULL
\* AND window_end=<read>. A stale poll writes nothing.
Write(p) ==
    /\ poll[p] # NoPoll
    /\ LET f == poll[p].fix
           v == poll[p].v
       IN IF \/ st[f] = "observing" /\ verdict[f] = "" /\ windowEnd[f] = poll[p].we
             \/ Bug \in {"blind_write", "reopen"}
          THEN /\ verdict' = [verdict EXCEPT ![f] = v]
               /\ firstVerdict' = [firstVerdict EXCEPT ![f] = IF @ = "" THEN v ELSE @]
               /\ writes' = [writes EXCEPT ![f] = IF @ < 3 THEN @ + 1 ELSE @]
               /\ decidedAt' = [decidedAt EXCEPT ![f] = now]
               /\ decidedSeq' = [decidedSeq EXCEPT ![f] = seq]
               /\ seq' = seq + 1
               /\ st' = [st EXCEPT ![f] = "decided"]
          ELSE UNCHANGED <<verdict, firstVerdict, writes, decidedAt, decidedSeq, seq, st>>
    /\ poll' = [poll EXCEPT ![p] = NoPoll]
    /\ UNCHANGED <<now, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt, windowEnd,
                   revertedAt, sample>>

\* A connector restart loses a poll that it has not written.
Restart(p) ==
    /\ poll[p] # NoPoll
    /\ poll' = [poll EXCEPT ![p] = NoPoll]
    /\ UNCHANGED <<now, seq, st, cause, filedAt, filedSeq, mergedAt, deployedAt, rolloutAt,
                   windowEnd, revertedAt, sample, verdict, firstVerdict, decidedAt, decidedSeq, writes>>

Next ==
    \/ Tick
    \/ \E f \in Fixes :
        \/ File(f) \/ Merge(f) \/ Stop(f) \/ RevertBeforeRollout(f) \/ Deploy(f)
        \/ Revert(f) \/ Traffic(f) \/ Verify(f) \/ Extend(f)
    \/ \E p \in Pollers :
        \/ Write(p) \/ Restart(p)
        \/ \E f \in Fixes : Compute(p, f)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Invariants.                                                             *)

\* No verdict before the window ends and its revert scan settles.
NoEarlyVerdict ==
    \A f \in Fixes : verdict[f] # "" => decidedAt[f] >= windowEnd[f] + Lag

\* No verdict without a deployment of the fix.
VerdictNeedsRollout ==
    \A f \in Fixes : verdict[f] # "" => deployedAt[f] # None

\* The window starts at the verified deployment, never at the merge.
WindowFromRollout ==
    \A f \in Fixes : st[f] \in {"observing", "decided"} =>
        /\ deployedAt[f] # None
        /\ rolloutAt[f] >= deployedAt[f]
        /\ windowEnd[f] >= rolloutAt[f] + W

\* A written verdict never changes.
VerdictFinal ==
    \A f \in Fixes : firstVerdict[f] # "" => verdict[f] = firstVerdict[f]

\* Two polls or a restart never write two verdicts.
OneVerdictWrite ==
    \A f \in Fixes : writes[f] <= 1

\* A fingerprint with a pending verdict is not filed again.
NoRefileWhilePending ==
    \A f, g \in Fixes : (f # g /\ FP(f) = FP(g)) => ~(Pending(f) /\ Pending(g))

\* A rejected fingerprint is filed again only with a new cause.
RejectedNeedsNewCause ==
    \A f, g \in Fixes :
        (f # g /\ FP(f) = FP(g) /\ verdict[f] = "rejected" /\ filedSeq[g] > decidedSeq[f])
            => cause[g] # cause[f]

\* A revert in the window rejects the fix.
RevertedIsRejected ==
    \A f \in Fixes : (verdict[f] # "" /\ RevertedIn(f)) => verdict[f] = "rejected"

\* Another fix to the metric in the window makes the verdict inconclusive.
SupersededIsInconclusive ==
    \A f \in Fixes : (verdict[f] # "" /\ ~RevertedIn(f) /\ Superseded(f)) => verdict[f] = "inconclusive"

\* Too few merged PRs, even at the longest window, gives inconclusive.
LowSampleInconclusive ==
    \A f \in Fixes :
        (verdict[f] # "" /\ ~RevertedIn(f) /\ ~Superseded(f) /\ sample[f] < MinSample)
            => verdict[f] = "inconclusive"

\* Witness, expected to fail: TLC reaches an accepted fix.
NoAcceptedVerdict ==
    \A f \in Fixes : verdict[f] # "accepted"

=============================================================================
