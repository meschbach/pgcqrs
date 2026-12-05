-- Intentionally empty: migration 6 owns no schema objects, so its down must
-- mirror its up. Dropping positions here would strand a database rolled back
-- to version 5 without the table that version 5 is responsible for, and
-- re-applying version 6 could not restore it. positions is dropped by
-- 000005's down migration instead.
SELECT 1;
