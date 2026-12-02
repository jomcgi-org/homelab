ALTER TABLE planner_schedule ADD COLUMN triage_observe boolean NOT NULL DEFAULT false,
 ADD COLUMN triage_refusal_streak integer NOT NULL DEFAULT 0;

CREATE TABLE triage_card (
 run_id text NOT NULL REFERENCES planner_run,
 repository text NOT NULL,
 number integer NOT NULL,
 head_sha text NOT NULL,
 finding text NOT NULL,
 PRIMARY KEY(repository,number,head_sha,finding)
);

CREATE TABLE triage_report (
 run_id text PRIMARY KEY REFERENCES planner_run,
 prepared boolean NOT NULL DEFAULT false,
 sent boolean NOT NULL DEFAULT false,
 held boolean NOT NULL DEFAULT false
);
