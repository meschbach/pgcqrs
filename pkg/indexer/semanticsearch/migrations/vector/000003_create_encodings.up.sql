CREATE TABLE IF NOT EXISTS encodings (
    id          BIGSERIAL PRIMARY KEY,
    index_id    BIGINT NOT NULL REFERENCES indexes(id) ON DELETE CASCADE,
    encoder     TEXT NOT NULL,
    dimension   INTEGER NOT NULL CHECK (dimension > 0),
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_id, encoder)
);
