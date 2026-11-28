CREATE TABLE IF NOT EXISTS indexes (
    id          BIGSERIAL PRIMARY KEY,
    consumer    TEXT NOT NULL UNIQUE,
    domain      TEXT NOT NULL,
    stream      TEXT NOT NULL,
    name        TEXT NOT NULL,
    created_at  TIMESTAMPTZ DEFAULT now()
);
