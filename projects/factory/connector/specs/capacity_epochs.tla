--------------------------- MODULE capacity_epochs ---------------------------
EXTENDS Naturals, Sequences

\* Days abstract timestamps. At most one acquisition occurs at each boundary.
\* Each history row is effective from acquisition until the next acquisition.
CONSTANT LatestOnly
VARIABLES day, starts, declared, gaps
vars == <<day, starts, declared, gaps>>
epoch == Len(starts)

Init ==
    /\ day = 0
    /\ starts = <<0>>
    /\ declared = {}
    /\ gaps = {}

Tick ==
    /\ day < 9
    /\ day' = day + 1
    /\ UNCHANGED <<starts, declared, gaps>>

Acquire ==
    /\ starts[epoch] < day
    /\ starts' = Append(starts, day)
    \* Remember days whose writer left office without declaring capacity.
    /\ gaps' = IF epoch \in declared THEN gaps ELSE gaps \cup (starts[epoch]..(day-1))
    /\ UNCHANGED <<day, declared>>

Declare ==
    /\ epoch \notin declared
    /\ declared' = declared \cup {epoch}
    /\ UNCHANGED <<day, starts, gaps>>

Next == Tick \/ Acquire \/ Declare
Spec == Init /\ [][Next]_vars

\* The reader clips half-open history periods to the trailing week.
EndOf(e) == IF e = epoch THEN day ELSE starts[e+1]
Overlaps(e) == starts[e] < day /\ EndOf(e) > day-7
Available ==
    IF LatestOnly /\ epoch \in declared THEN TRUE
    ELSE \A e \in 1..epoch : Overlaps(e) => e \in declared

\* Independent oracle using the days sealed at handover and the open epoch.
WeeklyCoverage ==
    day >= 7 =>
        (Available = (gaps \intersect ((day-7)..(day-1)) = {} /\
                      (epoch \in declared \/ starts[epoch] = day)))
=============================================================================
