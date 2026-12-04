-- HOME-1522: a verdict for each delivery-metrics fix (connector/fix-verdicts.md).
-- A proposal from a schedule with fixVerdicts names its metric and cause.
ALTER TABLE planner_proposal ADD COLUMN metric text, ADD COLUMN cause text;

-- One row for each filed fix. The baseline is captured at filing; the
-- window starts at the verified rollout. The checks hold the model's
-- invariants (specs/fix_verdict.tla): no verdict without a rollout or before
-- the window ends, and a window that starts at rollout, never at merge.
CREATE TABLE fix_verdict (
    issue_key text PRIMARY KEY,
    issue_id bigint,
    project text NOT NULL,
    fingerprint text NOT NULL,
    metric text NOT NULL,
    cause text NOT NULL,
    baseline double precision,
    baseline_sample integer NOT NULL,
    baseline_from timestamptz NOT NULL,
    baseline_to timestamptz NOT NULL,
    filed_at timestamptz NOT NULL,
    state text NOT NULL DEFAULT 'filed'
        CHECK (state IN ('filed', 'merged', 'observing', 'decided', 'dropped')),
    dropped_reason text,
    pr_number integer,
    merge_sha text,
    merged_at timestamptz,
    rolled_out_at timestamptz,
    live_revision text,
    window_end timestamptz,
    after_value double precision,
    after_sample integer,
    verdict text CHECK (verdict IN ('accepted', 'rejected', 'inconclusive')),
    reason text,
    decided_at timestamptz,
    comment_started boolean NOT NULL DEFAULT false,
    commented_at timestamptz,
    checked_at timestamptz,
    CHECK ((verdict IS NOT NULL) = (state = 'decided')),
    CHECK (verdict IS NULL OR (reason IS NOT NULL AND rolled_out_at IS NOT NULL AND decided_at >= window_end)),
    CHECK (state NOT IN ('merged', 'observing', 'decided') OR (merged_at IS NOT NULL AND merge_sha IS NOT NULL)),
    CHECK ((state IN ('observing', 'decided')) = (rolled_out_at IS NOT NULL)),
    CHECK (rolled_out_at IS NULL OR (rolled_out_at >= merged_at
        AND window_end >= rolled_out_at + interval '72 hours'))
);

CREATE INDEX fix_verdict_fingerprint_idx ON fix_verdict (fingerprint, filed_at);
CREATE INDEX fix_verdict_open_idx ON fix_verdict (state) WHERE state IN ('filed', 'merged', 'observing');

-- A written verdict is final: no update changes it and no delete removes it.
CREATE FUNCTION fix_verdict_final() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.verdict IS NOT NULL THEN
            RAISE EXCEPTION 'fix verdict % is final', OLD.issue_key;
        END IF;
        RETURN OLD;
    END IF;
    IF OLD.verdict IS NOT NULL AND (NEW.verdict IS DISTINCT FROM OLD.verdict
        OR NEW.reason IS DISTINCT FROM OLD.reason
        OR NEW.after_value IS DISTINCT FROM OLD.after_value
        OR NEW.after_sample IS DISTINCT FROM OLD.after_sample
        OR NEW.decided_at IS DISTINCT FROM OLD.decided_at
        OR NEW.window_end IS DISTINCT FROM OLD.window_end
        OR NEW.rolled_out_at IS DISTINCT FROM OLD.rolled_out_at
        OR NEW.baseline IS DISTINCT FROM OLD.baseline) THEN
        RAISE EXCEPTION 'fix verdict % is final', OLD.issue_key;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER fix_verdict_final BEFORE UPDATE OR DELETE ON fix_verdict
    FOR EACH ROW EXECUTE FUNCTION fix_verdict_final();

-- HOME-1522 backfill: HOME-1181 is the only delivery-metrics fix filed since the job
-- started on 2026-12-02. Its PR #9145 merged at 20:26:01Z as 54e7868f.
-- Chart 0.291.11 (write-back 34247850) pins the connector image built from
-- that merge, and the connector pod with that image digest was Ready at
-- 20:33:00Z: the verified rollout. Argo CD no longer lists that deployment.
-- The baseline is reviews_per_pr_mean, the metric its proposal names, over
-- the 72 hours before filing, as Store.MeasureFix computes it. The verdict
-- step decides it after 2026-12-05 20:33Z.
INSERT INTO fix_verdict (issue_key, issue_id, project, fingerprint, metric, cause,
    baseline, baseline_sample, baseline_from, baseline_to, filed_at, state,
    pr_number, merge_sha, merged_at, rolled_out_at, live_revision, window_end)
SELECT p.issue_key, p.issue_id, 'HOME', p.fingerprint, 'reviews_per_pr_mean',
    'a repair request names only the Bazel target when BuildBuddy reports no failing test case',
    b.mean, b.n, timestamptz '2026-11-29 19:36:21+00', timestamptz '2026-12-02 19:36:21+00',
    timestamptz '2026-12-02 19:36:21+00', 'observing',
    9145, '54e7868fe5a55caa43f3c64f08ad6e05e462e610', timestamptz '2026-12-02 20:26:01+00',
    timestamptz '2026-12-02 20:33:00+00', '0.291.11@342478502d40c5e6826829ca01f92bb17c2ec86b',
    timestamptz '2026-12-05 20:33:00+00'
FROM planner_proposal p
CROSS JOIN LATERAL (
    SELECT CASE WHEN count(*) > 0 THEN round(avg(w.review_rounds + 1)::numeric, 2)::double precision END AS mean,
           count(*)::integer AS n
    FROM work_item w
    JOIN repo_binding rb ON rb.name = w.binding_name
    JOIN pull_request pr ON pr.work_item_id = w.id
    WHERE rb.itsaplan_project = 'HOME'
      AND pr.merged_at >= timestamptz '2026-11-29 19:36:21+00'
      AND pr.merged_at < timestamptz '2026-12-02 19:36:21+00'
) b
WHERE p.issue_key = 'HOME-1181' AND p.fingerprint = 'homelab:metrics:buildbuddy:missing-test-case'
ON CONFLICT (issue_key) DO NOTHING;
