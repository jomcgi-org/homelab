// MOCK. Nothing here comes from the specs. The order of the stations round
// the ring, the four stations with no model, where the infra specs and
// hazard packs sit, most "stands on" links and the questions for a station
// with no model are sketches for the page (HOME-1811). Two links are real:
// reaper_lease extends GoSqlAdvisoryLock, and pool_sweep extends
// SubstratePool. specs.json holds the real runs.

/** A station name that ends in `?` has no model. */
export const LAYOUT = {
  stations: [
    "triage?",
    "admission",
    "session_slots",
    "work_item_writer",
    "coder push?",
    "review_start",
    "review_round",
    "review_rounds",
    "merge_queue",
    "session_merge",
    "rollout?",
    "fix_verdict",
    "escaped_defects",
    "alerts?",
  ],
  infra: ["recovery_hold", "reaper_lease", "pool_sweep"],
  packs: [
    "K8sController",
    "PostgresTx",
    "GoSqlAdvisoryLock",
    "SubstratePool",
    "GitHubPR",
  ],
  standsOn: {
    admission: ["PostgresTx"],
    session_slots: ["recovery_hold", "K8sController"],
    work_item_writer: ["reaper_lease", "PostgresTx"],
    "coder push": ["pool_sweep"],
    review_round: ["GitHubPR"],
    review_rounds: ["GitHubPR"],
    merge_queue: ["GitHubPR"],
    session_merge: ["GitHubPR", "PostgresTx"],
    fix_verdict: ["PostgresTx"],
    escaped_defects: ["PostgresTx"],
    reaper_lease: ["GoSqlAdvisoryLock"],
    pool_sweep: ["SubstratePool"],
    recovery_hold: ["K8sController"],
  },
  /** Where an inner node sits: an angle in degrees and a share of the radius. */
  place: {
    recovery_hold: [-36, 0.62],
    reaper_lease: [0, 0.62],
    pool_sweep: [36, 0.62],
    K8sController: [-62, 0.33],
    GoSqlAdvisoryLock: [22, 0.33],
    SubstratePool: [84, 0.33],
    GitHubPR: [168, 0.36],
    PostgresTx: [215, 0.33],
  },
  /** The side of an inner node its name sits on, as a unit vector. */
  labelSide: {
    recovery_hold: [0, -1],
    reaper_lease: [0, -1],
    pool_sweep: [0, 1],
    K8sController: [-0.5, -0.87],
    GoSqlAdvisoryLock: [0, 1],
    SubstratePool: [-1, 0.1],
    GitHubPR: [-1, 0.1],
    PostgresTx: [-1, 0],
  },
  /** Inner names on a phone ring. */
  shortName: {
    recovery_hold: "hold",
    reaper_lease: "reaper",
    pool_sweep: "sweep",
    K8sController: "K8s",
    GoSqlAdvisoryLock: "Lock",
    SubstratePool: "Pool",
    GitHubPR: "GitHubPR",
    PostgresTx: "PostgresTx",
  },
  /** Station names for the ring, longest first. The ring takes the first
   * that fits its arc. */
  ringName: {
    admission: ["admission", "admit"],
    session_slots: ["session_slots", "slots"],
    work_item_writer: ["work_item_writer", "writer"],
    "coder push": ["coder push", "push"],
    review_start: ["review_start", "rv_start", "start"],
    review_round: ["review_round", "rv_round", "round"],
    review_rounds: ["review_rounds", "rv_rounds", "rounds"],
    merge_queue: ["merge_queue", "queue"],
    session_merge: ["session_merge", "merge"],
    fix_verdict: ["fix_verdict", "verdict"],
    escaped_defects: ["escaped_defects", "defects"],
  },
  /** Inner names on a desktop ring, where the full name does not fit. */
  mediumName: {
    GoSqlAdvisoryLock: "GoSqlLock",
  },
} as const;

/** What a spec for a station with no model could check. */
export const QUESTIONS: Record<string, readonly string[]> = {
  triage: [
    "Does every accepted report become exactly one work item?",
    "Can a closed duplicate still start a run?",
    "Is a priority change applied at most once?",
  ],
  "coder push": [
    "Does a push come only from the session that holds the writer epoch?",
    "Can a cancelled run still push?",
    "Does the egress gate see every push?",
  ],
  rollout: [
    "Does a merged head reach the cluster, or is the failure reported?",
    "Can two rollouts of one service overlap?",
    "Does the verdict window start at a verified rollout?",
  ],
  alerts: [
    "Does every firing alert map to one work item or a recorded dismissal?",
    "Can a resolved alert reopen its item?",
    "Is an alert storm bounded to one item per cause?",
  ],
};
