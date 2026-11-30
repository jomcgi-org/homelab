-- factory-observe's triage tool (HOME-386) shows the ranking and why triage
-- actions applied or not. Its login may read the index, the action audit and
-- the triage runs, nothing else. The view leaves out each run's snapshot and
-- final message.
CREATE VIEW triage_run AS
SELECT run_id, schedule, started_at, finished_at, report_status, failure, dropped
FROM public.planner_run
WHERE triage_snapshot IS NOT NULL;

REVOKE ALL ON public.triage_run FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO factory_observe;
GRANT SELECT ON public.triage_index, public.triage_action, public.triage_run TO factory_observe;
