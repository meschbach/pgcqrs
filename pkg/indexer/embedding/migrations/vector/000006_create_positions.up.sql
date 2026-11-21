CREATE TABLE IF NOT EXISTS positions (
    id          BIGSERIAL PRIMARY KEY,
    index_id    BIGINT NOT NULL REFERENCES indexes(id) ON DELETE CASCADE,
    position    BIGINT NOT NULL,
    updated_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_id)
);
