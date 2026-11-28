CREATE TABLE IF NOT EXISTS positions (
    id          BIGSERIAL PRIMARY KEY,
    consumer    TEXT NOT NULL UNIQUE,
    position    BIGINT NOT NULL,
    updated_at  TIMESTAMPTZ DEFAULT now()
);
