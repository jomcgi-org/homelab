-- Preserve committed state changes, including successive changes to one row.
CREATE SCHEMA factory_trace;
CREATE TABLE factory_trace.event (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    time timestamptz NOT NULL DEFAULT clock_timestamp(),
    spec text NOT NULL,
    action text NOT NULL,
    key text NOT NULL,
    epoch bigint,
    params jsonb,
    state jsonb NOT NULL,
    vars jsonb NOT NULL
);
CREATE INDEX spec_trace_time ON factory_trace.event (time, id);

-- Provision beside the existing time-independent Bosun grants. Roles can
-- appear after migration. The normal factory reader has no schema access.
ALTER FUNCTION public.grant_factory_sql_readers() RENAME TO grant_factory_sql_public_readers;
CREATE FUNCTION public.grant_factory_sql_readers() RETURNS integer
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
DECLARE reader name; made integer;
BEGIN
    made := public.grant_factory_sql_public_readers();
    FOREACH reader IN ARRAY ARRAY['bosun_reader','bosun_gloves_reader'] LOOP
        CONTINUE WHEN NOT EXISTS (SELECT FROM pg_roles WHERE rolname = reader);
        IF NOT has_schema_privilege(reader, 'factory_trace', 'USAGE') THEN
            EXECUTE format('GRANT USAGE ON SCHEMA factory_trace TO %I', reader);
            made := made + 1;
        END IF;
        IF NOT has_table_privilege(reader, 'factory_trace.event', 'SELECT') THEN
            EXECUTE format('GRANT SELECT ON factory_trace.event TO %I', reader);
            made := made + 1;
        END IF;
    END LOOP;
    RETURN made;
END
$$;
REVOKE ALL ON FUNCTION public.grant_factory_sql_readers() FROM PUBLIC;

CREATE FUNCTION public.trace_writer_row() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    action_name text;
    state_vars jsonb := '{}'::jsonb;
    arguments jsonb;
    observed jsonb := '{}'::jsonb;
    event_key text;
    writer_epoch bigint;
BEGIN
    IF TG_TABLE_NAME = 'writer' THEN
        IF TG_OP = 'INSERT' THEN RETURN NULL; END IF; -- first epoch is Init
        action_name := 'Takeover';
        writer_epoch := NEW.epoch;
        event_key := 'writer/' || NEW.epoch;
        observed := jsonb_build_object('alive', jsonb_build_object(NEW.epoch::text, true, '...', true));
    ELSIF TG_TABLE_NAME = 'delivery_attempt' THEN
        event_key := 'attempt/' || NEW.run_id || '/' || NEW.seq;
        IF TG_OP = 'INSERT' AND NEW.state = 'sending' THEN
            action_name := 'RecordNext';
        ELSIF TG_OP = 'UPDATE' AND OLD.state <> NEW.state THEN
            action_name := CASE
                WHEN NEW.state = 'ambiguous' THEN 'Issue'
                WHEN NEW.state = 'sending' THEN 'HandleReply'
                WHEN NEW.state = 'accepted' THEN CASE current_setting('factory.attach_action', true)
                    WHEN 'HandleReply' THEN 'HandleReply' WHEN 'Reconcile' THEN 'Reconcile' END
                WHEN NEW.state IN ('completed', 'failed', 'canceled')
                     AND NOT EXISTS (SELECT FROM public.run WHERE id = NEW.run_id AND state = 'canceling')
                    THEN 'CloseAttempt'
            END;
        END IF;
        arguments := CASE action_name
            WHEN 'RecordNext' THEN jsonb_build_object('r', NEW.run_id)
            WHEN 'HandleReply' THEN NULL -- replies are quantified over the live network
            ELSE jsonb_build_object('a', jsonb_build_array(NEW.run_id, NEW.seq))
        END;
        state_vars := jsonb_build_object('att', jsonb_build_object(
            'state', CASE WHEN action_name = 'CloseAttempt' THEN 'closed' ELSE NEW.state END,
            'wep', NEW.work_item_epoch));
    ELSE
        event_key := 'run/' || NEW.id;
        action_name := CASE
            WHEN OLD.state = 'claimed' AND NEW.state IN ('waiting', 'dispatched') THEN 'Claim'
            WHEN OLD.state = 'waiting' AND NEW.state = 'dispatched' THEN 'Resume'
            WHEN OLD.state = 'canceling' AND NEW.state = 'closed' THEN 'ConfirmCancel'
        END;
        arguments := jsonb_build_object('r', NEW.id);
        observed := jsonb_build_object('runState', jsonb_build_object(NEW.id::text, NEW.state, '...', true));
    END IF;
    IF action_name IS NOT NULL THEN
        IF writer_epoch IS NULL THEN
            SELECT epoch INTO writer_epoch FROM public.writer WHERE id = 1;
        END IF;
        INSERT INTO factory_trace.event (spec, action, key, epoch, params, state, vars)
        VALUES ('work_item_writer', action_name, event_key, writer_epoch, arguments,
            observed || jsonb_strip_nulls(jsonb_build_object('epoch', writer_epoch)), state_vars);
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER trace_writer AFTER INSERT OR UPDATE OF epoch ON public.writer
FOR EACH ROW EXECUTE FUNCTION public.trace_writer_row();
CREATE TRIGGER trace_attempt AFTER INSERT OR UPDATE OF state ON public.delivery_attempt
FOR EACH ROW EXECUTE FUNCTION public.trace_writer_row();
CREATE TRIGGER trace_run AFTER UPDATE OF state ON public.run
FOR EACH ROW WHEN (OLD.state IS DISTINCT FROM NEW.state) EXECUTE FUNCTION public.trace_writer_row();
