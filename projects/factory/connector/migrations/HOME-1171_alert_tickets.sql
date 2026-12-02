-- HOME-1171. One row per alert identity (all labels). The connector files a
-- HOME issue once the alert has fired for minFiring in the window, and
-- comments when it resolves or fires again. A pending notice is written
-- before its comment is sent, so a lost send repeats the same body.
-- noticed is the state the last comment (or the create) reported, and
-- last_notice_at limits a flapping alert to one comment per day.
CREATE TABLE alert_ticket (
    fingerprint    text PRIMARY KEY,
    alertname      text NOT NULL,
    labels         jsonb NOT NULL,
    last_firing_at timestamptz NOT NULL,
    issue_id       bigint,
    issue_key      text,
    labeled        boolean NOT NULL DEFAULT false,
    state          text NOT NULL DEFAULT 'firing' CHECK (state IN ('firing', 'resolved')),
    notice         text CHECK (notice IN ('firing', 'resolved')),
    notice_at      timestamptz,
    noticed        text NOT NULL DEFAULT 'firing' CHECK (noticed IN ('firing', 'resolved')),
    last_notice_at timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CHECK ((notice IS NULL) = (notice_at IS NULL)),
    CHECK ((issue_id IS NULL) = (issue_key IS NULL))
);
