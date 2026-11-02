-- Add ON DELETE CASCADE to the projection entry foreign keys.
--
-- Deleting a row from events_stream cascades to view_projection_names. Without
-- CASCADE on these constraints, projection entries block that delete with a
-- foreign key violation, so domain/stream deletion fails whenever a projection
-- has materialized entries.

ALTER TABLE view_projection_entries_single
    DROP CONSTRAINT IF EXISTS view_projection_entries_single_projection_id_fkey;

ALTER TABLE view_projection_entries_single
    ADD CONSTRAINT view_projection_entries_single_projection_id_fkey
    FOREIGN KEY (projection_id) REFERENCES view_projection_names(id) ON DELETE CASCADE;

ALTER TABLE view_projection_entries_composite
    DROP CONSTRAINT IF EXISTS view_projection_entries_composite_projection_id_fkey;

ALTER TABLE view_projection_entries_composite
    ADD CONSTRAINT view_projection_entries_composite_projection_id_fkey
    FOREIGN KEY (projection_id) REFERENCES view_projection_names(id) ON DELETE CASCADE;
