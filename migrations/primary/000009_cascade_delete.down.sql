-- Restore original foreign key constraints without CASCADE

-- Drop CASCADE foreign key constraint on events table
ALTER TABLE events
    DROP CONSTRAINT IF EXISTS events_stream_id_fkey;

-- Add original foreign key constraint without CASCADE on events table
ALTER TABLE events
    ADD CONSTRAINT events_stream_id_fkey
    FOREIGN KEY (stream_id) REFERENCES events_stream(id);

-- Drop CASCADE foreign key constraint on view_projection_names table
ALTER TABLE view_projection_names
    DROP CONSTRAINT IF EXISTS view_projection_names_stream_id_fkey;

-- Add original foreign key constraint without CASCADE on view_projection_names table
ALTER TABLE view_projection_names
    ADD CONSTRAINT view_projection_names_stream_id_fkey
    FOREIGN KEY (stream_id) REFERENCES events_stream(id);
