-------------------------- MODULE GitHubPRSelfTest --------------------------
(***************************************************************************)
(* Model-checks the GitHubPR pack on its own.                              *)
(***************************************************************************)
EXTENDS GitHubPR

ASSUME Bug \in PrBugs

Spec == PrInit /\ [][PrNext]_prVars

\* Non-vacuity witness, expected to be VIOLATED: a head pushed after the
\* first one merges, with a pass and an approval recorded for an older head.
NoMergeAfterPush ==
    ~ (merged = 2 /\ 1 \in passRec /\ 1 \in approveRec)
=============================================================================
