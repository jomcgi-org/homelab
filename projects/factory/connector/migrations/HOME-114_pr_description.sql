CREATE SCHEMA IF NOT EXISTS factory_private;
REVOKE ALL ON SCHEMA factory_private FROM PUBLIC;

CREATE TABLE factory_private.pr_description (
    work_item_id bigint PRIMARY KEY REFERENCES work_item(id) ON DELETE CASCADE,
    description text NOT NULL DEFAULT '',
    candidate text NOT NULL DEFAULT ''
);
