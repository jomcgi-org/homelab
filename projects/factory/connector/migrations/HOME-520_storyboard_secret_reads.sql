-- Capture the completed tasks visible immediately before the switch. The
-- connector re-reads their original tool parts, which legacy journals omit.
CREATE TABLE storyboard_transcript_replay AS
SELECT DISTINCT j.run_id, j.attempt, j.task_id, a.kagent_namespace, a.kagent_agent,
       '-infinity'::timestamptz AS tried_at
FROM public.storyboard_prose_messages v
JOIN public.delivery_attempt a ON a.task_id = v.task_id AND a.context_id = v.session_id
JOIN public.task_transcript j ON j.run_id = a.run_id AND j.task_id = v.task_id
                            AND j.attempt = v.journal_attempt
JOIN public.run r ON r.id = j.run_id
JOIN public.work_item i ON i.id = r.work_item_id AND i.issue_id = v.issue_id
JOIN public.repo_binding b ON b.name = i.binding_name AND b.itsaplan_project = v.itsaplan_project
                         AND b.kagent_agent = a.kagent_agent AND b.kagent_namespace = a.kagent_namespace;
ALTER TABLE storyboard_transcript_replay ADD PRIMARY KEY (run_id, attempt, task_id);

-- Install both projections together only after classifying the upgrade set.
CREATE PROCEDURE public.install_storyboard_secret_filter()
LANGUAGE plpgsql AS $install$
BEGIN
IF EXISTS (SELECT FROM public.storyboard_transcript_replay) THEN
    RETURN;
END IF;
-- A tool artifact and its subsequent prose can have different message IDs.
CREATE OR REPLACE VIEW public.storyboard_prose_messages WITH (security_barrier = true) AS
SELECT binding.itsaplan_project, item.issue_id, task.session_id, journal.task_id,
       task.finished_at, journal.attempt AS journal_attempt,
       min(events.n) AS first_event,
       string_agg(events.event ->> 'delta', '' ORDER BY events.n) AS text,
       true AS secret_read_filtered
FROM public.repo_binding AS binding
JOIN public.work_item AS item ON item.binding_name = binding.name
JOIN public.run AS run ON run.work_item_id = item.id
JOIN public.task_transcript AS journal ON journal.run_id = run.id
-- One completed attempt of the task. kagent keeps a task in one session.
CROSS JOIN LATERAL (
    SELECT attempt.context_id AS session_id, attempt.finished_at
    FROM public.delivery_attempt AS attempt
    WHERE attempt.run_id = journal.run_id
      AND attempt.task_id = journal.task_id
      AND attempt.context_id IS NOT NULL
      AND attempt.state = 'completed'
      AND attempt.kagent_outcome = 'TASK_STATE_COMPLETED'
      AND attempt.finished_at IS NOT NULL
      AND attempt.kagent_namespace = binding.kagent_namespace
      AND attempt.kagent_agent = binding.kagent_agent
      AND attempt.kagent_namespace <> 'factory-intsec'
    ORDER BY attempt.finished_at, attempt.id
    LIMIT 1
) AS task
-- JSON operators cannot decode \u0000. Escaped backslash pairs move to
-- chr(1), which valid JSON never holds unescaped. Each remaining \u0000
-- becomes a literal U+FFFD, which also decodes in a SQL_ASCII database.
CROSS JOIN LATERAL (
    SELECT replace(replace(replace(convert_from(journal.state, 'UTF8'),
        '\\', chr(1)), '\u0000', convert_from('\xefbfbd', 'UTF8')),
        chr(1), '\\')::json AS state
) AS parsed
-- A journal without text events stores "events": null.
CROSS JOIN LATERAL json_array_elements(
    CASE json_typeof(parsed.state -> 'events') WHEN 'array' THEN parsed.state -> 'events' ELSE '[]' END
) WITH ORDINALITY AS events(event, n)
WHERE binding.itsaplan_project = 'HOME'
  AND parsed.state ->> 'secretRead' = 'false'
  AND events.event ->> 'type' = 'TEXT_MESSAGE_CONTENT'
  AND (
      events.event ->> 'messageId' NOT LIKE 'artifact/%'
      OR EXISTS (
          SELECT 1 FROM json_array_elements(
              CASE json_typeof(parsed.state -> 'artifacts')
                  WHEN 'array' THEN parsed.state -> 'artifacts'
                  ELSE '[]'
              END
          ) AS artifact(cursor)
          WHERE artifact.cursor ->> 'closed' = 'true'
            AND artifact.cursor ->> 'id' <> ''
            AND events.event ->> 'messageId' = 'artifact/' || encode(
                sha256(convert_to(journal.task_id, 'UTF8') || '\x00'::bytea ||
                    convert_to(artifact.cursor ->> 'id', 'UTF8')),
                'hex'
            )
      )
  )
GROUP BY binding.itsaplan_project, item.issue_id, task.session_id, journal.task_id,
         task.finished_at, journal.run_id, journal.attempt, events.event ->> 'messageId';

-- Preserve the rollback reader and its non-artifact contract.
CREATE OR REPLACE VIEW public.storyboard_messages WITH (security_barrier = true) AS
SELECT binding.itsaplan_project, item.issue_id, task.session_id, journal.task_id,
       task.finished_at, journal.attempt AS journal_attempt,
       min(events.n) AS first_event,
       string_agg(events.event ->> 'delta', '' ORDER BY events.n) AS text
FROM public.repo_binding AS binding
JOIN public.work_item AS item ON item.binding_name = binding.name
JOIN public.run AS run ON run.work_item_id = item.id
JOIN public.task_transcript AS journal ON journal.run_id = run.id
-- One completed attempt of the task. kagent keeps a task in one session.
CROSS JOIN LATERAL (
    SELECT attempt.context_id AS session_id, attempt.finished_at
    FROM public.delivery_attempt AS attempt
    WHERE attempt.run_id = journal.run_id
      AND attempt.task_id = journal.task_id
      AND attempt.context_id IS NOT NULL
      AND attempt.state = 'completed'
      AND attempt.kagent_outcome = 'TASK_STATE_COMPLETED'
      AND attempt.finished_at IS NOT NULL
      AND attempt.kagent_namespace = binding.kagent_namespace
      AND attempt.kagent_agent = binding.kagent_agent
      AND attempt.kagent_namespace <> 'factory-intsec'
    ORDER BY attempt.finished_at, attempt.id
    LIMIT 1
) AS task
-- JSON operators cannot decode \u0000. Escaped backslash pairs move to
-- chr(1), which valid JSON never holds unescaped. Each remaining \u0000
-- becomes a literal U+FFFD, which also decodes in a SQL_ASCII database.
CROSS JOIN LATERAL (
    SELECT replace(replace(replace(convert_from(journal.state, 'UTF8'),
        '\\', chr(1)), '\u0000', convert_from('\xefbfbd', 'UTF8')),
        chr(1), '\\')::json AS state
) AS parsed
-- A journal without text events stores "events": null.
CROSS JOIN LATERAL json_array_elements(
    CASE json_typeof(parsed.state -> 'events') WHEN 'array' THEN parsed.state -> 'events' ELSE '[]' END
) WITH ORDINALITY AS events(event, n)
WHERE binding.itsaplan_project = 'HOME'
  AND parsed.state ->> 'secretRead' = 'false'
  AND events.event ->> 'type' = 'TEXT_MESSAGE_CONTENT'
  AND events.event ->> 'messageId' NOT LIKE 'artifact/%'
GROUP BY binding.itsaplan_project, item.issue_id, task.session_id, journal.task_id,
         task.finished_at, journal.run_id, journal.attempt, events.event ->> 'messageId';
END;
$install$;
REVOKE ALL ON PROCEDURE public.install_storyboard_secret_filter() FROM PUBLIC;
CALL public.install_storyboard_secret_filter();
