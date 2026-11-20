CREATE TABLE IF NOT EXISTS index_encoders (
    id          BIGSERIAL PRIMARY KEY,
    index_id    BIGINT REFERENCES indexes(id) ON DELETE CASCADE,
    encoder_id  BIGINT REFERENCES encoders(id) ON DELETE CASCADE,
    created_at  TIMESTAMPTZ DEFAULT now(),
    UNIQUE(index_id, encoder_id)
);
