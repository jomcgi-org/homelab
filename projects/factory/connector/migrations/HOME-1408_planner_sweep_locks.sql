-- HOME-1408 (after HOME-1169): the planner snapshot sweep takes its locks in
-- one order and loses no stale mark.
--
-- Lock order, planner_run row before planner_snapshot row, in every path:
--
--   snapshot write   UPDATE planner_run  -> trigger locks planner_snapshot
--   sweep            lock planner_run (SKIP LOCKED) -> UPDATE -> trigger
--   flag change      locks planner_snapshot rows only, in run_id order
--
-- HOME-1169's sweep locked planner_snapshot first, and a concurrent input
-- snapshot write deadlocked with it. A flag change skipped rows already
-- marked stale, so a mark made while a sweep redacted that row from the old
-- flags was lost. Now the trigger locks the snapshot row before it reads
-- the flags, and a flag change always marks, waiting for that lock: either
-- the redaction sees the new flag, or the mark lands after it.
--
-- A run whose redaction fails is retried after redact_after, so it never
-- blocks the others (store.RedactStalePlannerSnapshots).

SET LOCAL lock_timeout = '10s';

ALTER TABLE factory_private.planner_snapshot ADD COLUMN redact_after timestamptz;

CREATE OR REPLACE FUNCTION public.factory_reader_planner_run_keys() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    new_row jsonb := to_jsonb(NEW);
    old_row jsonb := CASE WHEN TG_OP = 'UPDATE' THEN to_jsonb(OLD) ELSE '{}'::jsonb END;
    triage_written boolean := new_row->'triage_snapshot' IS DISTINCT FROM coalesce(old_row->'triage_snapshot', 'null');
    input_written boolean := coalesce(new_row->'input_snapshot', 'null') IS DISTINCT FROM coalesce(old_row->'input_snapshot', 'null');
    full_triage jsonb;
    full_input jsonb;
    triage_copy jsonb;
    input_copy jsonb;
    stored boolean;
    keys text[] := '{}';
BEGIN
    IF TG_OP = 'UPDATE' AND NOT triage_written AND NOT input_written
       AND coalesce(current_setting('factory.reredact', true), '') <> 'on' THEN
        RETURN NEW;
    END IF;
    -- The snapshot row's lock, after the planner_run row's: a flag change
    -- that marks it waits for this redaction, and marks it again after.
    SELECT s.triage, s.input INTO full_triage, full_input FROM factory_private.planner_snapshot AS s WHERE s.run_id = NEW.run_id FOR UPDATE;
    stored := FOUND;
    IF triage_written OR NOT stored THEN
        full_triage := nullif(new_row->'triage_snapshot', 'null');
    END IF;
    IF input_written OR NOT stored THEN
        full_input := nullif(new_row->'input_snapshot', 'null');
    END IF;
    -- The batch: a hidden key here hides the whole run.
    IF jsonb_typeof(full_triage->'Board') = 'object' THEN
        keys := keys || ARRAY(SELECT jsonb_object_keys(full_triage->'Board'));
    END IF;
    IF jsonb_typeof(full_triage->'Delivery') = 'array' THEN
        keys := keys || ARRAY(SELECT jsonb_array_elements_text(full_triage->'Delivery'));
    END IF;
    IF jsonb_typeof(full_triage->'PRs') = 'array' THEN
        keys := keys || ARRAY(SELECT p->>'Issue' FROM jsonb_array_elements(full_triage->'PRs') AS p);
    END IF;
    triage_copy := public.factory_reader_redact(full_triage);
    input_copy := public.factory_reader_redact(full_input);
    keys := keys || public.factory_reader_issue_keys(coalesce(triage_copy::text, '') || ' ' || coalesce(input_copy::text, ''));
    INSERT INTO factory_private.planner_snapshot (run_id, triage, input, keys, stale)
    VALUES (NEW.run_id, full_triage, full_input,
            public.factory_reader_issue_keys(coalesce(full_triage::text, '') || ' ' || coalesce(full_input::text, '')), false)
    ON CONFLICT (run_id) DO UPDATE SET triage = EXCLUDED.triage, input = EXCLUDED.input, keys = EXCLUDED.keys,
        stale = false, redact_after = NULL;
    NEW := jsonb_populate_record(NEW, jsonb_build_object(
        'triage_snapshot', triage_copy,
        'input_snapshot', input_copy,
        'named_keys', to_jsonb(ARRAY(SELECT DISTINCT upper(k) FROM unnest(keys) AS k WHERE k IS NOT NULL AND k <> '' ORDER BY 1))));
    RETURN NEW;
END
$fn$;

REVOKE ALL ON FUNCTION public.factory_reader_planner_run_keys() FROM PUBLIC;

-- A flag change marks the snapshots that name a key whose effective state
-- changed, locking them in run_id order, and marks a row even when it is
-- marked already, so it waits for a redaction in progress.
CREATE OR REPLACE FUNCTION public.factory_reader_mark_stale() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    changed text[];
BEGIN
    IF TG_OP = 'INSERT' THEN
        SELECT array_agg(n.issue_key) INTO changed FROM new_rows AS n
        WHERE n.withheld AND n.issue_key !~ '^(INTSEC|HUB)-';
    ELSIF TG_OP = 'DELETE' THEN
        SELECT array_agg(o.issue_key) INTO changed FROM old_rows AS o
        WHERE o.withheld AND o.issue_key !~ '^(INTSEC|HUB)-';
    ELSE
        SELECT array_agg(coalesce(n.issue_key, o.issue_key)) INTO changed
        FROM new_rows AS n FULL JOIN old_rows AS o ON o.issue_key = n.issue_key
        WHERE coalesce(n.withheld, false) IS DISTINCT FROM coalesce(o.withheld, false)
          AND coalesce(n.issue_key, o.issue_key) !~ '^(INTSEC|HUB)-';
    END IF;
    IF changed IS NOT NULL THEN
        PERFORM 1 FROM factory_private.planner_snapshot WHERE keys && changed ORDER BY run_id FOR UPDATE;
        UPDATE factory_private.planner_snapshot SET stale = true, redact_after = NULL WHERE keys && changed;
    END IF;
    RETURN NULL;
END
$fn$;

-- Redacts one stale run again. It locks the planner_run row first and
-- skips a row another transaction holds; it returns whether it redacted.
CREATE FUNCTION public.factory_reader_redact_run(run_key text) RETURNS boolean
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
BEGIN
    PERFORM 1 FROM public.planner_run AS p WHERE p.run_id = run_key FOR UPDATE SKIP LOCKED;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    PERFORM set_config('factory.reredact', 'on', true);
    UPDATE public.planner_run AS p SET named_keys = p.named_keys WHERE p.run_id = run_key;
    PERFORM set_config('factory.reredact', 'off', true);
    RETURN true;
END
$fn$;
REVOKE ALL ON FUNCTION public.factory_reader_redact_run(text) FROM PUBLIC;

-- Up to batch stale runs that are due, oldest failure last, in run_id
-- order within each.
CREATE FUNCTION public.factory_reader_stale_runs(batch integer) RETURNS SETOF text
    LANGUAGE sql STABLE SET search_path = pg_catalog, pg_temp
    AS $$ SELECT s.run_id FROM factory_private.planner_snapshot AS s
          WHERE s.stale AND (s.redact_after IS NULL OR s.redact_after <= now())
          ORDER BY s.redact_after NULLS FIRST, s.run_id LIMIT batch $$;
REVOKE ALL ON FUNCTION public.factory_reader_stale_runs(integer) FROM PUBLIC;

-- Redacts up to batch due stale runs, one at a time in run_id order, and
-- returns how many. The connector calls factory_reader_redact_run per run
-- instead, so a failing run is deferred and the rest go on.
CREATE OR REPLACE FUNCTION public.factory_reader_redact_stale(batch integer) RETURNS integer
    LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp
    AS $fn$
DECLARE
    run_key text;
    done integer := 0;
BEGIN
    FOR run_key IN SELECT r FROM public.factory_reader_stale_runs(batch) AS r ORDER BY r
    LOOP
        IF public.factory_reader_redact_run(run_key) THEN
            done := done + 1;
        END IF;
    END LOOP;
    RETURN done;
END
$fn$;
