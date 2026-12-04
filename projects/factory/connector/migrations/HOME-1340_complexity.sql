ALTER TABLE work_item
    ADD COLUMN complexity_rating integer CHECK (complexity_rating BETWEEN 1 AND 5),
    ADD COLUMN complexity_source text,
    ADD COLUMN complexity_map_version text;
