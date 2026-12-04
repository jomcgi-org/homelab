-- HOME-1169 (under HOME-1163): the storyboard's withheld flag per issue,
-- and factory_reader's row security on it (decision:
-- https://factory-plan.jomcgi.dev/factory/issue/HOME-1163#comment-18491).
-- The storyboard withholds an issue outside its projects or with a
-- private or security label (projects/factory-storyboard/publishrule).
-- The connector applies that rule on each binding's board and archive
-- read (dispatch/deferred.go) and keeps one row per issue here. A security
-- finding re-filed into HOME carries the security label.
--
-- HOME-1163_factory_reader_rows.sql hid rows of INTSEC and HUB issues by
-- key, because this store held no labels. Now a recorded flag also decides
-- in factory_reader_embargoed, its extension point, and every policy and
-- text scan that calls factory_reader_key_hidden or
-- factory_reader_text_hidden follows. The planner's history stays
-- withheld. Bosun's logins keep their own grants (HOME-1170), by Joe's
-- decision (https://factory-plan.jomcgi.dev/factory/issue/HOME-1169#comment-18693).

SET LOCAL lock_timeout = '10s';

-- The flags live outside public. No factory_sql login may use this schema
-- (TestFactoryReaderReadsNoPrivateRelation); only the owner does.
CREATE SCHEMA IF NOT EXISTS factory_private;
REVOKE ALL ON SCHEMA factory_private FROM PUBLIC;

CREATE TABLE factory_private.issue_withheld (
    issue_key text PRIMARY KEY CHECK (issue_key ~ '^[A-Z][A-Z0-9]*-[0-9]+$'),
    issue_id bigint NOT NULL,
    withheld boolean NOT NULL,
    -- project:<key>, label:<name> or absent when withheld; archived or
    -- empty when published.
    reason text NOT NULL DEFAULT '',
    changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX issue_withheld_issue_id ON factory_private.issue_withheld (issue_id);

-- An issue is embargoed when its recorded flag withholds it, and an INTSEC
-- or HUB key always is: a recorded flag can withhold an issue, never
-- publish one of those. Only HOME-1163's owner-run helpers call it; a
-- reader may not.
CREATE OR REPLACE FUNCTION public.factory_reader_embargoed(issue_key text) RETURNS boolean
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$ SELECT coalesce(upper($1) ~ '^(INTSEC|HUB)-', false)
        OR coalesce((SELECT w.withheld FROM factory_private.issue_withheld AS w WHERE w.issue_key = upper($1)), false) $$;
REVOKE ALL ON FUNCTION public.factory_reader_embargoed(text) FROM PUBLIC;
