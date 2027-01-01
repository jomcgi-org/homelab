export const states = [
  "Working",
  "In review",
  "In merge queue",
  "Shipped",
  "Stopped",
] as const;
export type State = (typeof states)[number];
export type ObjectPath = `objects/${string}.json`;
export interface Manifest {
  version: 1;
  generatedAt: string;
  story: ObjectPath;
  goals: Record<string, ObjectPath>;
  issues: Record<string, ObjectPath>;
  sessions: Record<string, ObjectPath>;
}
export interface Stat {
  label: string;
  value: number;
  unit: "issues" | "goals" | "hours" | "rounds" | "%" | "tokens" | "runs";
}
export interface Point {
  label: string;
  value: number;
}
export interface GoalSummary {
  goalId: string;
  title: string;
  chapter: string[];
  state: State;
  shipped: number;
  total: number;
}
export interface IssueSummary {
  issueKey: string;
  goalId: string;
  title: string;
  state: State;
}
/** One issue in the story's index of every published issue. */
export interface IssueEntry extends IssueSummary {
  openedAt?: string;
  mergedAt?: string;
  // The time of the issue's last timeline event.
  updatedAt?: string;
  // Who delivered the issue: a coder of the factory, or a session. From the
  // author of the pull request that closes it. No publisher writes it yet.
  origin?: "factory" | "session";
}
export interface Story {
  version: 1;
  kind: "story";
  headline: string;
  notice: string;
  narrative: string[];
  stats: Record<string, Stat>;
  goals: GoalSummary[];
  workInProgress: IssueSummary[];
  recentlyShipped: IssueSummary[];
  // Every published issue, so a reader lists them without reading each
  // issue object. Absent from a snapshot written before the index existed.
  issues?: IssueEntry[];
  charts: {
    shippedPerWeek: Point[];
    issueToMergeHours: Point[];
    reviewRounds: Point[];
    tokensPerShippedIssue?: Point[];
    weeklyCacheHitRate?: Point[];
    tokensByModel?: Point[];
    firstPassReviewRate: Point[];
  };
}
export interface BurnPoint {
  date: string;
  shipped: number;
  total: number;
}
export interface Goal {
  version: 1;
  kind: "goal";
  id: string;
  title: string;
  state: State;
  chapter: string[];
  issueKeys: string[];
  burnUp: BurnPoint[];
}
type EventBase = { at: string; text: string };
export type TimelineEvent = EventBase &
  (
    | { kind: "opened" | "stopped" }
    | { kind: "session"; sessionId: string; turn: number }
    | { kind: "pullRequest" | "merged"; prNumber: number }
    | {
        kind: "review";
        prNumber: number;
        round: number;
        outcome: "Changes requested" | "Approved";
        // The reviewer's findings for the round. Absent when withheld.
        findings?: string;
      }
    | { kind: "check"; name: string; result: "Passed" | "Failed" }
    | { kind: "mergeQueue"; state: "Entered" | "Left" }
  );
export interface Issue {
  version: 1;
  kind: "issue";
  key: string;
  goalId: string;
  title: string;
  state: State;
  description: string;
  timeline: TimelineEvent[];
  // The title of each PR the timeline names, when it is public.
  pullRequests?: PullRequestSummary[];
}
export interface PullRequestSummary {
  number: number;
  title: string;
}
export interface ToolCall {
  name: string;
  input: string;
  output: string;
}
export type Turn = {
  number: number;
  at: string;
  role: "user" | "assistant";
} & (
  | { withheld: true }
  | { withheld: false; text: string; toolCalls: ToolCall[]; diff?: string }
);
export interface Session {
  version: 1;
  kind: "session";
  id: string;
  issueKey: string;
  goalId: string;
  title: string;
  state: State;
  turns: Turn[];
}
export interface Experiments {
  version: 1;
  kind: "experiments";
  generatedAt: string;
  runs: ExperimentRun[];
}
export interface ExperimentRun {
  id: string;
  issueKey: string;
  target: string;
  contractPath: string;
  metric: string;
  direction: "min" | "max";
  guards: { metric: string; maxRegressionPct: number }[];
  outcome:
    | "pr_merged"
    | "pr_open"
    | "pr_closed"
    | "no_pr"
    | "baseline_failed"
    | "stopped";
  stopReason: string;
  prNumber?: number;
  prState?: "open" | "merged" | "closed";
  prTitle?: string;
  startedAt?: string;
  finishedAt?: string;
  baselineMetric?: number;
  bestMetric?: number;
  deltaPct?: number;
  baselineMetrics: Record<string, number>;
  bestMetrics: Record<string, number>;
  trialsSubmitted: number;
  trialsKept: number;
  totalMicrodollars: number;
  trials: ExperimentTrial[];
}
export interface ExperimentTrial {
  trial: number;
  explorer: string;
  hypothesis: string;
  gate1Status: "pass" | "fail" | "skipped";
  gate1FailedCheck?: string;
  gate2Metric?: number;
  baselineMetric?: number;
  deltaPct?: number;
  decision:
    | "kept"
    | "discarded_gate1"
    | "discarded_no_improvement"
    | "discarded_unconfirmed"
    | "discarded_guard_regression"
    | "rejected_patch";
  microdollars: number;
}
export interface Documents {
  experiments: Experiments;
  manifest: Manifest;
  story: Story;
  goal: Goal;
  issue: Issue;
  session: Session;
}
