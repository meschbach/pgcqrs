-- Intentionally empty: migration 6 owns no schema objects. It is retained as a
-- version marker so databases already at version 6 remain migratable. The
-- consumer-keyed positions table is owned by 000005, which creates it on the
-- way up and drops it on the way down.
SELECT 1;
