-- Restore original projection entry foreign keys without CASCADE.

ALTER TABLE view_projection_entries_single
    DROP CONSTRAINT IF EXISTS view_projection_entries_single_projection_id_fkey;

ALTER TABLE view_projection_entries_single
    ADD CONSTRAINT view_projection_entries_single_projection_id_fkey
    FOREIGN KEY (projection_id) REFERENCES view_projection_names(id);

ALTER TABLE view_projection_entries_composite
    DROP CONSTRAINT IF EXISTS view_projection_entries_composite_projection_id_fkey;

ALTER TABLE view_projection_entries_composite
    ADD CONSTRAINT view_projection_entries_composite_projection_id_fkey
    FOREIGN KEY (projection_id) REFERENCES view_projection_names(id);
