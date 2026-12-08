----------------------------- MODULE goal_verdict -----------------------------
(* Role acceptance verdict extraction and retry protocol for the reviewer's
   goal check.

   When a mounted role acceptance policy is active (such as CODER-1), the goal
   check asks the model for a role line before its JSON answer. Two bugs
   blocked passing PRs when the reviewer moved to Claude:

   1. Concatenating all task artifacts in `ReplyText` mixed earlier narration
      artifacts mentioning the role ID into the final answer, causing duplicate
      role-line rejection.
   2. Strict token matching in `roleVerdicts` rejected punctuated or Markdown
      role lines (such as "CODER-1 met: ...") and silently mapped every
      unparsed or omitted role line to a blocking "unclear" PR defect instead
      of retrying the malformed answer via `retryGoal`.

   The fixed protocol:
   - `ExtractReply` (`ReplyText`): walks task artifacts backwards and takes the
     last non-empty non-tool, non-thought text artifact.
   - `ParseRole` (`roleVerdicts`, `goalCall`): normalizes Markdown emphasis,
     list markers, and separating punctuation on role lines; preserves real
     issue and role blockers (`hasConfirmedBlocker`); and treats an omitted or
     malformed role line on an otherwise passing PR as an invalid answer.
   - `PublishOrRetry` (`retryGoal`, `goalFindings`): holds an invalid goal
     answer for automatic retry up to MaxGoalRetries times, then publishes an
     advisory unavailable finding instead of a false PR defect. *)
EXTENDS Naturals

CONSTANTS
    MaxGoalRetries, \* Retry budget before publishing advisory unavailable.
    Bug             \* "none", "parse_as_defect", or "concat_artifacts"

ASSUME MaxGoalRetries \in Nat /\ MaxGoalRetries >= 1
ASSUME Bug \in {"none", "parse_as_defect", "concat_artifacts"}

IssueTruths == {"met", "not_met"}
RoleTruths  == {"met", "not_met", "unclear"}
ReplyStyles == {"plain", "punctuated", "malformed"}
Stages      == {"idle", "replied", "extracted", "parsed", "done"}
Outcomes    == {"none", "passed", "blocked_defect", "held_retry", "advisory_unavailable"}

VARIABLES
    issueTrue,        \* Ground truth of the PR against the issue goal.
    roleTrue,         \* Ground truth of the PR against the mounted role check.
    stage,            \* Lifecycle stage of the current goal-check attempt.
    narrationMention, \* Earlier narration artifact mentioned the role ID.
    replyStyle,       \* Formatting of the final text artifact's role line.
    extracted,        \* Effective role-line shape seen by the parser.
    parsedRole,       \* Parsed role verdict, or "none" when answer is invalid.
    goalValid,        \* Whether the goal check answer is accepted for publishing.
    retries,          \* Number of retry holds issued for this head.
    outcome           \* Published or held check outcome for this head.

vars == <<issueTrue, roleTrue, stage, narrationMention, replyStyle,
          extracted, parsedRole, goalValid, retries, outcome>>

Init ==
    /\ issueTrue \in IssueTruths
    /\ roleTrue \in RoleTruths
    /\ stage = "idle"
    /\ narrationMention = FALSE
    /\ replyStyle = "plain"
    /\ extracted = "plain"
    /\ parsedRole = "none"
    /\ goalValid = FALSE
    /\ retries = 0
    /\ outcome = "none"

\* The goal-check model completes a run with optional earlier narration and a
\* final text artifact formatted as plain, punctuated, or malformed.
EmitReply ==
    /\ stage = "idle"
    /\ \E n \in BOOLEAN, s \in ReplyStyles :
          /\ narrationMention' = n
          /\ replyStyle' = s
    /\ stage' = "replied"
    /\ UNCHANGED <<issueTrue, roleTrue, extracted, parsedRole, goalValid, retries, outcome>>

\* Extract the reply text from task artifacts (ReplyText). Under the broken
\* concat_artifacts protocol, an earlier narration artifact mentioning the role
\* ID concatenates with the final answer and corrupts role extraction.
ExtractReply ==
    /\ stage = "replied"
    /\ extracted' = IF Bug = "concat_artifacts" /\ narrationMention /\ replyStyle # "malformed"
                    THEN "corrupted"
                    ELSE replyStyle
    /\ stage' = "extracted"
    /\ UNCHANGED <<issueTrue, roleTrue, narrationMention, replyStyle, parsedRole, goalValid, retries, outcome>>

\* Parse the role verdict and validate the goal answer (roleVerdicts, goalCall).
\* Under the broken parse_as_defect protocol, punctuated, malformed, or
\* corrupted role lines are silently turned into a blocking "unclear" defect.
ParseRole ==
    /\ stage = "extracted"
    /\ IF Bug = "parse_as_defect" THEN
          /\ parsedRole' = IF extracted = "plain" THEN roleTrue ELSE "unclear"
          /\ goalValid' = TRUE
       ELSE
          IF extracted \in {"plain", "punctuated"} THEN
             /\ parsedRole' = roleTrue
             /\ goalValid' = TRUE
          ELSE IF issueTrue = "not_met" THEN
             \* Preserve real issue blockers even when a role line is malformed.
             /\ parsedRole' = "unclear"
             /\ goalValid' = TRUE
          ELSE
             \* Format error without a real blocker: mark invalid for retry.
             /\ parsedRole' = "none"
             /\ goalValid' = FALSE
    /\ stage' = "parsed"
    /\ UNCHANGED <<issueTrue, roleTrue, narrationMention, replyStyle, extracted, retries, outcome>>

\* Publish the check outcome or hold the head for retry (retryGoal, goalFindings).
PublishOrRetry ==
    /\ stage = "parsed"
    /\ IF goalValid THEN
          /\ outcome' = IF issueTrue = "not_met" \/ parsedRole \in {"not_met", "unclear"}
                        THEN "blocked_defect"
                        ELSE "passed"
          /\ stage' = "done"
          /\ UNCHANGED retries
       ELSE IF retries < MaxGoalRetries THEN
          /\ retries' = retries + 1
          /\ outcome' = "held_retry"
          /\ stage' = "idle"
       ELSE
          /\ outcome' = "advisory_unavailable"
          /\ stage' = "done"
          /\ UNCHANGED retries
    /\ UNCHANGED <<issueTrue, roleTrue, narrationMention, replyStyle, extracted, parsedRole, goalValid>>

Next == EmitReply \/ ExtractReply \/ ParseRole \/ PublishOrRetry
Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ issueTrue \in IssueTruths
    /\ roleTrue \in RoleTruths
    /\ stage \in Stages
    /\ narrationMention \in BOOLEAN
    /\ replyStyle \in ReplyStyles
    /\ extracted \in ReplyStyles \cup {"corrupted"}
    /\ parsedRole \in RoleTruths \cup {"none"}
    /\ goalValid \in BOOLEAN
    /\ retries \in 0..MaxGoalRetries
    /\ outcome \in Outcomes

\* A passing PR (meeting both issue and role criteria) is never blocked as a
\* false PR defect by role-line formatting or multi-artifact replies.
NoFalseDefectOnPassingPR ==
    (issueTrue = "met" /\ roleTrue = "met") => outcome # "blocked_defect"

\* A valid final text artifact (plain or punctuated) is never corrupted into an
\* invalid answer or wrong role verdict by an earlier narration artifact.
ValidReplyNotCorrupted ==
    (stage = "parsed" /\ replyStyle \in {"plain", "punctuated"}) =>
        (goalValid /\ parsedRole = roleTrue)

\* Real blockers never pass, and a real issue blocker is never dropped into an
\* advisory unavailable finding even when a role line is malformed.
RealBlockerNeverPasses ==
    /\ (issueTrue = "not_met") => outcome \notin {"passed", "advisory_unavailable"}
    /\ (roleTrue \in {"not_met", "unclear"}) => outcome # "passed"

\* Retry holds never exceed MaxGoalRetries.
RetriesBounded == retries <= MaxGoalRetries

\* Non-vacuity witness: TLC must reach a passing PR whose reply used a
\* punctuated role line after an earlier narration artifact.
NoPunctuatedPass ==
    ~(outcome = "passed" /\ replyStyle = "punctuated" /\ narrationMention)
================================================================================
