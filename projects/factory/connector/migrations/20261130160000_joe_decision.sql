-- Joe's triage decisions (HOME-963 under HOME-386, Joe 2026-11-30). bosun-requests inserts
-- one row when Joe, in his own Discord turn, sets a priority, pins a rank,
-- defers, cancels or notes an open HOME issue. The Discord IDs are only a
-- claim: the connector checks them against the bridge's message archive
-- (a login that reads only messages Joe wrote), keeps Joe's words from that
-- message (joe_words) and refuses a row that fails the check. The bridge
-- posts the exact proposal and adds ✅; only Joe's own ✅ on it, recorded by
-- the bridge in the archive, confirms the row (HOME-963). Only then does
-- the connector write to itsaplan as joesessions and record the old value. rationale
-- is Bosun's summary, model text. Triage reads the latest done decision per
-- issue and field, with Joe's words.
CREATE TABLE joe_decision (
    id bigserial PRIMARY KEY,
    issue_key text NOT NULL CHECK (issue_key ~ '^HOME-[1-9][0-9]{0,8}$'),
    field text NOT NULL CHECK (field IN ('priority', 'rank', 'defer', 'cancel', 'note')),
    new_value text NOT NULL CHECK (char_length(new_value) BETWEEN 1 AND 2000),
    -- Only a note is free text. Joe confirms its exact text in the proposal,
    -- and only that confirmed text is posted.
    CHECK (CASE field
        WHEN 'priority' THEN new_value IN ('urgent', 'high', 'medium', 'low')
        WHEN 'rank' THEN new_value ~ '^(top|bottom|[1-9][0-9]{0,2})$'
        WHEN 'defer' THEN new_value ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
        WHEN 'cancel' THEN new_value = 'canceled'
        ELSE true END),
    rationale text NOT NULL CHECK (char_length(rationale) BETWEEN 1 AND 2000),
    old_value text,
    guild_id text NOT NULL CHECK (guild_id ~ '^[0-9]{1,20}$'),
    channel_id text NOT NULL CHECK (channel_id ~ '^[0-9]{1,20}$'),
    message_id text NOT NULL CHECK (message_id ~ '^[0-9]{1,20}$'),
    author_id text NOT NULL CHECK (author_id ~ '^[0-9]{1,20}$'),
    -- Set by the connector only: Joe's words from the checked message, when
    -- it checked them, the issue and when the field write landed.
    joe_words text,
    verified_at timestamptz,
    -- Joe's ✅ on the bridge's proposal message (HOME-963), as the connector
    -- read it from the archive.
    confirmed_at timestamptz,
    proposal_message_id text,
    issue_id bigint,
    field_written_at timestamptz,
    state text NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'done', 'refused', 'failed')),
    refusal text,
    -- attempts counts failed itsaplan writes; retries counts every error and
    -- sets the backoff to next_attempt_at (NULL: due now).
    attempts integer NOT NULL DEFAULT 0,
    retries integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz,
    -- Set through bosun-requests when the bridge has posted the proposal.
    proposed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    applied_at timestamptz,
    UNIQUE (message_id, issue_key, field),
    CHECK ((state = 'done') = (applied_at IS NOT NULL)),
    CHECK (state <> 'done' OR (verified_at IS NOT NULL AND confirmed_at IS NOT NULL))
);
CREATE INDEX joe_decision_pending ON joe_decision (id) WHERE state = 'pending';
CREATE INDEX joe_decision_latest ON joe_decision (issue_key, field, id DESC) WHERE state = 'done';

-- A triage action that goes against Joe's latest decision names it here.
ALTER TABLE triage_action ADD COLUMN overrides bigint REFERENCES joe_decision(id);

-- Each applied override, and what Joe did next on that issue and field: a
-- later decision that sets another value (or any later pin) reverts it; a
-- later priority decision with the same value confirms it; none leaves it
-- standing.
CREATE VIEW triage_override AS
SELECT a.id, a.run_id, a.op, a.target AS issue_key,
       CASE a.op WHEN 'set_priority' THEN 'priority' ELSE 'rank' END AS field,
       a.overrides AS decision_id, d.new_value AS joe_value,
       CASE a.op WHEN 'set_priority' THEN a.args->>'priority' END AS triage_value,
       a.reason, a.applied_at,
       n.id AS later_decision_id, n.new_value AS later_value,
       CASE WHEN n.id IS NULL THEN 'standing'
            WHEN a.op = 'set_priority' AND n.new_value = a.args->>'priority' THEN 'confirmed'
            ELSE 'reverted' END AS outcome
FROM public.triage_action AS a
JOIN public.joe_decision AS d ON d.id = a.overrides
LEFT JOIN LATERAL (
    SELECT x.id, x.new_value FROM public.joe_decision AS x
    WHERE x.issue_key = a.target AND x.state = 'done' AND x.id > a.overrides
      AND x.created_at > a.applied_at
      AND x.field = CASE a.op WHEN 'set_priority' THEN 'priority' ELSE 'rank' END
    ORDER BY x.id LIMIT 1
) AS n ON true
WHERE a.result = 'done' AND a.applied_at IS NOT NULL;

REVOKE ALL ON public.joe_decision, public.triage_override FROM PUBLIC;
-- bosun-requests may request a decision (its Discord IDs are a claim the
-- connector checks), read the decisions and the issue column it refuses In
-- Progress work on, nothing else. It cannot set joe_words, verified_at or
-- state, or confirm a decision.
GRANT INSERT (issue_key, field, new_value, rationale, guild_id, channel_id, message_id, author_id)
    ON public.joe_decision TO factory_bosun_requests;
-- Never joe_words: Discord content reaches only the connector and the
-- read-only observe tool.
GRANT SELECT (id, issue_key, field, new_value, old_value, guild_id, channel_id, message_id, author_id,
    state, refusal, proposed_at, created_at, applied_at)
    ON public.joe_decision TO factory_bosun_requests;
-- The bridge reports a posted proposal through bosun-requests.
GRANT UPDATE (proposed_at) ON public.joe_decision TO factory_bosun_requests;
GRANT USAGE ON SEQUENCE public.joe_decision_id_seq TO factory_bosun_requests;
GRANT SELECT (issue_key, status) ON public.triage_index TO factory_bosun_requests;
-- factory-observe's triage tool shows Joe's decisions and the overrides.
GRANT SELECT ON public.joe_decision, public.triage_override TO factory_observe;
