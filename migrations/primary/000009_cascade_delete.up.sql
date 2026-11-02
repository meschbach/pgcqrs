-- Add ON DELETE CASCADE to foreign key constraints on events and view_projection_names

-- Drop existing foreign key constraint on events table
ALTER TABLE events
    DROP CONSTRAINT IF EXISTS events_stream_id_fkey;

-- Add new foreign key constraint with CASCADE on events table
ALTER TABLE events
    ADD CONSTRAINT events_stream_id_fkey
    FOREIGN KEY (stream_id) REFERENCES events_stream(id) ON DELETE CASCADE;

-- Drop existing foreign key constraint on view_projection_names table
ALTER TABLE view_projection_names
    DROP CONSTRAINT IF EXISTS view_projection_names_stream_id_fkey;

-- Add new foreign key constraint with CASCADE on view_projection_names table
ALTER TABLE view_projection_names
    ADD CONSTRAINT view_projection_names_stream_id_fkey
    FOREIGN KEY (stream_id) REFERENCES events_stream(id) ON DELETE CASCADE;
