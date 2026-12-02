-- Joe allowed up to five proposals a run on 2026-12-02 (HOME-1184).
ALTER TABLE planner_schedule DROP CONSTRAINT planner_schedule_per_run_check;
ALTER TABLE planner_schedule ADD CONSTRAINT planner_schedule_per_run_check CHECK (per_run BETWEEN 1 AND 5);
