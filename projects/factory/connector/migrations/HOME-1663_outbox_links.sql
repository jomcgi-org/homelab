SET LOCAL lock_timeout = '10s';

CREATE FUNCTION factory_private.outbox_issue_visible(issue_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT CASE WHEN pg_input_is_valid($1, 'bigint') THEN
        NOT EXISTS (SELECT FROM factory_private.issue_withheld AS f
                    WHERE f.issue_id = $1::bigint AND public.factory_reader_embargoed(f.issue_key))
        AND NOT EXISTS (SELECT FROM public.work_item AS w
                        WHERE w.issue_id = $1::bigint AND NOT public.factory_reader_work_item_visible(w.id))
        AND NOT EXISTS (SELECT FROM public.run AS r
                        WHERE r.issue_id = $1::bigint AND NOT public.factory_reader_work_item_visible(r.work_item_id))
        ELSE false END $$;

CREATE FUNCTION factory_private.outbox_run_visible(run_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT CASE WHEN pg_input_is_valid($1, 'bigint') THEN EXISTS (SELECT FROM public.run AS r WHERE r.id = $1::bigint
                         AND public.factory_reader_work_item_visible(r.work_item_id)
                         AND NOT factory_private.factory_reader_key_hidden(r.issue_key)
                         AND (r.issue_id IS NULL OR factory_private.outbox_issue_visible(r.issue_id::text))) ELSE false END $$;

CREATE TABLE factory_private.session_merge_links (
    binding_name text NOT NULL,
    number integer NOT NULL,
    issue_key text NOT NULL DEFAULT '' CHECK (issue_key = ''),
    linked_issue_keys text[] NOT NULL,
    PRIMARY KEY (binding_name, number),
    FOREIGN KEY (binding_name, number, issue_key) REFERENCES public.session_merge ON DELETE CASCADE
);

-- The scan marker holds closing and related keys from every project.
CREATE FUNCTION factory_private.outbox_session_merge_visible(binding text, pr_number text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT CASE WHEN pg_input_is_valid($2, 'integer') THEN EXISTS (
        SELECT FROM factory_private.session_merge_links AS scan
        WHERE scan.binding_name = $1 AND scan.number = $2::integer
          AND NOT EXISTS (SELECT FROM unnest(scan.linked_issue_keys) AS k
                          WHERE factory_private.factory_reader_key_hidden(k)))
        AND NOT EXISTS (
        SELECT FROM public.session_merge AS m
        WHERE m.binding_name = $1 AND m.number = $2::integer
          AND (factory_private.factory_reader_key_hidden(m.issue_key)
               OR factory_private.factory_reader_key_hidden(m.followup_key)
               OR (m.followup_id IS NOT NULL AND NOT factory_private.outbox_issue_visible(m.followup_id::text))))
        ELSE false END $$;

-- RLS also covers direct reads under the existing table grants.
ALTER TABLE public.session_merge ENABLE ROW LEVEL SECURITY;
CREATE POLICY session_merge_access ON public.session_merge FOR ALL
    USING (session_user NOT IN ('factory_reader', 'bosun_reader', 'bosun_gloves_reader')
           OR factory_private.outbox_session_merge_visible(binding_name, number::text));

CREATE FUNCTION factory_private.outbox_feedback_pr_visible(repository text, pr_number text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
    AS $$ SELECT EXISTS (SELECT FROM public.repo_binding b WHERE b.owner || '/' || b.repo = $1)
        AND NOT EXISTS (
          SELECT FROM public.repo_binding b
          WHERE b.owner || '/' || b.repo = $1 AND NOT (
            CASE WHEN EXISTS (SELECT FROM public.session_merge m WHERE m.binding_name = b.name AND m.number::text = $2
                                 AND (m.issue_key <> '' OR m.reason IS DISTINCT FROM 'factory work item'))
                 THEN factory_private.outbox_session_merge_visible(b.name, $2)
                 ELSE EXISTS (SELECT FROM public.pull_request p JOIN public.work_item w ON w.id = p.work_item_id
                              WHERE w.binding_name = b.name AND p.number::text = $2)
            END
            AND NOT EXISTS (SELECT FROM public.pull_request p JOIN public.work_item w ON w.id = p.work_item_id
                            WHERE w.binding_name = b.name AND p.number::text = $2
                              AND NOT public.factory_reader_work_item_visible(w.id)))) $$;

CREATE POLICY outbox_links ON public.outbox AS RESTRICTIVE FOR SELECT
    USING (session_user NOT IN ('factory_reader', 'bosun_reader', 'bosun_gloves_reader')
        OR ((run_id IS NULL OR factory_private.outbox_run_visible(run_id::text))
            AND (kind <> 'manual_goal_feedback' OR NOT (payload ? 'proof')
                 OR factory_private.outbox_feedback_pr_visible(payload #>> '{proof,request,repository}', payload #>> '{proof,request,pullRequest}'))
            AND (kind <> 'manual_goal_feedback' OR NOT (payload ? 'assessment')
                 OR (factory_private.outbox_issue_visible(split_part(payload ->> 'assessment', '/', 1))
                     AND factory_private.outbox_feedback_pr_visible(split_part(payload ->> 'assessment', '/', 2) || '/' || split_part(payload ->> 'assessment', '/', 3),
                                                                  split_part(payload ->> 'assessment', '/', 4))))
            AND (kind <> 'session_merge' OR NOT (payload ? 'number')
                 OR factory_private.outbox_session_merge_visible(payload ->> 'binding', payload ->> 'number'))
            AND (kind <> 'comment' OR dedupe_key !~ '^comment/session-merge(-activated|-activation-issue|-followup)?/'
                 OR factory_private.outbox_session_merge_visible(split_part(dedupe_key, '/', 3), split_part(dedupe_key, '/', 4)))
            AND (split_part(dedupe_key, '/', 1) <> 'assessment-result'
                 OR factory_private.outbox_run_visible(split_part(dedupe_key, '/', 2)))
            AND (NOT (payload ? 'activationChild') OR factory_private.outbox_issue_visible(payload ->> 'activationChild'))
            AND (payload #> '{complete,workId}' IS NULL OR factory_private.outbox_work_visible(payload #>> '{complete,workId}'))
            AND NOT factory_private.factory_reader_text_hidden(last_error)
            AND NOT factory_private.factory_reader_text_hidden(agent_key)
            AND NOT factory_private.factory_reader_text_hidden(payload::text)
            AND NOT factory_private.factory_reader_text_hidden(dedupe_key)
            AND (split_part(dedupe_key, '/', 1) NOT IN ('deferred', 'activation-done', 'manual-goal-feedback')
                 OR factory_private.outbox_issue_visible(split_part(dedupe_key, '/', 2)))
            AND (split_part(dedupe_key, '/', 1) <> 'activation-done'
                 OR factory_private.outbox_issue_visible(split_part(dedupe_key, '/', 3)))
            AND (NOT (payload ? 'IssueID') OR factory_private.outbox_issue_visible(payload ->> 'IssueID'))
            AND (NOT (payload ? 'followupId') OR factory_private.outbox_issue_visible(payload ->> 'followupId'))
            AND (payload #> '{complete,issueId}' IS NULL OR factory_private.outbox_issue_visible(payload #>> '{complete,issueId}'))
            AND (payload #> '{complete,activationChild}' IS NULL OR factory_private.outbox_issue_visible(payload #>> '{complete,activationChild}'))
            AND (NOT (payload ? 'workId') OR factory_private.outbox_work_visible(payload ->> 'workId'))
            AND (NOT (payload ? 'issueId') OR factory_private.outbox_issue_visible(payload ->> 'issueId'))
            AND (NOT (payload ? 'issueKey') OR NOT factory_private.factory_reader_key_hidden(payload ->> 'issueKey'))));
