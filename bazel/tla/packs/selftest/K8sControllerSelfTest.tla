----------------------- MODULE K8sControllerSelfTest -----------------------
(***************************************************************************)
(* Model-checks the K8sController pack on its own.                         *)
(***************************************************************************)
EXTENDS K8sController

ASSUME Bug \in CtlBugs

Spec == CtlInit /\ [][CtlNext]_ctlVars

\* Non-vacuity witness, expected to be VIOLATED: the second generation is
\* ready after the API refused a delete with a stale UID.
NoSecondGenerationReady ==
    ~ (/\ gen = 2
       /\ ready
       /\ ~degraded
       /\ \A n \in Names : adopted[n] # 0 /\ cache[n] # 0 /\ cache[n] # obj[n])
=============================================================================
